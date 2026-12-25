package local

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"

	"xraykeeper/internal/model"
)

func addTestServer(t *testing.T, s *Store, name, host string) *model.Server {
	t.Helper()
	srv := &model.Server{
		Name: name, Host: host, Domain: name + ".example.test", SSHUser: "operator", SSHPort: 22,
		XrayVersion: "26.3.27", RealityPrivateKey: "priv", RealityPublicKey: "pub", RealityShortIDs: "abcd",
		RealityServerName: "www.example.test", RealityTarget: "www.example.test:443", Enabled: true,
	}
	if err := s.AddServer(context.Background(), srv); err != nil {
		t.Fatalf("add server %s: %v", name, err)
	}
	return srv
}

func TestForeignKeysSurviveReconnect(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// Drop the connection that ran the migrations; the pool opens a new one.
	s.db.SetMaxIdleConns(0)
	s.db.SetMaxIdleConns(2)
	var on int
	if err := s.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&on); err != nil {
		t.Fatal(err)
	}
	if on != 1 {
		t.Fatalf("foreign_keys = %d on a new connection, want 1", on)
	}
}

func TestServerDependentsAndDelete(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	proxy := addTestServer(t, s, "proxy", "192.0.2.1")
	edge := addTestServer(t, s, "edge", "192.0.2.2")
	spare := addTestServer(t, s, "spare", "192.0.2.3")
	for _, b := range []*model.Server{edge, spare} {
		if err := s.AddProxyBackend(ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: b.ID, Enabled: true, Priority: 100}); err != nil {
			t.Fatal(err)
		}
	}
	for _, srv := range []*model.Server{edge, spare} {
		if err := s.AddUser(ctx, &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-4111-8111-111111111111", Email: "alice@example.test", Enabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.SetSubscriptionNode(ctx, edge.ID, true); err != nil {
		t.Fatal(err)
	}

	d, err := s.ServerDependents(ctx, edge.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := ServerDependents{Users: 1, SubscriptionNode: true, Proxies: []string{"proxy"}}
	if !reflect.DeepEqual(d, want) {
		t.Fatalf("dependents = %+v, want %+v", d, want)
	}
	if err := s.DeleteProxyBackend(ctx, proxy.ID, spare.ID); err != nil {
		t.Fatal(err)
	}
	if d, err = s.ServerDependents(ctx, edge.ID); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.OnlyBackendOf, []string{"proxy"}) {
		t.Fatalf("only backend of = %v, want [proxy]", d.OnlyBackendOf)
	}
	if d, err = s.ServerDependents(ctx, proxy.ID); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(d.Backends, []string{"edge"}) {
		t.Fatalf("backends of proxy = %v, want [edge]", d.Backends)
	}

	if err := s.DeleteServerByName(ctx, "edge"); err != nil {
		t.Fatal(err)
	}
	for table, query := range map[string]string{
		"users":              `SELECT COUNT(*) FROM users WHERE server_id=?`,
		"subscription_nodes": `SELECT COUNT(*) FROM subscription_nodes WHERE server_id=?`,
		"proxy_backends":     `SELECT COUNT(*) FROM proxy_backends WHERE backend_server_id=?`,
	} {
		var n int
		if err := s.db.QueryRowContext(ctx, query, edge.ID).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s keeps %d rows of the removed server", table, n)
		}
	}
	users, err := s.ListUsers(ctx, spare.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(users) != 1 {
		t.Fatalf("users on other server = %d, want 1", len(users))
	}
}

func TestSubscriptionDeliveryHosts(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	edge := addTestServer(t, s, "edge", "192.0.2.2")
	addTestServer(t, s, "spare", "192.0.2.3")
	for i := 0; i < 2; i++ {
		if err := s.SetSubscriptionDelivery(ctx, edge.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	hosts, err := s.SubscriptionDeliveryServers(ctx)
	if err != nil || len(hosts) != 1 || hosts[0].Name != "edge" {
		t.Fatalf("delivery hosts = %v, %v", hosts, err)
	}
	if err := s.DeleteServerByName(ctx, "edge"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM delivery_hosts`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("delivery host rows after removal = %d, %v", n, err)
	}
}
