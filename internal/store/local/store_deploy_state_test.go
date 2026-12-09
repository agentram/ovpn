package local

import (
	"context"
	"testing"

	"ovpn/internal/model"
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
	if err := s.SetServerLastDeploy(ctx, id); err != nil {
		t.Fatal(err)
	}
	if err := s.RecordDeploySettings(ctx, id, hash); err != nil {
		t.Fatal(err)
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
		{"subscription", func(v *model.Server) error { return s.SetSubscriptionNode(ctx, v.ID, true) }},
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
	if !state.Delivery || state.Subscription != model.SubscriptionPending {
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
	if err := s.AddProxyBackend(ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: backend.ID, Enabled: true, Priority: 1}); err != nil {
		t.Fatal(err)
	}
	if state := deployState(t, ctx, s, proxy.ID); state.Deploy != model.DeployPending {
		t.Fatalf("attached backend not reported as pending: %+v", state)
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
