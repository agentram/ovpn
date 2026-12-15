package cli

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
	} {
		if _, err := runRoot(t, append([]string{"--data-dir", dataDir, "--dry-run"}, args...)...); err != nil {
			t.Fatalf("%s --dry-run: %v", strings.Join(args, " "), err)
		}
		assertTreeUnchanged(t, strings.Join(args, " ")+" --dry-run", before, hashTree(t, dataDir))
	}
	if _, err := runRoot(t, "--data-dir", dataDir, "--dry-run", "server", "set-xray-version", "main", "v26.4.1"); err == nil {
		t.Fatal("expected a refusal for a command without a preview")
	}
	assertTreeUnchanged(t, "refused command", before, hashTree(t, dataDir))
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
