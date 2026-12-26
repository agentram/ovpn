package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
)

func enableTestDelivery(t *testing.T, env *relocateEnv, srv *model.Server) {
	t.Helper()
	if err := env.app.store.SetSubscriptionDelivery(env.app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
}

func TestServerSetHostWarnsWhenDeliveryChanges(t *testing.T) {
	for _, tc := range []struct {
		name, domain, newHost string
		delivery              bool
		want                  string
	}{
		{"move-domain moves delivery", "edge.example.test", "edge2.example.test", true,
			"subscription delivery moves from https://edge.example.test to https://edge2.example.test"},
		{"move-domain to an IP stops delivery", "edge.example.test", "198.51.100.20", true,
			"subscription delivery at https://edge.example.test stops: subscription delivery needs a server domain with a TLS certificate"},
		{"move-domain without delivery", "edge.example.test", "edge2.example.test", false, ""},
		{"delivery URL unchanged", "vpn.example.test", "198.51.100.20", true, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRelocateEnv(t)
			host := "192.0.2.10"
			args := []string{"edge", "--host", tc.newHost, "--trust-fingerprint", relocateFingerprint}
			if tc.domain == "edge.example.test" {
				host = tc.domain
				args = append(args, "--move-domain")
			}
			srv := env.addServer(t, "edge", host, tc.domain, "alice")
			if tc.delivery {
				enableTestDelivery(t, env, srv)
			}

			env.app.dryRun = true
			if err := env.run(env.app.newServerSetHostCmd(), args...); err != nil {
				t.Fatalf("preview: %v\n%s", err, env.out)
			}
			preview := env.out.String()
			env.app.dryRun = false
			if err := env.run(env.app.newServerSetHostCmd(), args...); err != nil {
				t.Fatalf("set-host: %v\n%s", err, env.out)
			}
			result := env.out.String()

			if tc.want == "" {
				if strings.Contains(preview+result, "subscription delivery") {
					t.Fatalf("unexpected delivery warning:\n%s\n%s", preview, result)
				}
				return
			}
			if !strings.Contains(preview, "- warning: "+tc.want) {
				t.Fatalf("preview does not warn about delivery:\n%s", preview)
			}
			_, after, ok := strings.Cut(result, "SSH access verified\n")
			if !ok || !strings.Contains(after, "warning: "+tc.want) {
				t.Fatalf("result does not warn about delivery:\n%s", result)
			}
			if on, err := env.app.store.SubscriptionDelivery(env.app.ctx, srv.ID); err != nil || !on {
				t.Fatalf("delivery = %v, %v; the warning must not change delivery state", on, err)
			}
			disableFirst := strings.Contains(preview, "disable it first: `xraykeeper server delivery edge --disable`")
			if stops := strings.Contains(tc.want, " stops: "); disableFirst != stops {
				t.Fatalf("next steps ask to disable delivery = %v, want %v:\n%s", disableFirst, stops, preview)
			}
		})
	}
}

func TestServerSetHostIgnoresDeliveryOnAnotherServer(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "edge.example.test", "edge.example.test", "alice")
	enableTestDelivery(t, env, env.addServer(t, "hub", "192.0.2.30", "hub.example.test"))
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint, "--move-domain"); err != nil {
		t.Fatalf("set-host: %v\n%s", err, env.out)
	}
	if strings.Contains(env.out.String(), "subscription delivery") {
		t.Fatalf("warning about delivery hosted on another server:\n%s", env.out)
	}
}

func TestDeliveryChange(t *testing.T) {
	base := model.Server{Name: "edge", Domain: "vpn.example.test", PrimaryProfile: model.TransportProfileTLSSelfSNIWeb, EnabledProfiles: model.TransportProfileTLSSelfSNIWeb}
	for _, tc := range []struct {
		name   string
		edit   func(*model.Server)
		want   string
		stops  bool
		silent bool
	}{
		{"unchanged", func(*model.Server) {}, "", false, true},
		{"case and spaces only", func(s *model.Server) { s.Domain = " VPN.Example.test " }, "", false, true},
		{"new domain", func(s *model.Server) { s.Domain = "vpn2.example.test" }, "moves from https://vpn.example.test to https://vpn2.example.test", false, false},
		{"IP domain", func(s *model.Server) { s.Domain = "198.51.100.20" }, "stops", true, false},
		{"HA proxy", func(s *model.Server) { s.Role = model.ServerRoleProxy }, "stops", true, false},
		{"no self-SNI", func(s *model.Server) {
			s.PrimaryProfile, s.EnabledProfiles = model.TransportProfilePlainXHTTP, model.TransportProfilePlainXHTTP
		}, "stops", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			after := base
			tc.edit(&after)
			got, stops := deliveryChange(base, after)
			if stops != tc.stops || (got == "") != tc.silent || !strings.Contains(got, tc.want) {
				t.Fatalf("deliveryChange = %q, %v", got, stops)
			}
		})
	}
}

