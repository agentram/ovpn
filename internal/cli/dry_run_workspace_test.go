package cli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/spf13/cobra"
	_ "modernc.org/sqlite"

	"ovpn/internal/model"
	"ovpn/internal/store/local"
)

// A dry run writes nothing under the data directory (#110).

// hashTree returns the SHA-256 of every file under dir, keyed by relative path.
func hashTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, path)
		if d.IsDir() {
			out[rel+"/"] = "dir"
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(raw)
		out[rel] = hex.EncodeToString(sum[:])
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertTreeUnchanged(t *testing.T, label string, before, after map[string]string) {
	t.Helper()
	for path, sum := range after {
		if before[path] != sum {
			t.Fatalf("%s changed %s", label, path)
		}
	}
	for path := range before {
		if _, ok := after[path]; !ok {
			t.Fatalf("%s removed %s", label, path)
		}
	}
}

// seedWorkspace writes a vpn server with a user, a proxy that routes to it, and no
// agent token, geodata or backups, and returns the data dir.
func seedWorkspace(t *testing.T) string {
	t.Helper()
	ctx := context.Background()
	dataDir := filepath.Join(t.TempDir(), "data")
	st, err := local.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	app := &App{ctx: ctx, store: st}
	vpn := addServerBackendTestServer(t, app, "main", model.ServerRoleVPN, "vpn-pub", "22222222-2222-2222-2222-222222222222")
	proxy := addServerBackendTestServer(t, app, "edge", model.ServerRoleProxy, "proxy-pub", "")
	if err := st.UpsertProxyBackend(ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: vpn.ID, Enabled: true, Priority: 10}); err != nil {
		t.Fatal(err)
	}
	for _, srv := range []*model.Server{vpn, proxy} {
		if err := st.AddUser(ctx, &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestDryRunCommandsLeaveEveryWorkspaceFileUnchanged(t *testing.T) {
	clearTelegramSetupEnv(t)
	setRuntimeBinaryOverrides(t)
	t.Setenv("OVPN_AGENT_TOKEN", "")
	t.Setenv("OVPN_PROXY_GEOSITE_PATH", "")
	t.Setenv("OVPN_PROXY_GEOIP_PATH", "")
	geodata := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte("geodata")) }))
	defer geodata.Close()
	t.Setenv("OVPN_PROXY_GEOSITE_URL", geodata.URL+"/geosite.dat")
	t.Setenv("OVPN_PROXY_GEOIP_URL", geodata.URL+"/geoip.dat")
	dataDir := seedWorkspace(t)
	scratch := isolateTempDir(t)
	previous := scanHostKeysFn
	scanHostKeysFn = func(*cobra.Command, string, int) ([]hostKey, error) {
		t.Fatal("a dry run scanned host keys to pin them")
		return nil, nil
	}
	t.Cleanup(func() { scanHostKeysFn = previous })
	before := hashTree(t, dataDir)

	for _, args := range [][]string{
		{"user", "add", "--username", "bob"},
		{"user", "rm", "--username", "alice"},
		{"user", "disable", "--username", "alice"},
		{"user", "expiry-set", "--username", "alice", "--date", "2099-01-02"},
		{"user", "quota-set", "--username", "alice", "--monthly-gb", "10"},
		{"user", "quota-reset", "--username", "alice"},
		{"user", "reconcile", "--from-server", "main", "--to-server", "edge", "--apply"},
		{"deploy", "main"},
		{"deploy", "edge"},
		{"server", "backup", "main"},
		{"user", "plan", "--action", "create", "--username", "bob"},
	} {
		if _, err := runRoot(t, append([]string{"--data-dir", dataDir, "--dry-run"}, args...)...); err != nil {
			t.Fatalf("%s --dry-run: %v", strings.Join(args, " "), err)
		}
		assertTreeUnchanged(t, strings.Join(args, " ")+" --dry-run", before, hashTree(t, dataDir))
		assertNoScratch(t, strings.Join(args, " ")+" --dry-run", scratch)
	}
	// Refused and failing previews keep the workspace and leave no copy of it behind.
	for _, args := range [][]string{
		{"server", "set-xray-version", "main", "v26.4.1"},
		{"server", "add", "--name", "new", "--host", "203.0.113.9", "--domain", "new.example.test", "--trust-fingerprint", "SHA256:AAAA"},
		{"user", "add", "--username", "bob", "--email", "not an email"},
	} {
		if _, err := runRoot(t, append([]string{"--data-dir", dataDir, "--dry-run"}, args...)...); err == nil {
			t.Fatalf("%s --dry-run: expected an error", strings.Join(args, " "))
		}
		assertTreeUnchanged(t, strings.Join(args, " ")+" --dry-run", before, hashTree(t, dataDir))
		assertNoScratch(t, strings.Join(args, " ")+" --dry-run", scratch)
	}
}

