package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/subscription"
)

func profileCommand(t *testing.T, app *App, args ...string) string {
	t.Helper()
	out := &bytes.Buffer{}
	app.writer = out
	runServerCommand(t, app, append([]string{"profile"}, args...)...)
	return out.String()
}

// useNewXray moves the server to an Xray that Hysteria2 accepts.
func useNewXray(t *testing.T, app *App) {
	t.Helper()
	runServerCommand(t, app, "set-xray-version", "main", defaults.DefaultXrayVersion)
}

func newTestAppWithNewXray(t *testing.T) *App {
	t.Helper()
	app := newTestAppWithServer(t, false)
	useNewXray(t, app)
	return app
}

func TestTurningOnANewProfileNamesItsPort(t *testing.T) {
	app := newTestAppWithNewXray(t)
	if out := profileCommand(t, app, "enable", "main", "xhttp-reality"); strings.Contains(out, "firewall") || strings.Contains(out, "moves") {
		t.Errorf("443/tcp is open already:\n%s", out)
	}
	if out := profileCommand(t, app, "enable", "main", "hy2"); !strings.Contains(out, "open 443/udp in the firewall") || !strings.Contains(out, "server certificate main") {
		t.Errorf("no word about the port or the certificate:\n%s", out)
	}
	out := profileCommand(t, app, "switch", "main", model.TransportProfileTLSSelfSNIWeb)
	if !strings.Contains(out, "vless-xhttp-reality moves from 443/tcp to 8443/tcp") || !strings.Contains(out, "open 8443/tcp in the firewall") {
		t.Errorf("no word about the moved port:\n%s", out)
	}
	if out = profileCommand(t, app, "list", "main"); !strings.Contains(out, "8443/tcp") || !strings.Contains(out, "443/udp") {
		t.Errorf("the list has other ports:\n%s", out)
	}
	app.internal = true
	profileCommand(t, app, "list", "main")
	var result struct {
		Profiles []serverProfileRow `json:"profiles"`
	}
	if err := json.Unmarshal(app.sharedData, &result); err != nil {
		t.Fatal(err)
	}
	for _, row := range result.Profiles {
		if row.Name == model.TransportProfileHysteria2 && (row.Port != 443 || row.Network != "udp" || !row.Enabled) {
			t.Errorf("%+v", row)
		}
	}
}