func TestServerProfileRemovalWarnsWhenDeliveryStops(t *testing.T) {
	const stops = "warning: subscription delivery at https://vpn.example.test stops: subscription delivery needs the self-SNI TLS profile enabled on this server"
	for _, tc := range []struct {
		name     string
		delivery bool
		run      func(env *relocateEnv) error
	}{
		{"disable with delivery", true, func(env *relocateEnv) error {
			return env.run(env.app.newServerProfileDisableCmd(), "edge", model.TransportProfileTLSSelfSNIWeb)
		}},
		{"switch with delivery", true, func(env *relocateEnv) error {
			return env.run(env.app.newServerProfileSwitchCmd(), "edge", model.TransportProfileRealityTCPVision)
		}},
		{"disable without delivery", false, func(env *relocateEnv) error {
			return env.run(env.app.newServerProfileDisableCmd(), "edge", model.TransportProfileTLSSelfSNIWeb)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRelocateEnv(t)
			srv := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
			srv.PrimaryProfile = model.TransportProfilePlainXHTTP
			srv.EnabledProfiles = model.EnabledProfilesCSV(srv.PrimaryProfile, model.TransportProfileTLSSelfSNIWeb+","+model.TransportProfilePlainXHTTP)
			if err := env.app.store.UpdateServer(env.app.ctx, srv); err != nil {
				t.Fatal(err)
			}
			if tc.delivery {
				enableTestDelivery(t, env, srv)
			}
			if err := tc.run(env); err != nil {
				t.Fatalf("%v\n%s", err, env.out)
			}
			after, err := env.app.store.GetServerByName(env.app.ctx, "edge")
			if err != nil {
				t.Fatal(err)
			}
			if usesSelfSNIProfile(*after) {
				t.Fatal("self-SNI profile is still enabled")
			}
			if got := strings.Contains(env.out.String(), stops); got != tc.delivery {
				t.Fatalf("delivery warning shown = %v, want %v:\n%s", got, tc.delivery, env.out)
			}
		})
	}
}

func TestServerProfileChangeKeepingSelfSNIDoesNotWarn(t *testing.T) {
	env := newRelocateEnv(t)
	srv := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	enableTestDelivery(t, env, srv)
	if err := env.run(env.app.newServerProfileDisableCmd(), "edge", model.TransportProfilePlainXHTTP); err != nil {
		t.Fatalf("%v\n%s", err, env.out)
	}
	if strings.Contains(env.out.String(), "subscription delivery") {
		t.Fatalf("delivery warning without a delivery change:\n%s", env.out)
	}
}

