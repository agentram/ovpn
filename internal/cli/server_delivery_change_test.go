package cli

import (
	"strings"
	"testing"

	"ovpn/internal/model"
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
			disableFirst := strings.Contains(preview, "disable it first: `ovpn server delivery edge --disable`")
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
