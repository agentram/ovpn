package local

import (
	"context"
	"testing"

	"xraykeeper/internal/model"
)

func deployState(t *testing.T, ctx context.Context, s *Store, id int64) model.ServerDeployState {
	t.Helper()
	state, err := s.ServerDeployState(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return state
}

func markDeployed(t *testing.T, ctx context.Context, s *Store, id int64) {
	t.Helper()
	srv, err := s.GetServerByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	hash, err := s.DeploySettingsHash(ctx, *srv)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeploy(ctx, id, hash); err != nil {
		t.Fatal(err)
	}
}

func TestClearDeployForgetsOnlyTheDeploy(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := mustAddStoreTestServer(t, ctx, s, storeCRUDServer("edge-a", model.ServerRoleVPN))
	other := mustAddStoreTestServer(t, ctx, s, storeCRUDServer("edge-b", model.ServerRoleVPN))
	markDeployed(t, ctx, s, srv.ID)
	markDeployed(t, ctx, s, other.ID)
	if err := s.ClearDeploy(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	got, err := s.GetServerByID(ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.LastDeployAt != nil || got.Host != srv.Host || got.RealityPrivateKey != srv.RealityPrivateKey {
		t.Fatalf("after ClearDeploy: %+v", got)
	}
	if state := deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployNever {
		t.Fatalf("state: %+v", state)
	}
	if state := deployState(t, ctx, s, other.ID); state.Deploy != model.DeployCurrent {
		t.Fatalf("another server changed: %+v", state)
	}
}

func TestServerDeployStateFollowsSettingsThatNeedDeploy(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := mustAddStoreTestServer(t, ctx, s, storeCRUDServer("edge-a", model.ServerRoleVPN))

	state := deployState(t, ctx, s, srv.ID)
	if state.Deploy != model.DeployNever || state.Subscription != model.SubscriptionOff || state.Delivery || !state.HasDomain || state.LastDeployAt != "" {
		t.Fatalf("new server: %+v", state)
	}
	if err := s.SetServerLastDeploy(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployUnknown || state.LastDeployAt == "" {
		t.Fatalf("deploy from an earlier version: %+v", state)
	}
	markDeployed(t, ctx, s, srv.ID)
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployCurrent {
		t.Fatalf("after deploy: %+v", state)
	}

	changes := []struct {
		name  string
		apply func(*model.Server) error
	}{
		{"profile", func(v *model.Server) error {
			v.EnabledProfiles = model.TransportProfileRealityTCPVision + "," + model.TransportProfilePlainXHTTP
			return s.UpdateServer(ctx, v)
		}},
		{"xray", func(v *model.Server) error { v.XrayVersion = "26.7.28"; return s.UpdateServer(ctx, v) }},
		{"reality target", func(v *model.Server) error { v.RealityTarget = "www.example.org:443"; return s.UpdateServer(ctx, v) }},
		{"delivery", func(v *model.Server) error { return s.SetSubscriptionDelivery(ctx, v.ID, true) }},
	}
	for _, change := range changes {
		current, err := s.GetServerByID(ctx, srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := change.apply(current); err != nil {
			t.Fatal(err)
		}
		if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployPending {
			t.Fatalf("%s change not reported as pending: %+v", change.name, state)
		}
		markDeployed(t, ctx, s, srv.ID)
		if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployCurrent {
			t.Fatalf("%s change still pending after deploy: %+v", change.name, state)
		}
	}
	// Publication is synchronised without a deploy and is reported on its own.
	if err := s.SetSubscriptionNode(ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); !state.Delivery || state.Subscription != model.SubscriptionPending || state.Deploy != model.DeployCurrent {
		t.Fatalf("delivery and opt-in not reported: %+v", state)
	}
	current, _ := s.GetServerByID(ctx, srv.ID)
	if err := s.SaveAppliedSubscriptionNode(ctx, *current); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Subscription != model.SubscriptionPublished {
		t.Fatalf("published subscription: %+v", state)
	}

	// A user change is applied at runtime and needs no deploy.
	if err := s.AddUser(ctx, &model.User{ServerID: srv.ID, Username: "alice", Email: "alice@example.invalid", UUID: "00000000-0000-4000-8000-000000000001", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployCurrent {
		t.Fatalf("user change reported as pending deploy: %+v", state)
	}

	// A later deploy by a version that records no fingerprint makes the state unknown.
	if _, err := s.db.Exec(`UPDATE servers SET last_deploy_at='2030-01-01T00:00:00Z' WHERE id=?`, srv.ID); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployUnknown {
		t.Fatalf("deploy by an older version kept a recorded state: %+v", state)
	}
	markDeployed(t, ctx, s, srv.ID)
	if _, err := s.db.Exec(`UPDATE servers SET deployed_settings='v0'||substr(deployed_settings, 3) WHERE id=?`, srv.ID); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployUnknown {
		t.Fatalf("other fingerprint version compared: %+v", state)
	}
	markDeployed(t, ctx, s, srv.ID)
	if err := s.ClearDeploySettings(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	if state = deployState(t, ctx, s, srv.ID); state.Deploy != model.DeployUnknown {
		t.Fatalf("cleared state: %+v", state)
	}
}

func TestServerDeployStateTracksHABackends(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	proxy := mustAddStoreTestServer(t, ctx, s, storeCRUDServer("entry-a", model.ServerRoleProxy))
	backend := mustAddStoreTestServer(t, ctx, s, storeCRUDServer("edge-a", model.ServerRoleVPN))
	markDeployed(t, ctx, s, proxy.ID)
	markDeployed(t, ctx, s, backend.ID)
	if err := s.AddProxyBackend(ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: backend.ID, Enabled: true, Priority: 1}); err != nil {
		t.Fatal(err)
	}
	if state := deployState(t, ctx, s, proxy.ID); state.Deploy != model.DeployPending {
		t.Fatalf("attached backend not pending on the entry server: %+v", state)
	}
	// The backend serves the entry server only after its own deploy.
	if state := deployState(t, ctx, s, backend.ID); state.Deploy != model.DeployPending {
		t.Fatalf("attached backend not pending itself: %+v", state)
	}
	markDeployed(t, ctx, s, proxy.ID)
	markDeployed(t, ctx, s, backend.ID)

	// The entry server routes to the backend address: a new address needs its deploy.
	current, err := s.GetServerByID(ctx, backend.ID)
	if err != nil {
		t.Fatal(err)
	}
	current.Host = "edge-a-new.example.net"
	if err := s.UpdateServer(ctx, current); err != nil {
		t.Fatal(err)
	}
	if state := deployState(t, ctx, s, proxy.ID); state.Deploy != model.DeployPending {
		t.Fatalf("backend address change not pending on the entry server: %+v", state)
	}
	current.ProxyServiceUUID = "00000000-0000-4000-8000-000000000002"
	if err := s.UpdateServer(ctx, current); err != nil {
		t.Fatal(err)
	}
	markDeployed(t, ctx, s, proxy.ID)
	markDeployed(t, ctx, s, backend.ID)
	current.ProxyServiceUUID = "00000000-0000-4000-8000-000000000003"
	if err := s.UpdateServer(ctx, current); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{proxy.ID, backend.ID} {
		if state := deployState(t, ctx, s, id); state.Deploy != model.DeployPending {
			t.Fatalf("service identity change not pending on server %d: %+v", id, state)
		}
	}
}

func TestServerDeployStateHidesIPAndReadsOlderWorkspaces(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	writer, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := storeCRUDServer("edge-a", model.ServerRoleVPN)
	srv.Domain = "192.0.2.10"
	mustAddStoreTestServer(t, ctx, writer, srv)
	if err := writer.SetServerLastDeploy(ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	// Simulate a workspace written before deploy state and delivery existed.
	for _, stmt := range []string{`ALTER TABLE servers DROP COLUMN deployed_settings`, `DROP TABLE delivery_hosts`, `DROP TABLE subscription_nodes`} {
		if _, err := writer.db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := OpenReadOnly(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	state := deployState(t, ctx, reader, srv.ID)
	if state.HasDomain || state.Delivery || state.Subscription != model.SubscriptionOff || state.Deploy != model.DeployUnknown {
		t.Fatalf("older workspace: %+v", state)
	}
}

// A deploy without its revision would count with the profiles and the version of the one before.
func TestDeployAndItsRevisionAreRecordedTogether(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	srv := addTestServer(t, s, "main", "192.0.2.10")
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER refuse BEFORE INSERT ON deploy_revisions BEGIN SELECT RAISE(ABORT, 'disk full'); END`); err != nil {
		t.Fatal(err)
	}
	rev := &model.DeployRevision{ServerID: srv.ID, Revision: "r", Status: "ok"}
	if err := s.RecordDeployRevision(ctx, rev, "hash"); err == nil {
		t.Fatal("the revision was saved")
	}
	if record, err := s.DeployRecord(ctx, srv.ID); err != nil || record.At != "" || record.Settings != "" {
		t.Errorf("%+v, %v", record, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER refuse`); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeployRevision(ctx, rev, "hash"); err != nil {
		t.Fatal(err)
	}
	if record, err := s.DeployRecord(ctx, srv.ID); err != nil || record.Settings == "" {
		t.Errorf("%+v, %v", record, err)
	}
	if last, err := s.LatestDeployRevision(ctx, srv.ID); err != nil || last == nil || last.Revision != "r" {
		t.Errorf("%+v, %v", last, err)
	}
}