func TestServerRemoveAndCleanupRefuseTheDeliveryHost(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		cmd  func(*App) *cobra.Command
	}{
		{"remove", []string{"edge", "--confirm", "edge"}, (*App).newServerRemoveCmd},
		{"cleanup", []string{"edge", "--confirm", "CLEANUP", "--skip-backup-check"}, (*App).newServerCleanupCmd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRelocateEnv(t)
			srv := env.addServer(t, "edge", "192.0.2.10", "edge.example.test", "alice")
			env.addServer(t, "spare", "198.51.100.20", "spare.example.test", "alice")
			enableTestDelivery(t, env, srv)

			for _, dryRun := range []bool{true, false} {
				env.app.dryRun = dryRun
				env.sshTo = nil
				err := env.run(tc.cmd(env.app), tc.args...)
				if err == nil || !strings.Contains(err.Error(), "`xraykeeper server delivery edge --disable`") {
					t.Fatalf("dry-run=%v: %s of the delivery host was not refused: %v", dryRun, tc.name, err)
				}
				if !strings.Contains(env.out.String(), "- subscription delivery: https://edge.example.test") {
					t.Fatalf("plan does not show delivery:\n%s", env.out)
				}
				if len(env.sshTo) != 0 {
					t.Fatalf("refused %s contacted the server", tc.name)
				}
				if _, err := env.app.store.GetServerByName(env.app.ctx, "edge"); err != nil {
					t.Fatal("refused removal changed local state")
				}
				if on, err := env.app.store.SubscriptionDelivery(env.app.ctx, srv.ID); err != nil || !on {
					t.Fatal("refused removal changed delivery state")
				}
			}

			// Once delivery is disabled the server is handled as before.
			if err := env.app.store.SetSubscriptionDelivery(env.app.ctx, srv.ID, false); err != nil {
				t.Fatal(err)
			}
			env.app.dryRun = true
			if err := env.run(tc.cmd(env.app), tc.args...); err != nil {
				t.Fatalf("%s preview without delivery: %v\n%s", tc.name, err, env.out)
			}
			if strings.Contains(env.out.String(), "subscription delivery") {
				t.Fatalf("plan mentions delivery after it was disabled:\n%s", env.out)
			}
		})
	}
}

func TestServerRemoveIgnoresDeliveryOnAnotherServer(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "edge.example.test", "alice")
	enableTestDelivery(t, env, env.addServer(t, "hub", "192.0.2.30", "hub.example.test", "alice"))
	if err := env.run(env.app.newServerRemoveCmd(), "edge", "--confirm", "edge"); err != nil {
		t.Fatalf("remove: %v\n%s", err, env.out)
	}
	if strings.Contains(env.out.String(), "subscription delivery") {
		t.Fatalf("removal plan mentions delivery hosted on another server:\n%s", env.out)
	}
}

func TestCoordinatorRefusesDeliveryHostBeforeBackup(t *testing.T) {
	env := newRelocateEnv(t)
	srv := env.addServer(t, "edge", "192.0.2.10", "edge.example.test", "alice")
	env.addServer(t, "spare", "198.51.100.20", "spare.example.test", "alice")
	enableTestDelivery(t, env, srv)
	control := &deskControl{dataDir: env.app.dataDir, template: env.app}
	for _, request := range []operations.Request{
		{Action: "server.remove", Arguments: []string{"edge"}, Values: map[string]string{"confirm": "edge"}},
		{Action: "server.cleanup", Arguments: []string{"edge"}, Values: map[string]string{"confirm": "CLEANUP"}},
	} {
		env.sshTo = nil
		_, err := control.Prepare(env.app.ctx, request)
		if !errors.Is(err, errDeliveryHostActive) {
			t.Fatalf("%s of the delivery host was planned: %v", request.Action, err)
		}
		if len(env.sshTo) != 0 || localBackups(t, env.app.dataDir) != 0 {
			t.Fatalf("%s contacted the server or took a backup before refusing", request.Action)
		}
		if err.Error() != "DELIVERY_HOST_ACTIVE" {
			t.Fatalf("plan error %q is not the stable code", err)
		}
	}
	// Other servers are planned as before.
	if _, err := control.Prepare(env.app.ctx, operations.Request{Action: "server.remove", Arguments: []string{"spare"}, Values: map[string]string{"confirm": "spare"}}); err != nil {
		t.Fatalf("removal of another server was refused: %v", err)
	}
}

