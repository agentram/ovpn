package cli

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/subscription"
)

func setInfo(t *testing.T, app *App, args ...string) error {
	t.Helper()
	cmd := app.newSubscriptionSetInfoCmd()
	cmd.SetArgs(args)
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	return cmd.Execute()
}

func managedInfo(t *testing.T, app *App) subscription.Info {
	t.Helper()
	store, err := subscription.Open(app.managedBundleDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	bundles, err := store.Managed()
	if err != nil || len(bundles) != 1 {
		t.Fatalf("%d bundles, %v", len(bundles), err)
	}
	if bundles[0].Info == nil {
		return subscription.Info{}
	}
	return *bundles[0].Info
}

func TestSubscriptionInfoReachesEverySubscription(t *testing.T) {
	app, out := newPlainXHTTPApp(t)
	// Saved before the first subscription exists.
	if err := setInfo(t, app, "--support-url", "https://t.me/example", "--announce", "Hello"); err != nil {
		t.Fatal(err)
	}
	issued := issueForAlice(t, app, "--format", "link")
	if want := (subscription.Info{SupportURL: "https://t.me/example", Announce: "Hello"}); issued.Info == nil || *issued.Info != want {
		t.Fatalf("a new subscription has %+v", issued.Info)
	}

	// A change needs no answer from the VPN servers, and a value that is not given stays.
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) { return nil, errors.New("offline") }
	if err := setInfo(t, app, "--announce", "", "--web-page-url", "https://example.test/vpn"); err != nil {
		t.Fatal(err)
	}
	want := subscription.Info{SupportURL: "https://t.me/example", PageURL: "https://example.test/vpn"}
	if got := managedInfo(t, app); got != want {
		t.Fatalf("after a change: %+v", got)
	}

	// An older publisher in the same workspace drops the values; the next sync returns them.
	path := filepath.Join(app.managedBundleDir(), issued.ID+".json")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var older map[string]any
	if err := json.Unmarshal(raw, &older); err != nil {
		t.Fatal(err)
	}
	delete(older, "info")
	if raw, err = json.Marshal(older); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.syncManagedSubscriptions(); err == nil || !strings.Contains(err.Error(), "SUBSCRIPTION_NODE_UNAVAILABLE") {
		t.Fatalf("sync with an offline server: %v", err)
	}
	if got := managedInfo(t, app); got != want {
		t.Fatalf("after a sync: %+v", got)
	}

	out.Reset()
	app.sharedData = nil
	if err := app.newSubscriptionInfoCmd().Execute(); err != nil {
		t.Fatal(err)
	}
	var data subscription.Info
	if err := json.Unmarshal(app.sharedData, &data); err != nil || data != want || !strings.Contains(out.String(), "https://t.me/example") {
		t.Fatalf("shown: %s, %s", app.sharedData, out)
	}
}

func TestSubscriptionInfoRefusesBadValues(t *testing.T) {
	app, _ := newPlainXHTTPApp(t)
	for _, args := range [][]string{nil, {"--support-url", "http://example.test"}, {"--web-page-url", "example.test"},
		{"--announce", strings.Repeat("a", 201)}, {"--announce", "two\nlines"}} {
		if err := setInfo(t, app, args...); errtext.Code(err) != "INVALID_PARAMS" {
			t.Errorf("accepted %q", args)
		}
	}
	if _, err := os.Stat(app.subscriptionInfoPath()); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a refused value was saved")
	}

	if err := setInfo(t, app, "--announce", "Hello"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(app.subscriptionInfoPath())
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved file: %v %v", info, err)
	}
	if err := os.WriteFile(app.subscriptionInfoPath(), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := app.newSubscriptionInfoCmd().RunE(nil, nil); errtext.Code(err) != "SUBSCRIPTION_INFO_INVALID" {
		t.Fatalf("damaged file: %v", err)
	}
	if err := setInfo(t, app, "--announce", "Hello"); err != nil {
		t.Fatalf("a damaged file cannot be replaced: %v", err)
	}
}