func TestHysteria2IsRefusedOnAnEntryServer(t *testing.T) {
	app := newGlobalUsersTestApp(t)
	addServerBackendTestServer(t, app, "proxy-a", model.ServerRoleProxy, "proxy-pub", "")
	cmd := app.serverCmd()
	cmd.SetArgs([]string{"profile", "enable", "proxy-a", "hysteria2"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "only supported on vpn servers") {
		t.Fatalf("err = %v", err)
	}
	profileCommand(t, app, "enable", "proxy-a", "xhttp-reality")
}

func TestSetDomainIsRefusedWithHysteria2(t *testing.T) {
	app := newTestAppWithNewXray(t)
	profileCommand(t, app, "enable", "main", "hysteria2")
	cmd := app.serverCmd()
	cmd.SetArgs([]string{"set-domain", "main", "other.example.org"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Fatalf("err = %v", err)
	}
}

// People get a new profile with the next update of their subscription, unless a delivery server runs a
// program that refuses a whole list with a Hysteria2 link.
func TestSubscriptionsGetNewProfiles(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	useNewXray(t, app)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	alice, err := app.store.GetUser(app.ctx, srv.ID, "alice")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.SetSubscriptionNode(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	links := func() []string {
		t.Helper()
		current, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := app.store.SaveAppliedSubscriptionNode(app.ctx, *current); err != nil {
			t.Fatal(err)
		}
		old, err := app.oldDeliveryServer()
		if err != nil {
			t.Fatal(err)
		}
		applied, err := app.store.SubscriptionNodes(app.ctx)
		if err != nil {
			t.Fatal(err)
		}
		key := subscriptionIdentity(alice.UUID)
		node := subscriptionNode{server: applied[0], known: true, users: map[string]bool{"alice\x00" + key: true}, noHysteria2: old != ""}
		entries, err := app.managedEntries(subscription.Bundle{Owner: "alice", ManagedKey: key}, []subscriptionNode{node}, nil)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, entry := range entries {
			out = append(out, entry.Link)
		}
		return out
	}
	before := links()
	profileCommand(t, app, "enable", "main", "xhttp-reality")
	profileCommand(t, app, "enable", "main", "hysteria2")
	after := links()
	if len(before) != 1 || len(after) != 3 || after[0] != before[0] || !strings.Contains(after[1], "type=xhttp") || !strings.HasPrefix(after[2], "hysteria2://") {
		t.Fatalf("before %d, after %d links", len(before), len(after))
	}

	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := links(); len(got) != 2 {
		t.Errorf("delivery without a known version: %d links", len(got))
	}
	for core, want := range map[string]int{"2.2.0": 2, model.NewProfilesRelease: 3, "dev": 3} {
		if err := app.store.AddDeployRevision(app.ctx, &model.DeployRevision{ServerID: srv.ID, Revision: "r-" + core, Status: "ok", Description: "core=" + core + " commit=unknown"}); err != nil {
			t.Fatal(err)
		}
		if got := links(); len(got) != want {
			t.Errorf("delivery with %q: %d links, want %d", core, len(got), want)
		}
	}
}

func TestDropUsersKnowsHysteria2(t *testing.T) {
	var config serverConfig
	if err := json.Unmarshal([]byte(`{"inbounds":[{"tag":"hysteria2","settings":{"clients":[{"auth":"one","email":"a@global"},{"auth":"two","email":"b@global"}]}}]}`), &config.root); err != nil {
		t.Fatal(err)
	}
	dropped := config.dropUsers(func(uuid, _ string) bool { return uuid == "one" })
	if len(dropped) != 1 || dropped[0].UUID != "two" || config.withItsProfiles(model.Server{}).EnabledProfiles != model.TransportProfileHysteria2 {
		t.Fatalf("%+v", dropped)
	}
}

func TestDoctorLooksAtTheUDPPortOfHysteria2(t *testing.T) {
	app := newTestAppWithServer(t, false)
	srv := model.Server{EnabledProfiles: "vless-reality-tcp-vision,vless-xhttp-reality,hysteria2"}
	ports := checkedProfilePorts(srv)
	if len(ports) != 1 || ports[0] != (profilePort{label: "Hysteria2", number: 443, network: "udp"}) {
		t.Fatalf("%+v", ports)
	}
	var command string
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		command = cmd
		return ssh.Result{Stdout: "PORT_LISTEN=1\nPORT_UFW=blocked\n"}, nil
	}
	check := app.checkProfilePort(&ssh.Runner{DryRun: true}, ssh.Config{}, ports[0])
	if check.Status != doctor.StatusWarn || !strings.Contains(check.Message, "UDP/443") || !strings.Contains(check.Hint, "extra_udp_ports") {
		t.Errorf("%+v", check)
	}
	if !strings.Contains(command, "ss -lnuH") || !strings.Contains(command, "^443(/udp)?") {
		t.Error(command)
	}
	srv.EnabledProfiles = "vless-tcp-tls-selfsni-web,vless-xhttp-reality"
	if ports = checkedProfilePorts(srv); len(ports) != 1 || ports[0].number != 8443 || ports[0].network != "tcp" {
		t.Errorf("%+v", ports)
	}
}

func TestEnableSaysWhetherThePortIsOpen(t *testing.T) {
	for state, want := range map[string]string{
		"PORT_UFW=blocked\n":  "ufw allow 443/udp",
		"PORT_UFW=inactive\n": "port 443/udp is open on the server",
		"":                    "open 443/udp in the firewall",
	} {
		app := newTestAppWithNewXray(t)
		srv, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := app.store.RecordDeploy(app.ctx, srv.ID, ""); err != nil {
			t.Fatal(err)
		}
		app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
			if state == "" {
				return ssh.Result{}, errors.New("no connection")
			}
			return ssh.Result{Stdout: "PORT_LISTEN=0\n" + state}, nil
		}
		out := profileCommand(t, app, "enable", "main", "hysteria2")
		if !strings.Contains(out, want) || !strings.Contains(out, "user link --server main --username <user> --profile hysteria2") {
			t.Errorf("%q:\n%s", state, out)
		}
		if err := app.store.SetSubscriptionNode(app.ctx, srv.ID, true); err != nil {
			t.Fatal(err)
		}
		if out = profileCommand(t, app, "enable", "main", "xhttp-reality"); !strings.Contains(out, "managed subscription") {
			t.Error(out)
		}
	}
}

func TestUserProbeComparesProfiles(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	// Nothing answers at this address, and Xray refuses plain XHTTP to it.
	srv.Domain, srv.EnabledProfiles = "192.0.2.1", "vless-reality-tcp-vision,vless-xhttp-plain"
	srv.RealityPublicKey = "HE_LRXZuZUL8SjWSVWNvK2vNGmPcVOoVY2WmGOnUhxg"
	if err := app.store.UpdateServer(app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		out := &bytes.Buffer{}
		app.writer = out
		cmd := app.newUserProbeCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(append([]string{"--server", "main", "--username", "alice", "--timeout", "200ms"}, args...))
		err := cmd.Execute()
		return out.String(), err
	}
	out, err := run("--all-profiles")
	if err == nil || !strings.Contains(err.Error(), "1 of 2 profiles") || !strings.Contains(out, "does not work: timeout") || !strings.Contains(out, "not checked") {
		t.Errorf("%v\n%s", err, out)
	}
	out, err = run("--all-profiles", "--json")
	var report struct {
		Profiles []struct {
			Profile   string `json:"profile"`
			Success   *bool  `json:"success"`
			Checked   bool   `json:"checked"`
			ErrorCode string `json:"error_code"`
		} `json:"profiles"`
	}
	if jsonErr := json.Unmarshal([]byte(out), &report); err == nil || jsonErr != nil || len(report.Profiles) != 2 || report.Profiles[0].Success == nil || report.Profiles[0].ErrorCode != "timeout" || report.Profiles[1].Checked {
		t.Errorf("%v, %v\n%s", err, jsonErr, out)
	}
	if strings.Contains(out, "1111") || strings.Contains(out, "192.0.2.1") {
		t.Error("the report holds the address or the key")
	}
	for _, args := range [][]string{{"--speed-url", "https://example.net/file"}, {"--all-profiles", "--speed-url", "http://example.net/file"}, {"--all-profiles", "--profile", "vless-xhttp-plain"}} {
		if _, err := run(args...); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func TestXHTTPTLSFollowsTheTLSProfile(t *testing.T) {
	app := newTestAppWithServer(t, false)
	refused := func(want string, args ...string) {
		t.Helper()
		cmd := app.serverCmd()
		cmd.SilenceErrors, cmd.SilenceUsage = true, true
		cmd.SetArgs(append([]string{"profile"}, args...))
		if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: err = %v", args, err)
		}
	}
	refused("switch main vless-tcp-tls-selfsni-web", "enable", "main", "xhttp-tls")
	refused("switch main vless-tcp-tls-selfsni-web", "switch", "main", "xhttp-tls")
	profileCommand(t, app, "switch", "main", "tls")
	if out := profileCommand(t, app, "enable", "main", "xhttp-tls"); strings.Contains(out, "firewall") {
		t.Errorf("443/tcp is open already:\n%s", out)
	}
	profileCommand(t, app, "switch", "main", "xhttp-tls")
	refused("disable main vless-xhttp-tls", "disable", "main", "tls")
	if out := profileCommand(t, app, "switch", "main", "tcp"); !strings.Contains(out, "vless-xhttp-tls is off too") {
		t.Error(out)
	}
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil || srv.EnabledProfiles != model.TransportProfileRealityTCPVision {
		t.Fatalf("%q, %v", srv.EnabledProfiles, err)
	}
}
