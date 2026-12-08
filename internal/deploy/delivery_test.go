package deploy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ovpn/internal/model"
)

func renderDeliveryBundle(t *testing.T, profiles string, delivery bool) (compose, nginx string, dir string) {
	t.Helper()
	bundle, err := RenderBundle(Input{
		Server: model.Server{
			Name: "vpn-a", XrayVersion: "26.3.27", Domain: "vpn-a.example.net",
			PrimaryProfile: strings.Split(profiles, ",")[0], EnabledProfiles: profiles,
			RealityPrivateKey: "priv", RealityPublicKey: "pub", RealityShortIDs: "abcd",
			RealityServerName: "www.example.net", RealityTarget: "www.example.net:443",
		},
		Users:                []model.User{{Username: "alice", Email: "alice@global", UUID: "11111111-1111-1111-1111-111111111111", Enabled: true}},
		SubscriptionDelivery: delivery,
	})
	if err != nil {
		t.Fatalf("render bundle: %v", err)
	}
	t.Cleanup(func() { CleanupBundle(bundle) })
	raw, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	web, _ := os.ReadFile(filepath.Join(bundle.Dir, "web", "nginx.conf"))
	return string(raw), string(web), bundle.Dir
}

func TestRenderBundleSubscriptionDelivery(t *testing.T) {
	compose, nginx, dir := renderDeliveryBundle(t, model.TransportProfileTLSSelfSNIWeb, true)
	for _, want := range []string{
		"ovpn-delivery:",
		`"delivery", "--listen", "127.0.0.1:8088"`,
		`network_mode: "service:ovpn-web"`,
		"./delivery/bundles:/srv/delivery/bundles:ro",
		"./delivery/invites:/srv/delivery/invites\n",
	} {
		if !strings.Contains(compose, want) {
			t.Fatalf("compose misses %q:\n%s", want, compose)
		}
	}
	for _, path := range []string{"= /health", "^~ /sub/", "= /activate", "^~ /device/"} {
		if !strings.Contains(nginx, "location "+path+" {\n    proxy_pass http://127.0.0.1:8088;") {
			t.Fatalf("nginx does not forward %s:\n%s", path, nginx)
		}
	}
	if strings.Index(nginx, "/activate") > strings.Index(nginx, "location / {") {
		t.Fatal("delivery routes must come before the site fallback")
	}
	for _, sub := range []string{"bundles", "invites"} {
		info, err := os.Stat(filepath.Join(dir, "delivery", sub))
		if err != nil || info.Mode().Perm() != 0o700 {
			t.Fatalf("delivery/%s: %v %v", sub, info, err)
		}
	}
}

func TestRenderBundleWithoutSubscriptionDelivery(t *testing.T) {
	compose, nginx, dir := renderDeliveryBundle(t, model.TransportProfileTLSSelfSNIWeb, false)
	if strings.Contains(compose, "ovpn-delivery") || strings.Contains(nginx, "/activate") {
		t.Fatal("delivery rendered without being enabled")
	}
	if _, err := os.Stat(filepath.Join(dir, "delivery")); !os.IsNotExist(err) {
		t.Fatal("delivery directories rendered without delivery")
	}
}

// Without the self-SNI origin there is nothing to serve delivery from. Dropping it from the
// bundle would leave pushes and subscription URLs pointing at a server that no longer answers.
func TestRenderBundleRefusesDeliveryWithoutSelfSNIOrigin(t *testing.T) {
	for _, tc := range []struct {
		name string
		srv  model.Server
	}{
		{"no self-SNI profile", model.Server{
			Name: "vpn-a", XrayVersion: "26.3.27", Domain: "vpn-a.example.net",
			PrimaryProfile: model.TransportProfileRealityTCPVision, EnabledProfiles: model.TransportProfileRealityTCPVision,
			RealityPrivateKey: "priv", RealityPublicKey: "pub", RealityShortIDs: "abcd",
			RealityServerName: "www.example.net", RealityTarget: "www.example.net:443",
		}},
		{"HA proxy", model.Server{Name: "edge", Role: model.ServerRoleProxy, Domain: "edge.example.net"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bundle, err := RenderBundle(Input{Server: tc.srv, SubscriptionDelivery: true})
			if err == nil {
				CleanupBundle(bundle)
				t.Fatal("delivery was dropped from the bundle without an error")
			}
			if !strings.Contains(err.Error(), "subscription delivery on "+tc.srv.Name) {
				t.Fatalf("error does not name the delivery problem: %v", err)
			}
		})
	}
}
