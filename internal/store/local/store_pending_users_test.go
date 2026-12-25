package local

import (
	"context"
	"path/filepath"
	"testing"

	"xraykeeper/internal/model"
)

func pendingFixture(t *testing.T) (*Store, string, *model.Server) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "data")
	st, err := Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	srv := &model.Server{Name: "main", Host: "192.0.2.1", Domain: "main.example.com", SSHUser: "root", SSHPort: 22, XrayVersion: "26.3.27",
		RealityPrivateKey: "priv", RealityPublicKey: "pub", RealityShortIDs: "abcd1234", RealityServerName: "www.example.com", RealityTarget: "www.example.com:443", Enabled: true}
	if err := st.AddServer(context.Background(), srv); err != nil {
		t.Fatal(err)
	}
	return st, dir, srv
}

func TestClearPendingUserChangesKeepsALaterChange(t *testing.T) {
	ctx := context.Background()
	st, _, srv := pendingFixture(t)
	change := PendingUserChange{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@example.com"}
	change.Quota = true
	if err := st.SaveUserChanges(ctx, UserChanges{Pending: []PendingUserChange{change}}); err != nil {
		t.Fatal(err)
	}
	applied, err := st.ListPendingUserChanges(ctx, srv.ID)
	if err != nil || len(applied) != 1 {
		t.Fatalf("waiting changes: %+v %v", applied, err)
	}
	change.Quota, change.Access = false, true
	if err := st.SaveUserChanges(ctx, UserChanges{Pending: []PendingUserChange{change}}); err != nil {
		t.Fatal(err)
	}
	if err := st.ClearPendingUserChanges(ctx, applied); err != nil {
		t.Fatal(err)
	}
	left, err := st.ListPendingUserChanges(ctx, 0)
	if err != nil || len(left) != 1 || !left[0].Access || !left[0].Quota {
		t.Fatalf("a later change was lost: %+v %v", left, err)
	}
	if err := st.DeleteServerByName(ctx, srv.Name); err != nil {
		t.Fatal(err)
	}
	if left, err = st.ListPendingUserChanges(ctx, 0); err != nil || len(left) != 0 {
		t.Fatalf("changes outlived their server: %+v %v", left, err)
	}
}

func TestSaveUserChangesIsAllOrNothing(t *testing.T) {
	ctx := context.Background()
	st, _, srv := pendingFixture(t)
	good := &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@example.com", Enabled: true}
	bad := &model.User{ServerID: srv.ID, Username: "bob", UUID: "22222222-2222-2222-2222-222222222222", Email: "not an email", Enabled: true}
	err := st.SaveUserChanges(ctx, UserChanges{Add: []*model.User{good, bad}})
	if err == nil {
		t.Fatal("saved an invalid user")
	}
	if users, err := st.ListUsers(ctx, srv.ID); err != nil || len(users) != 0 {
		t.Fatalf("a failed change left users behind: %+v %v", users, err)
	}
}

func TestReadOnlyWorkspaceOfAnOlderVersionHasNothingWaiting(t *testing.T) {
	ctx := context.Background()
	st, dir, _ := pendingFixture(t)
	if _, err := st.db.ExecContext(ctx, `DROP TABLE pending_user_changes`); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	old, err := OpenReadOnly(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err := old.ListPendingUserChanges(ctx, 0); err != nil || len(rows) != 0 {
		t.Fatalf("older workspace: %+v %v", rows, err)
	}
	old.Close()
	upgraded, err := Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	defer upgraded.Close()
	if exists, err := upgraded.tableExists(ctx, "pending_user_changes"); err != nil || !exists {
		t.Fatalf("the upgrade did not add the table: %v", err)
	}
}
