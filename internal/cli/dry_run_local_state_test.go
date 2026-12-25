package cli

import (
	"bytes"
	"context"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/store/local"
)

// A dry run must leave local state as it found it (#107).

func failOnRemoteHTTP(t *testing.T) func(model.Server, string, string, any) ([]byte, error) {
	t.Helper()
	return func(_ model.Server, method, url string, _ any) ([]byte, error) {
		t.Errorf("dry run called the agent: %s %s", method, url)
		return nil, nil
	}
}

func usersSnapshot(t *testing.T, app *App, server string) []model.User {
	t.Helper()
	srv, err := app.store.GetServerByName(app.ctx, server)
	if err != nil {
		t.Fatalf("get server %s: %v", server, err)
	}
	users, err := app.store.ListUsers(app.ctx, srv.ID)
	if err != nil {
		t.Fatalf("list users on %s: %v", server, err)
	}
	return users
}

func TestUserMutationsDryRunLeaveLocalState(t *testing.T) {
	clearTelegramSetupEnv(t)
	app := newTestAppWithServer(t, true)
	app.remoteHTTPHook = failOnRemoteHTTP(t)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	expiry, err := model.ParseExpiryDate("2099-01-02")
	if err != nil {
		t.Fatal(err)
	}
	limit := int64(12345)
	blockedAt := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := app.store.AddUser(app.ctx, &model.User{
		ServerID:         srv.ID,
		Username:         "alice",
		UUID:             "11111111-1111-1111-1111-111111111111",
		Email:            "alice@global",
		Enabled:          true,
		ExpiryDate:       expiry,
		TrafficLimitByte: &limit,
		QuotaEnabled:     true,
		QuotaBlocked:     true,
		QuotaBlockedAt:   &blockedAt,
	}); err != nil {
		t.Fatal(err)
	}
	before := usersSnapshot(t, app, "main")

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"add", "--username", "bob"}, "dry-run: would add user bob (bob@global) on main"},
		{[]string{"rm", "--username", "alice"}, "dry-run: would remove user alice (alice@global) from main"},
		{[]string{"disable", "--username", "alice"}, "dry-run: would set user alice on main: enabled true -> false"},
		{[]string{"enable", "--username", "alice"}, "dry-run: would set user alice on main: enabled true -> true"},
		{[]string{"expiry-set", "--username", "alice", "--date", "2099-03-04"}, "expiry 2099-01-02 -> 2099-03-04"},
		{[]string{"expiry-clear", "--username", "alice"}, "expiry 2099-01-02 -> none"},
		{[]string{"quota-set", "--username", "alice", "--monthly-gb", "400", "--enabled=false"}, "quota 12345 bytes -> 429496729600 bytes (not enforced)"},
		{[]string{"quota-reset", "--username", "alice"}, "would clear the quota block of user alice on main (blocked in local state: true)"},
	} {
		stdout, _, err := captureStdoutStderr(t, func() error {
			cmd := app.userCmd()
			cmd.SetArgs(tc.args)
			return cmd.Execute()
		})
		if err != nil {
			t.Fatalf("user %s --dry-run: %v", strings.Join(tc.args, " "), err)
		}
		if !strings.Contains(stdout, tc.want) || !strings.Contains(stdout, "dry-run: local state and servers unchanged") {
			t.Fatalf("user %s --dry-run output misses %q:\n%s", strings.Join(tc.args, " "), tc.want, stdout)
		}
		if after := usersSnapshot(t, app, "main"); !reflect.DeepEqual(before, after) {
			t.Fatalf("user %s --dry-run changed local state:\nbefore %+v\nafter  %+v", strings.Join(tc.args, " "), before, after)
		}
	}
}

