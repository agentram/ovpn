package cli

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/version"
)

// The fixture in testdata/upgrade-1.11.2 is a SQL dump of state created with the 1.11.2 CLI from synthetic
// values: one server with the XHTTP, self-SNI TLS and VLESS Encryption profiles and three
// users. xray-config.json and links.txt are what 1.11.2 rendered from that state.
const upgradeFixtureDir = "testdata/upgrade-1.11.2"

// renderEnvKeys are environment overrides that change the rendered Xray config.
var renderEnvKeys = []string{
	"XRAYKEEPER_CONNECTION_DIAGNOSTICS",
	"XRAYKEEPER_XRAY_ACCESS_LOG",
	"XRAYKEEPER_SECURITY_PROFILE",
	"XRAYKEEPER_THREAT_DNS_SERVERS",
	"XRAYKEEPER_REALITY_LIMIT_FALLBACK_UPLOAD",
	"XRAYKEEPER_REALITY_LIMIT_FALLBACK_DOWNLOAD",
}

func clearRenderEnv(t *testing.T) {
	t.Helper()
	for _, key := range renderEnvKeys {
		t.Setenv(key, "")
		t.Setenv(key+"_FILE", "")
	}
}

// freeServers stands for servers that no other command works on.
func freeServers(ssh.Config) (func(), error) { return func() {}, nil }

