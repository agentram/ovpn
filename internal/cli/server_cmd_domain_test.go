package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"xraykeeper/internal/model"
)

func TestServerSetDomain(t *testing.T) {
	previous := lookupHostFn
	t.Cleanup(func() { lookupHostFn = previous })
	app := newTestAppWithServer(t, false)
	out := &bytes.Buffer{}
	app.writer = out
	srv, err := app.store.GetServerByName(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	for _, records := range [][]string{nil, {"198.51.100.9", srv.Host}} {
		lookupHostFn = func(_ context.Context, name string) ([]string, error) {
			if name == srv.Host {
				return []string{srv.Host}, nil
			}
			return records, nil
		}
		out.Reset()
		runServerCommand(t, app, "set-domain", "main", map[bool]string{true: "VPN.example.org", false: "vpn.example.net"}[records == nil])
		if warned := strings.Contains(out.String(), "does not point to"); warned != (records == nil) {
			t.Errorf("records %v: %s", records, out)
		}
	}
	if srv, _ = app.store.GetServerByName(context.Background(), "main"); srv.Domain != "vpn.example.net" {
		t.Errorf("domain %q", srv.Domain)
	}
	for _, wrong := range []string{"203.0.113.10", "https://vpn.example.org", "vpn", "a b.example.org"} {
		cmd := app.serverCmd()
		cmd.SetArgs([]string{"set-domain", "main", wrong})
		if err := cmd.Execute(); err == nil {
			t.Errorf("accepted %q", wrong)
		}
	}
	// The addresses of subscriptions follow the domain, so people have to import them again.
	if err := app.store.SetSubscriptionDelivery(context.Background(), srv.ID, true); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	runServerCommand(t, app, "set-domain", "main", "third.example.net")
	if !strings.Contains(out.String(), "warning: subscription delivery") {
		t.Errorf("no word about subscriptions:\n%s", out)
	}
	if srv, err = app.store.GetServerByName(context.Background(), "main"); err != nil {
		t.Fatal(err)
	}
	srv.EnabledProfiles = model.TransportProfileTLSSelfSNIWeb
	srv.PrimaryProfile = model.TransportProfileTLSSelfSNIWeb
	if err := app.store.UpdateServer(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	cmd := app.serverCmd()
	cmd.SetArgs([]string{"set-domain", "main", "other.example.org"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "delivery main --disable") {
		t.Errorf("changed the domain of a server that delivers subscriptions: %v", err)
	}
	if err := app.store.SetSubscriptionDelivery(context.Background(), srv.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Errorf("changed the domain of the TLS profile: %v", err)
	}
}
