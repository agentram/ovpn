package local

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"

	"xraykeeper/internal/model"
)

func TestProxyRoutesAreSeededFromDeployedEntriesOnUpgrade(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	s, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	entry := addTestServer(t, s, "entry", "192.0.2.10")
	entry.Role = model.ServerRoleProxy
	fresh := addTestServer(t, s, "fresh-entry", "192.0.2.11")
	fresh.Role = model.ServerRoleProxy
	for _, srv := range []*model.Server{entry, fresh} {
		if err := s.UpdateServer(ctx, srv); err != nil {
			t.Fatal(err)
		}
	}
	enabled := addTestServer(t, s, "relay-a", "192.0.2.20")
	disabled := addTestServer(t, s, "relay-b", "192.0.2.21")
	for _, link := range []model.ProxyBackend{
		{ProxyServerID: entry.ID, BackendServerID: enabled.ID, Enabled: true},
		{ProxyServerID: entry.ID, BackendServerID: disabled.ID, Enabled: false},
		{ProxyServerID: fresh.ID, BackendServerID: disabled.ID, Enabled: false},
	} {
		if err := s.AddProxyBackend(ctx, &link); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.RecordDeploy(ctx, entry.ID, ""); err != nil {
		t.Fatal(err)
	}
	// An entry that cleanup disabled has no runtime left to route.
	cleaned := addTestServer(t, s, "cleaned-entry", "192.0.2.12")
	cleaned.Role = model.ServerRoleProxy
	cleaned.Enabled = false
	if err := s.UpdateServer(ctx, cleaned); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeploy(ctx, cleaned.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := s.AddProxyBackend(ctx, &model.ProxyBackend{ProxyServerID: cleaned.ID, BackendServerID: enabled.ID, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	// A workspace from an earlier version has no routes table.
	if _, err := s.db.ExecContext(ctx, `DROP TABLE proxy_routes`); err != nil {
		t.Fatal(err)
	}
	ro, err := OpenReadOnly(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if draining, err := ro.ListDrainingBackendServers(ctx, entry.ID); err != nil || len(draining) != 0 {
		t.Fatal("a read-only older workspace", draining, err)
	}
	if entries, err := ro.BackendEntryServers(ctx, enabled.ID); err != nil || !reflect.DeepEqual(entries, []int64{entry.ID}) {
		t.Fatal("a read-only older workspace", entries, err)
	}
	ro.Close()
	s.Close()

	s, err = Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// The deployed entry may still route to its disabled link; the fresh one routes nowhere.
	if entries, err := s.BackendEntryServers(ctx, disabled.ID); err != nil || !reflect.DeepEqual(entries, []int64{entry.ID}) {
		t.Fatal("upgrade lost a route of a deployed entry", entries, err)
	}
	if entries, err := s.BackendEntryServers(ctx, enabled.ID); err != nil || !reflect.DeepEqual(entries, []int64{entry.ID}) {
		t.Fatal("upgrade seeded a route of a cleaned-up entry", entries, err)
	}
	draining, err := s.ListDrainingBackendServers(ctx, entry.ID)
	if err != nil || len(draining) != 1 || draining[0].ID != disabled.ID {
		t.Fatal("disabled link is not draining", draining, err)
	}
	if err := s.SetProxyRoutes(ctx, entry.ID, []int64{enabled.ID}); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.BackendEntryServers(ctx, disabled.ID); err != nil || len(entries) != 0 {
		t.Fatal("a route survived the entry's deploy", entries, err)
	}
	// A second open does not seed again.
	s.Close()
	if s, err = Open(ctx, dir); err != nil {
		t.Fatal(err)
	}
	if entries, err := s.BackendEntryServers(ctx, disabled.ID); err != nil || len(entries) != 0 {
		t.Fatal("routes were seeded again", entries, err)
	}
	if err := s.DeleteServerByName(ctx, entry.Name); err != nil {
		t.Fatal(err)
	}
	var left int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM proxy_routes`).Scan(&left); err != nil || left != 0 {
		t.Fatal("server removal left routes", left, err)
	}
}

func TestProxyRoutesMigrateFromASchemaWithoutRoles(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	db, err := sql.Open(sqliteDriver, filepath.Join(dataDir, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	// The servers table of an early release, before roles existed.
	if _, err := db.Exec(`CREATE TABLE servers (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		name TEXT NOT NULL UNIQUE,
		host TEXT NOT NULL,
		domain TEXT NOT NULL,
		ssh_user TEXT NOT NULL,
		ssh_port INTEGER NOT NULL DEFAULT 22,
		ssh_identity_file TEXT NOT NULL DEFAULT '',
		ssh_known_hosts_file TEXT NOT NULL DEFAULT '',
		ssh_strict_host_key INTEGER NOT NULL DEFAULT 1,
		xray_version TEXT NOT NULL,
		reality_private_key TEXT NOT NULL,
		reality_public_key TEXT NOT NULL,
		reality_short_ids TEXT NOT NULL,
		reality_server_name TEXT NOT NULL,
		reality_target TEXT NOT NULL,
		enabled INTEGER NOT NULL DEFAULT 1,
		created_at TEXT NOT NULL,
		updated_at TEXT NOT NULL,
		last_deploy_at TEXT
	)`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dataDir)
	if err != nil {
		t.Fatal("the first open of an early workspace failed", err)
	}
	defer s.Close()
	if exists, err := s.tableExists(ctx, "proxy_routes"); err != nil || !exists {
		t.Fatal("routes table missing", err)
	}
}
