package cli

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"xraykeeper/internal/app"
	"xraykeeper/internal/model"
)

func TestSuccessfulDeployRecordsTheDeployedSettings(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	fakeRemote(t, a)
	srv, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	state, err := a.store.ServerDeployState(a.ctx, srv.ID)
	if err != nil || state.Deploy != model.DeployNever {
		t.Fatalf("deploy state before the first deploy = %q, %v", state.Deploy, err)
	}
	if _, _, err := captureStdoutStderr(t, func() error { return a.initOrDeployServer(*srv, false) }); err != nil {
		t.Fatal(err)
	}
	state, err = a.store.ServerDeployState(a.ctx, srv.ID)
	if err != nil || state.Deploy != model.DeployCurrent {
		t.Fatalf("deploy state after a successful deploy = %q, %v", state.Deploy, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(a.dataDir, "data", "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var recorded string
	if err := db.QueryRowContext(a.ctx, `SELECT deployed_settings FROM servers WHERE id=?`, srv.ID).Scan(&recorded); err != nil || recorded == "" {
		t.Fatalf("deploy fingerprint not recorded: %q %v", recorded, err)
	}
	// A settings change after the deploy reads as pending.
	srv.XrayVersion = "26.7.28"
	if err := a.store.UpdateServer(a.ctx, srv); err != nil {
		t.Fatal(err)
	}
	if state, err = a.store.ServerDeployState(a.ctx, srv.ID); err != nil || state.Deploy != model.DeployPending {
		t.Fatalf("deploy state after a settings change = %q, %v", state.Deploy, err)
	}
}

func TestReadServicePreviewsAnOldWorkspaceWithoutMigratingIt(t *testing.T) {
	dump, err := os.ReadFile(filepath.Join(upgradeFixtureDir, "ovpn-state.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "xraykeeper.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("restore 1.11.2 state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	page, err := app.ReadService{DataDir: dir}.Servers(context.Background(), "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("servers = %d, want the fixture's one server", len(page.Items))
	}
	got := page.Items[0]
	if got.Name != "edge" || got.Deploy != model.DeployUnknown || got.Subscription != model.SubscriptionOff || got.Delivery {
		t.Fatalf("1.11.2 server read as deploy=%q subscription=%q delivery=%v", got.Deploy, got.Subscription, got.Delivery)
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("a read-only preview changed the old workspace")
	}
	if _, err := os.Stat(path + "-wal"); err == nil {
		t.Fatal("a read-only preview opened the old workspace for writing")
	}
}