// openUpgradeFixture copies the 1.11.2 state into a temporary data directory and opens it
// with the current store, which applies all pending migrations.
func openUpgradeFixture(t *testing.T) (*App, model.Server) {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join(upgradeFixtureDir, "ovpn-state.sql"))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(dir, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(dump)); err != nil {
		t.Fatalf("restore 1.11.2 state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	st, err := local.Open(ctx, dir)
	if err != nil {
		t.Fatalf("open 1.11.2 state with current store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	app := &App{ctx: ctx, store: st, dataDir: dir, dryRun: true, lockHook: freeServers}
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return nil, errors.New("remote access is not allowed in this test")
	}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, command string) (ssh.Result, error) {
		if strings.Contains(command, "CERT_END") {
			return ssh.Result{Stdout: "CERT_END=1\n"}, nil // the certificate is not from XrayKeeper
		}
		return ssh.Result{}, errors.New("remote access is not allowed in this test")
	}
	srv, err := st.GetServerByName(ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}
	return app, *srv
}

func renderFixtureConfig(t *testing.T, app *App, srv model.Server) map[string]any {
	t.Helper()
	bundle, _, err := app.renderDeployBundle(srv, "", "")
	if err != nil {
		t.Fatalf("render deploy bundle: %v", err)
	}
	defer deploy.CleanupBundle(bundle)
	var cfg map[string]any
	if err := json.Unmarshal(bundle.ConfigRaw, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

// quotaStatusHook answers the agent quota status request of a deployed server.
func quotaStatusHook(blocked ...string) func(model.Server, string, string, any) ([]byte, error) {
	return func(_ model.Server, method, url string, _ any) ([]byte, error) {
		if method != "GET" || !strings.Contains(url, "/quota/status") {
			return nil, errors.New("unexpected remote request in this test")
		}
		var status model.QuotaStatusResponse
		for _, email := range blocked {
			at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
			status.Users = append(status.Users, model.QuotaUserStatus{Email: email, QuotaEnabled: true, BlockedByQuota: true, BlockedAt: &at})
		}
		status.BlockedUsers = len(blocked)
		return json.Marshal(status)
	}
}

func golden1112Config(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(upgradeFixtureDir, "xray-config.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want map[string]any
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	return want
}

// dropStatsUserOnline removes the intended policy changes since 1.11.2: online user
// statistics for Desk (1.13.0) and inbound traffic counters for per-profile usage (1.19.0).
func dropStatsUserOnline(t *testing.T, cfg map[string]any) {
	t.Helper()
	policy, _ := cfg["policy"].(map[string]any)
	levels, _ := policy["levels"].(map[string]any)
	level0, _ := levels["0"].(map[string]any)
	if level0["statsUserOnline"] != true {
		t.Fatalf("policy.levels.0.statsUserOnline = %v, want true", level0["statsUserOnline"])
	}
	delete(level0, "statsUserOnline")
	system, _ := policy["system"].(map[string]any)
	for _, key := range []string{"statsInboundUplink", "statsInboundDownlink"} {
		if system[key] != true {
			t.Fatalf("policy.system.%s = %v, want true", key, system[key])
		}
		delete(system, key)
	}
}

func TestUpgradeFrom1112KeepsServerConfig(t *testing.T) {
	for _, tc := range []struct {
		name   string
		dryRun bool
	}{
		// A dry run renders local state only.
		{"preview", true},
		// A real deploy of an already deployed server first asks its agent for quota blocks.
		{"deployed server", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearRenderEnv(t)
			app, srv := openUpgradeFixture(t)
			if srv.LastDeployAt == nil {
				t.Fatal("fixture server must look already deployed")
			}
			app.dryRun = tc.dryRun
			app.remoteHTTPHook = quotaStatusHook()
			got := renderFixtureConfig(t, app, srv)
			dropStatsUserOnline(t, got)
			if want := golden1112Config(t); !reflect.DeepEqual(got, want) {
				t.Fatalf("config rendered from 1.11.2 state changed:\n%s", strings.Join(jsonDiffPaths("", want, got), "\n"))
			}
		})
	}
}

func TestUpgradeFrom1112QuotaBlockedUserLeavesRuntime(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	app.remoteHTTPHook = quotaStatusHook("bob@example.test")
	got := renderFixtureConfig(t, app, srv)
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "11111111-1111-4111-8111-111111111111") {
		t.Fatal("active user missing from rendered config")
	}
	if strings.Contains(string(raw), "22222222-2222-4222-8222-222222222222") {
		t.Fatal("quota-blocked user is still in the rendered config")
	}
	if strings.Contains(string(raw), "33333333-3333-4333-8333-333333333333") {
		t.Fatal("disabled user is in the rendered config")
	}
}

func TestUpgradeFrom1112KeepsClientLinks(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	// Users receive links after a deploy, so let the deploy-time parity steps run first.
	renderFixtureConfig(t, app, srv)
	current, err := app.store.GetServerByName(app.ctx, srv.Name)
	if err != nil {
		t.Fatal(err)
	}
	checkFixtureLinks(t, app, *current)
}

// checkFixtureLinks compares the links of all users with those that 1.11.2 made.
func checkFixtureLinks(t *testing.T, app *App, srv model.Server) {
	t.Helper()
	f, err := os.Open(filepath.Join(upgradeFixtureDir, "links.txt"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	checked := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 4096), 1<<20)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) != 3 {
			continue
		}
		profile, username, want := fields[0], fields[1], fields[2]
		u, err := app.store.GetUser(app.ctx, srv.ID, username)
		if err != nil {
			t.Fatal(err)
		}
		got, err := buildUserProfileLink(srv, *u, profile, userLinkOptions{})
		if err != nil {
			t.Fatalf("%s/%s: %v", profile, username, err)
		}
		if got != want {
			t.Errorf("%s/%s: link generated after upgrade differs from 1.11.2", profile, username)
		}
		checked++
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	if checked != 6 {
		t.Fatalf("checked %d links, want 6", checked)
	}
}

func TestDeployDiagnosticsOffDisablesOnlyAccessLog(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	basic := renderFixtureConfig(t, app, srv)
	t.Setenv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "off")
	off := renderFixtureConfig(t, app, srv)

	if _, ok := basic["log"].(map[string]any)["access"]; !ok {
		t.Fatal("default deploy config has no Xray access log")
	}
	diff := jsonDiffPaths("", basic, off)
	if len(diff) != 1 || diff[0] != ".log.access" {
		t.Fatalf("diagnostics=off changed %v, want only .log.access", diff)
	}
}

