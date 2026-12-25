package cli

import (
	"encoding/json"
	"io"
	"strings"
	"testing"

	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/subscription"
)

// newPlainXHTTPApp publishes REALITY and plain XHTTP of one server for alice.
func newPlainXHTTPApp(t *testing.T) (*App, *strings.Builder) {
	t.Helper()
	app := newTestAppWithLinkedUser(t)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	srv.EnabledProfiles = model.EnabledProfilesCSV(srv.PrimaryProfile, model.TransportProfilePlainXHTTP)
	if err := app.store.UpdateServer(app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SetSubscriptionNode(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveAppliedSubscriptionNode(app.ctx, *srv); err != nil {
		t.Fatal(err)
	}
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return json.Marshal(model.UserStatusResponse{Users: []model.UserAccessStatus{{
			Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", EffectiveEnabled: true, HasRuntimeIdentity: true,
		}}})
	}
	app.deliveryCheckHook = func(string, string) error { return nil }
	app.internal = true
	out := &strings.Builder{}
	app.writer = out
	return app, out
}

func issueForAlice(t *testing.T, app *App, args ...string) subscription.Bundle {
	t.Helper()
	cmd := app.newManagedSubscriptionCmd(false)
	cmd.SetArgs(append([]string{"--username", "alice", "--base-url", "https://delivery.example.test", "--qr=false"}, args...))
	cmd.SetOut(io.Discard)
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	store, err := subscription.Open(app.managedBundleDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bundles, err := store.Managed()
	if err != nil || len(bundles) != 1 {
		t.Fatalf("%d bundles, %v", len(bundles), err)
	}
	return bundles[0]
}

func TestNewSubscriptionLinkLeavesPlainXHTTPOutUntilAsked(t *testing.T) {
	app, out := newPlainXHTTPApp(t)
	bundle := issueForAlice(t, app, "--format", "link")
	if len(bundle.Entries) != 2 || len(bundle.LinkEntries()) != 1 {
		t.Fatalf("published %d profiles, link lists %d", len(bundle.Entries), len(bundle.LinkEntries()))
	}
	if !strings.Contains(out.String(), "--plain-xhttp") {
		t.Fatalf("the operator is not told: %s", out)
	}

	bundle = issueForAlice(t, app, "--format", "link", "--plain-xhttp")
	if len(bundle.LinkEntries()) != 2 {
		t.Fatal("the operator asked for the profile")
	}
	// Later codes, links and refreshes do not take it away.
	for _, format := range []string{"code", "link"} {
		if bundle = issueForAlice(t, app, "--format", format); len(bundle.LinkEntries()) != 2 {
			t.Fatalf("issuing a %s took the profile away", format)
		}
	}
	if err := app.syncManagedSubscriptions(); err != nil {
		t.Fatal(err)
	}
	if bundle = issueForAlice(t, app, "--format", "code", "--plain-xhttp=false"); len(bundle.LinkEntries()) != 1 {
		t.Fatal("the setting cannot be turned off")
	}
}

func TestPlainXHTTPLeadsToTheEncryptedProfile(t *testing.T) {
	const next = "xraykeeper server profile enable main vless-xhttp-vlessenc"
	for _, command := range []string{"enable", "switch"} {
		app := newTestAppWithServer(t, false)
		out := &strings.Builder{}
		app.writer = out
		cmd := app.newServerProfileCmd()
		cmd.SetArgs([]string{command, "main", model.TransportProfilePlainXHTTP})
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), "July 2026") || !strings.Contains(out.String(), next) {
			t.Fatalf("%s does not explain the limit: %s", command, out)
		}

		srv, err := app.store.GetServerByName(app.ctx, "main")
		if err != nil {
			t.Fatal(err)
		}
		check := checkLocalConfig(*srv)
		if check.Status != doctor.StatusWarn || !strings.Contains(strings.Join(check.Details, "\n"), next) {
			t.Fatalf("doctor gives no hint: %+v", check)
		}
		srv.EnabledProfiles += "," + model.TransportProfileVLESSEncXHTTP
		srv.VLESSClientEncryption = model.VLESSEncryptionClientPrefix + "example"
		srv.VLESSServerDecryption = model.VLESSEncryptionServerPrefix + "example"
		if details := strings.Join(checkLocalConfig(*srv).Details, "\n"); strings.Contains(details, "vless-xhttp-plain is not") {
			t.Fatalf("the hint stays after the change: %s", details)
		}
	}
	proxy := model.PlainXHTTPReplacement(model.Server{Name: "entry", Role: model.ServerRoleProxy})
	if strings.Contains(proxy, "profile enable") || !strings.Contains(proxy, model.TransportProfileTLSSelfSNIWeb) {
		t.Fatalf("a proxy cannot run the encrypted profile: %s", proxy)
	}
}