func TestUserReconcileApplyDryRunLeavesLocalState(t *testing.T) {
	clearTelegramSetupEnv(t)
	app := newGlobalUsersTestApp(t)
	src := addGlobalUsersTestServer(t, app.store, "main")
	addGlobalUsersTestServer(t, app.store, "target")
	if err := app.store.AddUser(app.ctx, &model.User{ServerID: src.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	cmd := app.userCmd()
	cmd.SetArgs([]string{"reconcile", "--from-server", "main", "--to-server", "target", "--apply"})
	stdout, _, err := captureStdoutStderr(t, cmd.Execute)
	if err != nil {
		t.Fatalf("reconcile --apply --dry-run: %v", err)
	}
	if !strings.Contains(stdout, "- add alice on target") || !strings.Contains(stdout, "dry-run: local state unchanged") {
		t.Fatalf("unexpected reconcile output:\n%s", stdout)
	}
	if users := usersSnapshot(t, app, "target"); len(users) != 0 {
		t.Fatalf("reconcile --apply --dry-run changed target users: %+v", users)
	}
}

func TestDeployDryRunRendersGlobalUsersWithoutSavingThem(t *testing.T) {
	clearTelegramSetupEnv(t)
	app := newGlobalUsersTestApp(t)
	src := addGlobalUsersTestServer(t, app.store, "main")
	target := addGlobalUsersTestServer(t, app.store, "second")
	for _, name := range []string{"carol", "alice"} {
		if err := app.store.AddUser(app.ctx, &model.User{ServerID: src.ID, Username: name, UUID: map[string]string{"alice": "11111111-1111-1111-1111-111111111112", "carol": "11111111-1111-1111-1111-111111111113"}[name], Email: name + "@global", Enabled: true, QuotaEnabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := app.store.AddUser(app.ctx, &model.User{ServerID: target.ID, Username: "bob", UUID: "11111111-1111-1111-1111-111111111114", Email: "bob@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	// A canonical row with quota off is saved with quota on; the preview must match.
	carol, err := app.store.GetUser(app.ctx, src.ID, "carol")
	if err != nil {
		t.Fatal(err)
	}
	carol.QuotaEnabled = false
	if err := app.store.UpdateUser(app.ctx, carol); err != nil {
		t.Fatal(err)
	}
	bundle, input, err := app.renderDeployBundle(*target, "", "")
	if err != nil {
		t.Fatalf("render deploy bundle: %v", err)
	}
	defer deploy.CleanupBundle(bundle)
	var rendered []string
	for _, u := range input.Users {
		rendered = append(rendered, u.Username)
	}
	if strings.Join(rendered, ",") != "alice,bob,carol" {
		t.Fatalf("preview rendered users %v, want alice,bob,carol", rendered)
	}
	if users := usersSnapshot(t, app, "second"); len(users) != 1 || users[0].Username != "bob" {
		t.Fatalf("deploy --dry-run saved materialized users: %+v", users)
	}

	// The real render saves the users and must produce the config the preview showed.
	app.dryRun = false
	realBundle, realInput, err := app.renderDeployBundle(*target, "", "")
	if err != nil {
		t.Fatalf("render deploy bundle: %v", err)
	}
	defer deploy.CleanupBundle(realBundle)
	if !bytes.Equal(bundle.ConfigRaw, realBundle.ConfigRaw) {
		t.Fatalf("preview config differs from the deployed config:\npreview %s\ndeploy  %s", bundle.ConfigRaw, realBundle.ConfigRaw)
	}
	for i := range input.Users {
		p, r := input.Users[i], realInput.Users[i]
		if p.Username != r.Username || p.UUID != r.UUID || p.Email != r.Email || p.Enabled != r.Enabled || p.QuotaEnabled != r.QuotaEnabled {
			t.Fatalf("preview user %+v differs from deployed user %+v", p, r)
		}
	}
	if users := usersSnapshot(t, app, "second"); len(users) != 3 {
		t.Fatalf("deploy did not save materialized users: %+v", users)
	}
}

// seedRootDataDir writes a server with one user and returns the data dir.
func seedRootDataDir(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := local.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	srv := addGlobalUsersTestServer(t, st, "main")
	if err := st.AddUser(ctx, &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func runRoot(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, _, err := captureStdoutStderr(t, func() error {
		root := newRootCmd(&App{ctx: context.Background()})
		root.SetArgs(args)
		root.SilenceUsage = true
		root.SilenceErrors = true
		return root.Execute()
	})
	return stdout, err
}

func TestRootDryRunNeverWritesLocalState(t *testing.T) {
	clearTelegramSetupEnv(t)
	dataDir := seedRootDataDir(t)

	stdout, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "user", "rm", "--username", "alice")
	if err != nil {
		t.Fatalf("user rm --dry-run: %v", err)
	}
	if !strings.Contains(stdout, "dry-run: would remove user alice") {
		t.Fatalf("unexpected user rm --dry-run output:\n%s", stdout)
	}

	// A deploy preview runs against the read-only store from start to end.
	setRuntimeBinaryOverrides(t)
	stdout, err = runRoot(t, "--data-dir", dataDir, "--dry-run", "deploy", "main")
	if err != nil {
		t.Fatalf("deploy --dry-run: %v", err)
	}
	if !strings.Contains(stdout, "dry-run complete; no deploy revision recorded") {
		t.Fatalf("unexpected deploy --dry-run output:\n%s", stdout)
	}

	// A command with no preview is refused once it tries to write.
	_, err = runRoot(t, "--data-dir", dataDir, "--dry-run", "server", "set-xray-version", "main", "v26.4.1")
	if err == nil || !strings.Contains(err.Error(), "has no --dry-run preview") {
		t.Fatalf("expected a dry-run refusal, got %v", err)
	}

	st, err := local.OpenReadOnly(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv, err := st.GetServerByName(context.Background(), "main")
	if err != nil {
		t.Fatal(err)
	}
	if srv.XrayVersion != "26.3.27" {
		t.Fatalf("dry run changed the server: xray %s", srv.XrayVersion)
	}
	if _, err := st.GetUser(context.Background(), srv.ID, "alice"); err != nil {
		t.Fatalf("dry run removed alice from local state: %v", err)
	}

	// Without --dry-run the same change applies.
	if _, err := runRoot(t, "--data-dir", dataDir, "server", "set-xray-version", "main", "v26.4.1"); err != nil {
		t.Fatalf("set-xray-version: %v", err)
	}
	st2, err := local.OpenReadOnly(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if srv, err := st2.GetServerByName(context.Background(), "main"); err != nil || srv.XrayVersion != "26.4.1" {
		t.Fatalf("set-xray-version did not apply: %+v %v", srv, err)
	}
}

func TestIsReadOnlyErrorMatchesQueryOnlyWrites(t *testing.T) {
	dataDir := seedRootDataDir(t)
	st, err := local.OpenForDryRun(context.Background(), dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	err = st.DeleteUser(context.Background(), 1, "alice")
	if !local.IsReadOnlyError(err) {
		t.Fatalf("expected a read-only error, got %v", err)
	}
	if local.IsReadOnlyError(nil) {
		t.Fatal("nil is not a read-only error")
	}
}