func TestDeployRevisionDescription(t *testing.T) {
	tests := []struct {
		name        string
		build       version.BuildInfo
		diagnostics string
		want        string
	}{
		{"release", version.BuildInfo{Revision: "5219bb7371aecd0b58c2857338b49ba09d3efaed"}, "", "core=1.13.4 commit=5219bb7371ae modified=false diagnostics=basic"},
		{"unreleased", version.BuildInfo{Revision: "52475493b776", Modified: true}, " OFF ", "core=1.13.4 commit=52475493b776 modified=true diagnostics=off"},
		{"no vcs", version.BuildInfo{}, "full", "core=1.13.4 commit=unknown modified=false diagnostics=full"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deployRevisionDescription("1.13.4", tt.build, tt.diagnostics); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// jsonDiffPaths lists JSON paths whose values differ, without printing the values.
func jsonDiffPaths(prefix string, a, b any) []string {
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		var out []string
		for k := range keys {
			out = append(out, jsonDiffPaths(prefix+"."+k, am[k], bm[k])...)
		}
		sort.Strings(out)
		return out
	}
	as, aok := a.([]any)
	bs, bok := b.([]any)
	if aok && bok && len(as) == len(bs) {
		var out []string
		for i := range as {
			out = append(out, jsonDiffPaths(fmt.Sprintf("%s[%d]", prefix, i), as[i], bs[i])...)
		}
		return out
	}
	if reflect.DeepEqual(a, b) {
		return nil
	}
	return []string{prefix}
}

// renderFixtureFile renders the deploy bundle and returns one of its files.
func renderFixtureFile(t *testing.T, app *App, srv model.Server, name string) string {
	t.Helper()
	bundle, _, err := app.renderDeployBundle(srv, "", "")
	if err != nil {
		t.Fatalf("render deploy bundle: %v", err)
	}
	defer deploy.CleanupBundle(bundle)
	raw, err := os.ReadFile(filepath.Join(bundle.Dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(upgradeFixtureDir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// cutLines removes the lines from the first line equal to from up to, but not including,
// the next line equal to to.
func cutLines(t *testing.T, text, from, to string) string {
	t.Helper()
	lines := strings.Split(text, "\n")
	start := -1
	for i, line := range lines {
		if start < 0 && line == from {
			start = i
			continue
		}
		if start >= 0 && line == to {
			return strings.Join(append(lines[:start:start], lines[i:]...), "\n")
		}
	}
	t.Fatalf("section %q..%q not found", from, to)
	return ""
}

// renderFixtureCompose returns docker-compose.yml without the intended changes since 1.11.2: the
// public port no longer listens with MPTCP (1.22.0), and the agent of a server with the TLS profile
// reads its certificate for the alerts (2.2.0).
func renderFixtureCompose(t *testing.T, app *App, srv model.Server) string {
	t.Helper()
	compose := cutLines(t, renderFixtureFile(t, app, srv, "docker-compose.yml"), "    environment:", "    ports:")
	for now, before := range map[string]string{
		`"--cert-file", "/etc/xraykeeper-certs/fullchain.pem"`:                                 `"--cert-file", "${XRAYKEEPER_AGENT_CERT_FILE:-}"`,
		"${XRAYKEEPER_TLS_SELFSNI_CERT_DIR:-/opt/xraykeeper/certs}:/etc/xraykeeper-certs:ro\n": "${XRAYKEEPER_CERT_FULLCHAIN_PATH:-/dev/null}:${XRAYKEEPER_AGENT_CERT_FILE:-/tmp/xraykeeper-agent-cert.pem}:ro\n",
	} {
		if strings.Count(compose, now) != 1 {
			t.Errorf("docker-compose.yml has %q %d times, want once", now, strings.Count(compose, now))
		}
		compose = strings.Replace(compose, now, before, 1)
	}
	return compose
}

func TestUpgradeKeepsRuntimeFilesWithoutDelivery(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	if got := renderFixtureCompose(t, app, srv); got != readFixture(t, "docker-compose.yml") {
		t.Error("docker-compose.yml changed for a server without subscription delivery")
	}
	if got := renderFixtureFile(t, app, srv, "web/nginx.conf"); got != readFixture(t, "nginx.conf") {
		t.Error("nginx.conf changed for a server without subscription delivery")
	}
}

func TestUpgradeWithDeliveryAddsOnlyDelivery(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	compose := renderFixtureCompose(t, app, srv)
	if got := cutLines(t, compose, "  xraykeeper-delivery:", "  # XRAYKEEPER_CAMOUFLAGE_WEB_SERVICE"); got != readFixture(t, "docker-compose.yml") {
		t.Error("enabling delivery changed docker-compose.yml outside the delivery service")
	}
	nginx := renderFixtureFile(t, app, srv, "web/nginx.conf")
	if got := cutLines(t, nginx, "  location = /health {", "  location / {"); got != readFixture(t, "nginx.conf") {
		t.Error("enabling delivery changed nginx.conf outside the delivery routes")
	}
	got := renderFixtureConfig(t, app, srv)
	dropStatsUserOnline(t, got)
	if want := golden1112Config(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("enabling delivery changed the Xray config:\n%s", strings.Join(jsonDiffPaths("", want, got), "\n"))
	}
}