// isolateTempDir points the temporary directory of the process at an empty directory
// and returns it, so a test can check what a command leaves there.
func isolateTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	return dir
}

func assertNoScratch(t *testing.T, label, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "ovpn-") {
			t.Fatalf("%s left %s in the temporary directory", label, e.Name())
		}
	}
}

// TestDryRunNextToALiveWriter covers a workspace that Desk or another command holds
// open: the database has a write-ahead log, and a crashed writer can leave one alone.
func TestDryRunNextToALiveWriter(t *testing.T) {
	clearTelegramSetupEnv(t)
	dataDir := seedWorkspace(t)
	scratch := isolateTempDir(t)
	ctx := context.Background()
	writer, err := local.Open(ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	for _, name := range []string{"main", "edge"} {
		srv, err := writer.GetServerByName(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		if err := writer.AddUser(ctx, &model.User{ServerID: srv.ID, Username: "bob", UUID: "33333333-3333-3333-3333-333333333333", Email: "bob@global", Enabled: true, QuotaEnabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(dataDir, "ovpn.db-wal")); err != nil {
		t.Fatalf("the writer keeps no log: %v", err)
	}
	before := hashTree(t, dataDir)
	out, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "user", "rm", "--username", "bob")
	if err != nil || !strings.Contains(out, "would remove user bob") {
		t.Fatalf("preview did not see the logged user: %v\n%s", err, out)
	}
	assertTreeUnchanged(t, "dry run next to a live writer", before, hashTree(t, dataDir))
	assertNoScratch(t, "dry run next to a live writer", scratch)

	// A log without its index, as a crashed writer leaves it.
	stale := filepath.Join(t.TempDir(), "stale")
	if err := os.MkdirAll(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"ovpn.db", "ovpn.db-wal"} {
		raw, err := os.ReadFile(filepath.Join(dataDir, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stale, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before = hashTree(t, stale)
	out, err = runRoot(t, "--data-dir", stale, "--dry-run", "user", "rm", "--username", "bob")
	if err != nil || !strings.Contains(out, "would remove user bob") {
		t.Fatalf("preview did not recover the log: %v\n%s", err, out)
	}
	assertTreeUnchanged(t, "dry run on a crashed log", before, hashTree(t, stale))
}

// TestDryRunOnA1112WorkspaceLeavesItUnchanged previews a deploy of a real 1.11.2
// workspace: the preview renders what 1.11.2 rendered and the workspace stays 1.11.2.
func TestDryRunOnA1112WorkspaceLeavesItUnchanged(t *testing.T) {
	clearTelegramSetupEnv(t)
	clearRenderEnv(t)
	setRuntimeBinaryOverrides(t)
	dump, err := os.ReadFile(filepath.Join(upgradeFixtureDir, "ovpn-state.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	scratch := isolateTempDir(t)
	before := hashTree(t, dataDir)
	if _, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "deploy", "edge"); err != nil {
		t.Fatalf("deploy --dry-run on 1.11.2 state: %v", err)
	}
	assertTreeUnchanged(t, "dry run on 1.11.2 state", before, hashTree(t, dataDir))
	assertNoScratch(t, "dry run on 1.11.2 state", scratch)
}

func TestDryRunReadsAnOlderSchemaWithoutUpgradingIt(t *testing.T) {
	clearTelegramSetupEnv(t)
	setRuntimeBinaryOverrides(t)
	dataDir := seedWorkspace(t)
	// Make the workspace look older: drop a table that the current schema creates.
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("DROP TABLE user_tags"); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before := hashTree(t, dataDir)
	if _, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "deploy", "main"); err != nil {
		t.Fatalf("deploy --dry-run on an older schema: %v", err)
	}
	assertTreeUnchanged(t, "dry run on an older schema", before, hashTree(t, dataDir))
	db, err = sql.Open("sqlite", filepath.Join(dataDir, "ovpn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var tables int
	if err := db.QueryRow("SELECT COUNT(*) FROM sqlite_master WHERE name='user_tags'").Scan(&tables); err != nil || tables != 0 {
		t.Fatalf("dry run upgraded the schema: %d %v", tables, err)
	}
}

func TestDryRunDoesNotCreateAWorkspace(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "missing")
	_, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "user", "rm", "--username", "alice")
	if err == nil || !strings.Contains(err.Error(), "does not create it") {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("dry run created the workspace: %v", err)
	}
}

func TestDryRunPreviewsValidateLikeTheChange(t *testing.T) {
	clearTelegramSetupEnv(t)
	dataDir := seedWorkspace(t)
	if _, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "user", "add", "--username", "bob", "--email", "not an email"); err == nil || !strings.Contains(err.Error(), "email is invalid") {
		t.Fatalf("user add --dry-run accepted an invalid email: %v", err)
	}

	// A canonical identity from an enabled server that the store would reject must
	// fail the preview of a disabled server that still has the user.
	dir := t.TempDir()
	st, err := local.Open(context.Background(), dir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	app := &App{ctx: context.Background(), store: st, dryRun: true}
	src := addGlobalUsersTestServer(t, app.store, "main")
	target := addGlobalUsersTestServer(t, app.store, "spare")
	for _, srv := range []*model.Server{src, target} {
		if err := app.store.AddUser(app.ctx, &model.User{ServerID: srv.ID, Username: "alice", UUID: "11111111-1111-1111-1111-111111111111", Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
			t.Fatal(err)
		}
	}
	target.Enabled = false
	if err := app.store.UpdateServer(app.ctx, target); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := app.canonicalUsersOnServer(*target); err != nil {
		t.Fatalf("valid preview: %v", err)
	}
	raw, err := sql.Open("sqlite", filepath.Join(dir, "ovpn.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec("UPDATE users SET email='not an email' WHERE server_id=? AND username='alice'", src.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := app.canonicalUsersOnServer(*target); err == nil || !strings.Contains(err.Error(), "email is invalid") {
		t.Fatalf("preview accepted an update the store rejects: %v", err)
	}
}

func TestInterruptedDryRunRemovesItsCopies(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("SIGHUP is ignored in this process")
	}
	dataDir := seedWorkspace(t)
	scratch := isolateTempDir(t)
	exited := make(chan int, 1)
	exitOnSignal = func(code int) { exited <- code }
	t.Cleanup(func() { exitOnSignal = os.Exit })

	app := &App{ctx: context.Background(), dataDir: dataDir, dryRun: true}
	app.removeOnSignal()
	defer app.stopSignals()
	st, err := local.OpenForDryRun(app.ctx, dataDir)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if _, err := app.tempDir(); err != nil {
		t.Fatal(err)
	}
	if len(mustReadDir(t, scratch)) != 2 {
		t.Fatal("expected a snapshot and a scratch directory")
	}
	if err := syscall.Kill(os.Getpid(), syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	select {
	case code := <-exited:
		if code != 128+int(syscall.SIGHUP) {
			t.Fatalf("exit code %d", code)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the signal was not handled")
	}
	assertNoScratch(t, "interrupted dry run", scratch)
	if _, err := app.tempDir(); err == nil {
		t.Fatal("a stopping command created new scratch files")
	}
}

func mustReadDir(t *testing.T, dir string) []os.DirEntry {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestDryRunSetupWatchesSignalsBeforeAnySnapshot(t *testing.T) {
	dataDir := seedWorkspace(t)
	for _, tc := range []struct {
		args    []string
		dataDir string
		watch   bool
	}{
		// user plan opens its snapshot itself, after the root setup.
		{[]string{"user", "plan"}, dataDir, true},
		{[]string{"user", "rm"}, dataDir, true},
		// A failed setup stops watching.
		{[]string{"user", "rm"}, filepath.Join(t.TempDir(), "missing"), false},
	} {
		app := &App{ctx: context.Background()}
		root := newRootCmd(app)
		cmd, _, err := root.Find(tc.args)
		if err != nil {
			t.Fatal(err)
		}
		for flag, value := range map[string]string{"data-dir": tc.dataDir, "dry-run": "true"} {
			if err := root.PersistentFlags().Set(flag, value); err != nil {
				t.Fatal(err)
			}
		}
		cmd.SetContext(context.Background())
		_ = root.PersistentPreRunE(cmd, nil)
		watching := app.stopSignals != nil
		app.closeOwnedStore()
		app.stopSignalCleanup()
		if watching != tc.watch {
			t.Fatalf("%v in %s: watching signals %v, want %v", tc.args, filepath.Base(tc.dataDir), watching, tc.watch)
		}
	}
}