func TestDeskCatalogOffersSubscriptionInfo(t *testing.T) {
	app := newTestAppWithLinkedUser(t)
	control := &deskControl{dataDir: filepath.Join(app.dataDir, "data"), template: app, interactive: true}
	found := map[string]operations.Action{}
	for _, action := range control.Catalog() {
		found[action.ID] = action
	}
	read, change := found["subscription.info"], found["subscription.set-info"]
	if read.Title == "" || read.Mutation || !change.Mutation || change.Destructive || len(change.Fields) != 3 {
		t.Fatalf("read %+v, change %+v", read, change)
	}
	for _, field := range change.Fields {
		if field.Secret || field.Required {
			t.Errorf("%+v", field)
		}
	}
	for _, step := range []operations.Request{
		{Action: "subscription.set-info", Values: map[string]string{"support-url": "https://t.me/example", "announce": ""}},
		{Action: "subscription.info"},
	} {
		plan, err := control.Prepare(app.ctx, step)
		if err != nil {
			t.Fatal(err)
		}
		result, err := control.Apply(app.ctx, plan, plan.Targets[0], false)
		if err != nil {
			t.Fatal(err)
		}
		var info subscription.Info
		if err := json.Unmarshal(result.Data, &info); err != nil || info != (subscription.Info{SupportURL: "https://t.me/example"}) {
			t.Fatalf("%s returns %s", step.Action, result.Data)
		}
	}
}

func TestSetInfoRetriesFailedCopy(t *testing.T) {
	app, _ := newPlainXHTTPApp(t)
	issueForAlice(t, app, "--format", "link")
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	host := &fakeDeliveryHost{fail: errors.New("connection refused")}
	host.install(t, app, srv.Host)
	if err := setInfo(t, app, "--announce", "Hello"); err == nil {
		t.Fatal("a failed copy is not reported")
	}
	if err := setInfo(t, app, "--announce", "Hello"); err == nil {
		t.Fatal("the same command reports success while the copy still fails")
	}
	host.fail = nil
	if err := setInfo(t, app, "--announce", "Hello"); err != nil {
		t.Fatal(err)
	}
	if host.applied != 1 || app.deliveryPending() {
		t.Fatalf("copies: %d, pending: %v", host.applied, app.deliveryPending())
	}
}

func TestDisabledSubscriptionFollowsInfo(t *testing.T) {
	app, _ := newPlainXHTTPApp(t)
	if err := setInfo(t, app, "--support-url", "https://t.me/old", "--announce", "Hello"); err != nil {
		t.Fatal(err)
	}
	bundle := issueForAlice(t, app, "--format", "link")
	store, err := subscription.Open(app.managedBundleDir())
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Revoke(bundle.ID); err != nil {
		t.Fatal(err)
	}
	if err := setInfo(t, app, "--support-url", "https://t.me/new", "--announce", ""); err != nil {
		t.Fatal(err)
	}
	if got := managedInfo(t, app); got != (subscription.Info{SupportURL: "https://t.me/new"}) {
		t.Fatalf("a disabled subscription shows %+v", got)
	}
	if after, err := store.Read(bundle.ID); err != nil || !after.Disabled || len(after.Entries) != 0 {
		t.Fatalf("the subscription came back: %+v, %v", after, err)
	}
}

func TestDamagedInfoDoesNotBlockAccess(t *testing.T) {
	app, out := newPlainXHTTPApp(t)
	if err := os.MkdirAll(filepath.Dir(app.subscriptionInfoPath()), 0o700); err != nil {
		t.Fatal(err)
	}
	damage := func() {
		if err := os.WriteFile(app.subscriptionInfoPath(), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	damage()
	if issued := issueForAlice(t, app, "--format", "link"); issued.Info != nil || len(issued.Entries) == 0 {
		t.Fatalf("issued %+v", issued)
	}
	if !strings.Contains(out.String(), "warning: the saved support contact") {
		t.Fatalf("the operator is not told: %s", out)
	}
	// A subscription that has a contact keeps it.
	if err := setInfo(t, app, "--support-url", "https://t.me/example"); err != nil {
		t.Fatal(err)
	}
	damage()
	if issued := issueForAlice(t, app, "--format", "code"); issued.Info == nil || issued.Info.SupportURL != "https://t.me/example" {
		t.Fatalf("a new code took the contact away: %+v", issued.Info)
	}
}
