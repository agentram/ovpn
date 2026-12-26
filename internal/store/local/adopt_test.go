package local

import (
	"context"
	"errors"
	"testing"

	"xraykeeper/internal/model"
)

func adoptedServer() Adopted {
	return Adopted{
		Server: &model.Server{Name: "main", Host: "203.0.113.10", Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22, XrayVersion: "26.12.22", Role: model.ServerRoleVPN,
			RealityPrivateKey: "private", RealityPublicKey: "public", RealityShortIDs: "abcd1234", RealityServerName: "www.example.test", RealityTarget: "www.example.test:443"},
		Users: []*model.User{
			{Username: "alice", UUID: "00000000-0000-4000-8000-000000000001", Email: "alice@global", Enabled: true, QuotaEnabled: true},
			{Username: "bob", UUID: "00000000-0000-4000-8000-000000000002", Email: "bob@global"},
		},
		Change:   "lastchange",
		Settings: map[string]string{"XRAYKEEPER_GRAFANA_PORT": "3100"},
	}
}

func TestSaveAdoptedSavesAllOrNothing(t *testing.T) {
	st, err := Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	files := 0 // 1 while the files of the server are written
	write := func() (func(), error) { files = 1; return func() { files = 0 }, nil }
	for name, save := range map[string]func() error{
		"a user who cannot be saved": func() error {
			adopted := adoptedServer()
			adopted.Users[1].Username = "alice"
			adopted.Files = write
			return st.SaveAdopted(t.Context(), adopted)
		},
		"files that cannot be written": func() error {
			adopted := adoptedServer()
			adopted.Files = func() (func(), error) { return nil, errors.New("the disk is full") }
			return st.SaveAdopted(t.Context(), adopted)
		},
		"a commit that fails": func() error {
			ctx, cancel := context.WithCancel(t.Context())
			adopted := adoptedServer()
			adopted.Differences = []string{"one"}
			adopted.Files = func() (func(), error) { cancel(); return write() }
			return st.SaveAdopted(ctx, adopted)
		},
	} {
		if err := save(); err == nil {
			t.Errorf("%s: no error", name)
		}
		servers, err := st.ListServers(t.Context())
		if err != nil || len(servers) > 0 || files != 0 {
			t.Errorf("%s: %d servers, files %d, %v", name, len(servers), files, err)
		}
		if known, err := st.KnowsChange(t.Context(), "lastchange"); err != nil || known {
			t.Errorf("%s: the change is known, %v", name, err)
		}
		if _, recorded, err := st.DeploySettings(t.Context(), 1); err != nil || recorded {
			t.Errorf("%s: the settings are saved, %v", name, err)
		}
	}
}

func TestAdoptedServerWaitsUntilItsDifferencesAreAccepted(t *testing.T) {
	st, err := Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	adopted := adoptedServer()
	adopted.Differences = []string{"one", "two"}
	if err := st.SaveAdopted(t.Context(), adopted); err != nil {
		t.Fatal(err)
	}
	if known, err := st.KnowsChange(t.Context(), "lastchange"); err != nil || !known {
		t.Errorf("the change is not known: %v", err)
	}
	if settings, recorded, err := st.DeploySettings(t.Context(), adopted.Server.ID); err != nil || !recorded || settings.Values["XRAYKEEPER_GRAFANA_PORT"] != "3100" {
		t.Errorf("settings %v, %v, %v", settings, recorded, err)
	}
	// An earlier release would deploy to a server that waits.
	var release string
	if err := st.db.QueryRow(`SELECT value FROM workspace_meta WHERE key='min_release'`).Scan(&release); err != nil || userVersion(t, st) != movedSchemaVersion || release != movedSchemaRelease {
		t.Errorf("an earlier release can open the workspace: %d, %q, %v", userVersion(t, st), release, err)
	}
	state := func() (*model.Server, int) {
		t.Helper()
		srv, err := st.GetServerByName(t.Context(), "main")
		if err != nil {
			t.Fatal(err)
		}
		differences, err := st.AdoptDifferences(t.Context(), srv.ID)
		if err != nil {
			t.Fatal(err)
		}
		return srv, len(differences)
	}
	srv, waiting := state()
	if srv.Enabled || srv.LastDeployAt != nil || waiting != 2 {
		t.Errorf("enabled %v, deployed %v, %d differences", srv.Enabled, srv.LastDeployAt, waiting)
	}
	users, err := st.ListUsers(t.Context(), srv.ID)
	if err != nil || len(users) != 2 || !users[0].QuotaEnabled || users[1].QuotaEnabled || users[1].Enabled {
		t.Errorf("users %+v, %v", users, err)
	}
	if err := st.SetAdoptDifferences(t.Context(), srv.ID, []string{"three"}); err != nil {
		t.Fatal(err)
	}
	if srv, waiting = state(); srv.Enabled || waiting != 1 {
		t.Errorf("enabled %v, %d differences after a new list", srv.Enabled, waiting)
	}
	// Enabling, the users and the end of the question are one step.
	broken := &model.User{ServerID: srv.ID, Username: "alice", UUID: "x", Email: "x@global"}
	if err := st.SaveUserChanges(t.Context(), UserChanges{Add: []*model.User{broken}, EnableServer: srv.ID, Accepted: true}); err == nil {
		t.Error("a user was saved twice")
	}
	if srv, waiting = state(); srv.Enabled || waiting != 1 {
		t.Errorf("enabled %v, %d differences after a failure", srv.Enabled, waiting)
	}
	if err := st.SaveUserChanges(t.Context(), UserChanges{EnableServer: srv.ID, Accepted: true}); err != nil {
		t.Fatal(err)
	}
	if srv, waiting = state(); !srv.Enabled || srv.LastDeployAt == nil || waiting != 0 {
		t.Errorf("enabled %v, deployed %v, %d differences after the acceptance", srv.Enabled, srv.LastDeployAt, waiting)
	}

	// A removed server leaves no question to a later one with its number.
	if err := st.DeleteServerByName(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveAdopted(t.Context(), adopted); err != nil {
		t.Fatal(err)
	}
	srv, _ = state()
	if err := st.DeleteServerByName(t.Context(), "main"); err != nil {
		t.Fatal(err)
	}
	if left, err := st.AdoptDifferences(t.Context(), srv.ID); err != nil || len(left) > 0 {
		t.Errorf("left %v, %v", left, err)
	}
}
