package local

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"ovpn/internal/model"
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