func TestServerSetHostSavesActivationsFromTheOldDeliveryHost(t *testing.T) {
	claim := strings.Repeat("a", 64) + ".claim"
	device := strings.Repeat("b", 64)
	for _, tc := range []struct {
		name        string
		oldReach    bool
		oldHostGone bool
		wantErr     bool
		wantClaim   bool
	}{
		{"reachable old host", true, false, false, true},
		{"unreachable old host is refused", false, false, true, false},
		{"unreachable old host with --old-host-gone", false, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := newRelocateEnv(t)
			srv := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test", "alice")
			enableTestDelivery(t, env, srv)
			var claimsFrom []string
			env.app.remoteExecHook = func(cfg ssh.Config, _ time.Duration, script string) (ssh.Result, error) {
				if script == deploy.OwnerCommand() {
					return ssh.Result{Stdout: "none"}, nil
				}
				env.sshTo = append(env.sshTo, cfg.Host)
				if !strings.Contains(script, "*.claim") {
					return ssh.Result{}, nil
				}
				claimsFrom = append(claimsFrom, cfg.Host)
				if cfg.Host != "192.0.2.10" {
					return ssh.Result{}, nil
				}
				if !tc.oldReach {
					return ssh.Result{}, errors.New("connection timed out")
				}
				// An activation made on the old host after the last subscription sync.
				return ssh.Result{Stdout: claim + " " + device + "\n"}, nil
			}
			args := []string{"edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint}
			if tc.oldHostGone {
				args = append(args, "--old-host-gone")
			}

			env.app.dryRun = true
			if err := env.run(env.app.newServerSetHostCmd(), args...); err != nil {
				t.Fatalf("preview: %v\n%s", err, env.out)
			}
			wantPreview := "- device activations: copied from 192.0.2.10 before the switch"
			if tc.oldHostGone {
				wantPreview = "- device activations: activations recorded on 192.0.2.10 since the last sync are lost"
			}
			if !strings.Contains(env.out.String(), wantPreview) {
				t.Fatalf("preview does not say what happens to activations:\n%s", env.out)
			}
			if len(claimsFrom) != 0 {
				t.Fatal("the preview contacted the delivery host")
			}
			env.app.dryRun = false

			err := env.run(env.app.newServerSetHostCmd(), args...)
			after, gerr := env.app.store.GetServerByName(env.app.ctx, "edge")
			if gerr != nil {
				t.Fatal(gerr)
			}
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "--old-host-gone") {
					t.Fatalf("set-host without the old host's activations: %v", err)
				}
				if after.Host != "192.0.2.10" {
					t.Fatal("the record moved although the activations were not saved")
				}
				return
			}
			if err != nil {
				t.Fatalf("set-host: %v\n%s", err, env.out)
			}
			if after.Host != "198.51.100.20" {
				t.Fatalf("host = %s", after.Host)
			}
			saved, rerr := os.ReadFile(filepath.Join(env.app.managedInviteDir(), claim))
			if tc.wantClaim {
				if rerr != nil || string(saved) != device {
					t.Fatalf("activation from the old host was not saved: %q %v", saved, rerr)
				}
				if len(claimsFrom) != 1 || claimsFrom[0] != "192.0.2.10" {
					t.Fatalf("activations read from %v, want the old address once", claimsFrom)
				}
			} else if rerr == nil {
				t.Fatal("an activation appeared although the old host was not read")
			}
		})
	}
}

func TestServerInitStopsWhenSubscriptionsAreNotCopiedToANewHost(t *testing.T) {
	for _, tc := range []struct {
		name            string
		bundles, onHost bool
		init, allow     bool
		wantErr         bool
	}{
		{name: "new host", bundles: true, init: true, wantErr: true},
		{name: "explicit choice", bundles: true, init: true, allow: true},
		{name: "host already has a copy", bundles: true, onHost: true, init: true},
		{name: "nothing to deliver yet", init: true},
		{name: "plain deploy", bundles: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearRenderEnv(t)
			app, srv := openUpgradeFixture(t)
			app.dryRun = false
			fakeRemote(t, app)
			if tc.bundles {
				writeDeliveryFixture(t, app.dataDir)
			}
			if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
				t.Fatal(err)
			}
			app.allowEmptyDelivery = tc.allow
			app.remoteFileHook = func(ssh.Config, string, string) error { return errors.New("link lost") }
			app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
				if cmd != deliveryPresentScript() {
					return ssh.Result{Stdout: "CERT_END=1\n" + plainSettingsAnswer}, nil // the certificate is not from XrayKeeper
				}
				if tc.onHost {
					return ssh.Result{Stdout: "present\n"}, nil
				}
				return ssh.Result{Stdout: "absent\n"}, nil
			}
			var out strings.Builder
			app.writer = &out
			_, _, err := captureStdoutStderr(t, func() error { return app.initOrDeployServer(srv, tc.init) })
			if (err != nil) != tc.wantErr || err != nil && !strings.Contains(err.Error(), "--allow-empty-delivery") {
				t.Fatalf("init: %v", err)
			}
			if err == nil && !strings.Contains(out.String(), "subscriptions were not copied") {
				t.Fatalf("no warning about the failed copy: %s", out.String())
			}
		})
	}
}
