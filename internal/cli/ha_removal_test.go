package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/ha"
	"xraykeeper/internal/haproxy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/xraycfg"
)

const removalServiceUUID = "11111111-1111-1111-1111-111111111111"

type haRemovalFixture struct {
	app            *App
	entry          *model.Server
	first, second  *model.Server
	poolKey        string
	control        deskControl
	haApplyRequest operations.Request
}

// newHARemovalFixture builds an entry with two attached backends and records the
// entry as deployed with both of them.
func newHARemovalFixture(t *testing.T) haRemovalFixture {
	t.Helper()
	a := newTestAppWithLinkedUser(t)
	f := haRemovalFixture{app: a}
	f.entry = addServerBackendTestServer(t, a, "entry-fixture", model.ServerRoleProxy, "entry-public", "")
	// Global users need REALITY parity with the existing VPN server.
	main, err := a.store.GetServerByName(a.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	f.poolKey = main.RealityPublicKey
	f.first = addServerBackendTestServer(t, a, "relay-a", model.ServerRoleVPN, f.poolKey, removalServiceUUID)
	f.second = addServerBackendTestServer(t, a, "relay-b", model.ServerRoleVPN, f.poolKey, removalServiceUUID)
	for i, backend := range []*model.Server{f.first, f.second} {
		if err := a.store.AddProxyBackend(a.ctx, &model.ProxyBackend{ProxyServerID: f.entry.ID, BackendServerID: backend.ID, Enabled: true, Priority: 10 * (i + 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := a.store.RecordDeploy(a.ctx, f.entry.ID, ""); err != nil {
		t.Fatal(err)
	}
	if err := a.recordProxyRoutes(*f.entry, []model.Server{*f.first, *f.second}); err != nil {
		t.Fatal(err)
	}
	f.control = deskControl{dataDir: filepath.Join(a.dataDir, "data")}
	f.haApplyRequest = operations.Request{Action: "server.ha-apply", Arguments: []string{f.entry.Name}}
	return f
}

func (f haRemovalFixture) detach(t *testing.T, backend *model.Server) {
	t.Helper()
	cmd := f.app.serverCmd()
	cmd.SetArgs([]string{"backend", "detach", "--proxy", f.entry.Name, "--backend", backend.Name})
	if _, _, err := captureStdoutStderr(t, cmd.Execute); err != nil {
		t.Fatal(err)
	}
}

func (f haRemovalFixture) serviceUsers(t *testing.T, backend *model.Server) int {
	t.Helper()
	spec, err := f.app.buildXraySpec(*backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	return len(spec.ServiceUsers)
}

func targetNames(plan operations.Plan) []string {
	var names []string
	for _, target := range plan.Targets {
		names = append(names, target.Name)
	}
	return names
}

func TestDetachedBackendKeepsServiceUserUntilTheEntryStopsRouting(t *testing.T) {
	f := newHARemovalFixture(t)
	hash, err := f.app.store.DeploySettingsHash(f.app.ctx, *f.second)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.store.RecordDeploy(f.app.ctx, f.second.ID, hash); err != nil {
		t.Fatal(err)
	}
	f.detach(t, f.second)
	// Deploying the backend first must not break the entry, which still routes to it.
	if f.serviceUsers(t, f.second) != 1 {
		t.Fatal("a backend lost the pool service user while the entry routes to it")
	}
	deployState := func() string {
		t.Helper()
		state, err := f.app.store.ServerDeployState(f.app.ctx, f.second.ID)
		if err != nil {
			t.Fatal(err)
		}
		return state.Deploy
	}
	if got := deployState(); got != model.DeployCurrent {
		t.Fatal("the backend bundle has not changed yet, deploy state:", got)
	}
	// The entry is applied without it.
	if err := f.app.recordProxyRoutes(*f.entry, []model.Server{*f.first}); err != nil {
		t.Fatal(err)
	}
	if f.serviceUsers(t, f.second) != 0 {
		t.Fatal("a backend kept the pool service user after the entry stopped routing to it")
	}
	if got := deployState(); got != model.DeployPending {
		t.Fatal("the backend does not show that it should drop the service user:", got)
	}
	if f.serviceUsers(t, f.first) != 1 {
		t.Fatal("an attached backend lost the pool service user")
	}
}

func TestHAApplyAppliesTheEntryBeforeRemovedBackends(t *testing.T) {
	f := newHARemovalFixture(t)
	f.detach(t, f.second)
	plan, err := f.control.Prepare(f.app.ctx, f.haApplyRequest)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(targetNames(plan), ","), "relay-a,entry-fixture,relay-b"; got != want || !plan.StopOnFailure {
		t.Fatalf("removal order = %s, want %s", got, want)
	}
	// The last backend goes too: the entry is applied with no backends, then the backends.
	f.detach(t, f.first)
	plan, err = f.control.Prepare(f.app.ctx, f.haApplyRequest)
	if err != nil {
		t.Fatal("ha-apply refused an entry with no backends left", err)
	}
	if got, want := strings.Join(targetNames(plan), ","), "entry-fixture,relay-a,relay-b"; got != want || !plan.StopOnFailure {
		t.Fatalf("removal order = %s, want %s", got, want)
	}
	dry := f.app.serverCmd()
	f.app.dryRun = true
	dry.SetArgs([]string{"ha-apply", f.entry.Name})
	out, _, err := captureStdoutStderr(t, dry.Execute)
	f.app.dryRun = false
	if err != nil || !strings.Contains(out, "1. apply entry-fixture with no backends: it stops routing") || !strings.Contains(out, "3. apply relay-b: removes the pool service user") {
		t.Fatalf("dry run did not explain the removal order: %q %v", out, err)
	}
	// A disabled link is a removal as well.
	if err := f.app.store.UpsertProxyBackend(f.app.ctx, &model.ProxyBackend{ProxyServerID: f.entry.ID, BackendServerID: f.first.ID, Enabled: false, Priority: 10}); err != nil {
		t.Fatal(err)
	}
	if plan, err = f.control.Prepare(f.app.ctx, f.haApplyRequest); err != nil || strings.Join(targetNames(plan), ",") != "entry-fixture,relay-a,relay-b" {
		t.Fatal("disabled link is not drained after the entry", targetNames(plan), err)
	}
}

func TestHAApplyRefusesAnEntryThatNeverHadBackends(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	entry := addServerBackendTestServer(t, a, "entry-new", model.ServerRoleProxy, "entry-public", "")
	d := deskControl{dataDir: filepath.Join(a.dataDir, "data")}
	if _, err := d.Prepare(a.ctx, operations.Request{Action: "server.ha-apply", Arguments: []string{entry.Name}}); !errors.Is(err, ha.ErrRequired) {
		t.Fatal("an entry that was never deployed was applied without backends", err)
	}
}

func TestOnlyHAApplyRendersAnEntryWithoutBackends(t *testing.T) {
	f := newHARemovalFixture(t)
	f.detach(t, f.first)
	f.detach(t, f.second)
	if _, err := f.app.buildXraySpec(*f.entry, nil); err == nil || !strings.Contains(err.Error(), "xraykeeper server ha-apply entry-fixture") {
		t.Fatal("a plain deploy rendered an entry without backends", err)
	}
	f.app.haApply = true
	defer func() { f.app.haApply = false }()
	spec, err := f.app.buildXraySpec(*f.entry, nil)
	if err != nil || spec.ProxyRelay == nil || !spec.ProxyRelay.Closed {
		t.Fatal("ha-apply did not render a closed pool", err)
	}
	raw, err := xraycfg.RenderServerJSON(spec)
	if err != nil {
		t.Fatal(err)
	}
	var config struct {
		Outbounds []map[string]any `json:"outbounds"`
	}
	if err := json.Unmarshal(raw, &config); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, outbound := range config.Outbounds {
		if outbound["tag"] == "foreign-pool" {
			found = true
			if outbound["protocol"] != "blackhole" {
				t.Fatal("a closed pool sends foreign traffic out", outbound["protocol"])
			}
		}
	}
	if !found {
		t.Fatal("routing lost the foreign-pool outbound")
	}
}

func TestHAApplyVerifiesAnEntryWithoutBackends(t *testing.T) {
	for _, kind := range []string{"empty", "still-routing", "unreachable"} {
		t.Run(kind, func(t *testing.T) {
			f := newHARemovalFixture(t)
			f.detach(t, f.first)
			f.detach(t, f.second)
			a := f.app
			a.operationTarget = f.entry.ID
			ctx, cancel := context.WithTimeout(a.ctx, time.Second)
			defer cancel()
			a.ctx = ctx
			status := haproxy.Unknown("HA_CONFIG_UPDATE_REQUIRED")
			status.Supported = true
			switch kind {
			case "still-routing":
				up := true
				status.Code = ""
				status.Backends = []haproxy.Backend{{ServerID: fmt.Sprintf("node-%d", f.first.ID), Available: &up}}
			case "unreachable":
				status = haproxy.Unknown("HA_METRICS_UNAVAILABLE")
				status.Supported = true
			}
			a.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) { return json.Marshal(status) }
			if err := a.verifyHAOperation(); (err == nil) != (kind == "empty") {
				t.Fatal("empty pool verification", kind, err)
			}
		})
	}
}

func TestBackendAttachSavesNothingWhenThePoolIsIncompatible(t *testing.T) {
	a := newGlobalUsersTestApp(t)
	entry := addServerBackendTestServer(t, a, "entry-attach", model.ServerRoleProxy, "entry-public", "")
	first := addServerBackendTestServer(t, a, "relay-a", model.ServerRoleVPN, "pool-public", "")
	second := addServerBackendTestServer(t, a, "relay-b", model.ServerRoleVPN, "other-public", "")
	if err := a.store.AddProxyBackend(a.ctx, &model.ProxyBackend{ProxyServerID: entry.ID, BackendServerID: first.ID, Enabled: true, Priority: 10}); err != nil {
		t.Fatal(err)
	}
	cmd := a.serverCmd()
	cmd.SetArgs([]string{"backend", "attach", "--proxy", entry.Name, "--backend", second.Name})
	if _, _, err := captureStdoutStderr(t, cmd.Execute); err == nil || !strings.Contains(err.Error(), "reality_public_key") {
		t.Fatal("an incompatible backend was attached", err)
	}
	for _, server := range []*model.Server{first, second} {
		stored, err := a.store.GetServerByID(a.ctx, server.ID)
		if err != nil {
			t.Fatal(err)
		}
		if stored.ProxyServiceUUID != "" {
			t.Fatalf("a refused attach saved a service UUID on %s", server.Name)
		}
	}
	if links, err := a.store.ListProxyBackends(a.ctx, entry.ID); err != nil || len(links) != 1 {
		t.Fatal("a refused attach changed the links", err)
	}
}

func TestRepeatedBackendAttachKeepsThePriority(t *testing.T) {
	a := newGlobalUsersTestApp(t)
	entry := addServerBackendTestServer(t, a, "entry-attach", model.ServerRoleProxy, "entry-public", "")
	backend := addServerBackendTestServer(t, a, "relay-a", model.ServerRoleVPN, "pool-public", "")
	attach := func(args ...string) int {
		t.Helper()
		cmd := a.serverCmd()
		cmd.SetArgs(append([]string{"backend", "attach", "--proxy", entry.Name, "--backend", backend.Name}, args...))
		if _, _, err := captureStdoutStderr(t, cmd.Execute); err != nil {
			t.Fatal(err)
		}
		links, err := a.store.ListProxyBackends(a.ctx, entry.ID)
		if err != nil || len(links) != 1 {
			t.Fatal(links, err)
		}
		return links[0].Priority
	}
	if got := attach("--priority", "5"); got != 5 {
		t.Fatal("priority not saved", got)
	}
	if got := attach(); got != 5 {
		t.Fatal("a repeated attach reset the priority", got)
	}
	if got := attach("--priority", "7"); got != 7 {
		t.Fatal("an explicit priority was ignored", got)
	}
}

// fakeRemote puts ssh and scp stand-ins first in PATH and returns a switch: while
// it is on, the deploy step that starts the stack fails.
func fakeRemote(t *testing.T, a *App) func(bool) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "fail-deploy")
	script := "#!/bin/sh\ncase \"$*\" in *\"up -d --force-recreate\"*) [ -e '" + marker + "' ] && exit 1;; *privateKey*sha256sum*) echo none;; *" + serverSettingsEnd + "*) echo '" + strings.ReplaceAll(plainSettingsAnswer, "\n", "'; echo '") + "';; esac\nexit 0\n"
	for _, name := range []string{"ssh", "scp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	// Keep the operator's own bot settings out of rendered test bundles.
	for _, key := range []string{"XRAYKEEPER_TELEGRAM_BOT_TOKEN", "XRAYKEEPER_TELEGRAM_BOT_TOKEN_FILE", "XRAYKEEPER_TELEGRAM_NOTIFY_CHAT_IDS", "XRAYKEEPER_TELEGRAM_ALLOWED_CHAT_IDS", "XRAYKEEPER_TELEGRAM_ALLOWED_USER_IDS", "XRAYKEEPER_TELEGRAM_OWNER_USER_ID"} {
		t.Setenv(key, "")
	}
	geo := t.TempDir()
	for _, name := range []string{"geosite.dat", "geoip.dat"} {
		if err := os.WriteFile(filepath.Join(geo, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"xraykeeper-agent", "xraykeeper-telegram-bot"} {
		if err := os.WriteFile(filepath.Join(geo, name), []byte(name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("XRAYKEEPER_AGENT_BINARY", filepath.Join(geo, "xraykeeper-agent"))
	t.Setenv("XRAYKEEPER_TELEGRAM_BOT_BINARY", filepath.Join(geo, "xraykeeper-telegram-bot"))
	t.Setenv("XRAYKEEPER_PROXY_GEOSITE_PATH", filepath.Join(geo, "geosite.dat"))
	t.Setenv("XRAYKEEPER_PROXY_GEOIP_PATH", filepath.Join(geo, "geoip.dat"))
	a.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) { return []byte(`{}`), nil }
	return func(fail bool) {
		t.Helper()
		if !fail {
			_ = os.Remove(marker)
			return
		}
		if err := os.WriteFile(marker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func (f haRemovalFixture) routedBackends(t *testing.T, backends ...*model.Server) []string {
	t.Helper()
	var names []string
	for _, backend := range backends {
		entries, err := f.app.store.BackendEntryServers(f.app.ctx, backend.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range entries {
			if id == f.entry.ID {
				names = append(names, backend.Name)
			}
		}
	}
	return names
}

func TestEntryDeployRecordsRoutesAndKeepsThemWhenItFails(t *testing.T) {
	f := newHARemovalFixture(t)
	failDeploy := fakeRemote(t, f.app)
	third := addServerBackendTestServer(t, f.app, "relay-c", model.ServerRoleVPN, f.poolKey, removalServiceUUID)
	deployEntry := func() error {
		t.Helper()
		entry, err := f.app.store.GetServerByID(f.app.ctx, f.entry.ID)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = captureStdoutStderr(t, func() error { return f.app.initOrDeployServer(*entry, false) })
		return err
	}
	// Only relay-a stays attached; relay-c is added. The deploy fails after the
	// entry may already route to relay-c, so relay-c counts as routed.
	f.detach(t, f.second)
	if err := f.app.store.AddProxyBackend(f.app.ctx, &model.ProxyBackend{ProxyServerID: f.entry.ID, BackendServerID: third.ID, Enabled: false}); err != nil {
		t.Fatal(err)
	}
	if err := f.app.store.UpsertProxyBackend(f.app.ctx, &model.ProxyBackend{ProxyServerID: f.entry.ID, BackendServerID: third.ID, Enabled: true, Priority: 30}); err != nil {
		t.Fatal(err)
	}
	failDeploy(true)
	if err := deployEntry(); err == nil {
		t.Fatal("the failing deploy fixture succeeded")
	}
	// The operator rolls relay-c back; the entry may still route to it.
	f.detach(t, third)
	if got := strings.Join(f.routedBackends(t, f.first, f.second, third), ","); got != "relay-a,relay-b,relay-c" {
		t.Fatal("a failed entry deploy dropped or missed a route:", got)
	}
	if err := f.app.store.UpsertProxyBackend(f.app.ctx, &model.ProxyBackend{ProxyServerID: f.entry.ID, BackendServerID: third.ID, Enabled: true, Priority: 30}); err != nil {
		t.Fatal(err)
	}
	failDeploy(false)
	timeout := haVerifyTimeout
	haVerifyTimeout = 50 * time.Millisecond
	t.Cleanup(func() { haVerifyTimeout = timeout })
	if err := deployEntry(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.routedBackends(t, f.first, f.second, third), ","); got != "relay-a,relay-b,relay-c" {
		t.Fatal("a deploy dropped a route before the entry was verified:", got)
	}
	up := true
	status := haproxy.Status{Supported: true, State: "online", Backends: []haproxy.Backend{
		{ServerID: fmt.Sprintf("node-%d", f.first.ID), Available: &up}, {ServerID: fmt.Sprintf("node-%d", third.ID), Available: &up}}}
	f.app.remoteHTTPHook = func(_ model.Server, _, url string, _ any) ([]byte, error) {
		if strings.HasSuffix(url, "/ha/status") {
			status.CheckedAt = time.Now().UTC().Format(time.RFC3339)
			return json.Marshal(status)
		}
		return []byte(`{}`), nil
	}
	if err := deployEntry(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.routedBackends(t, f.first, f.second, third), ","); got != "relay-a,relay-c" {
		t.Fatal("a verified entry deploy did not record its routes:", got)
	}
	// Cleanup of the entry removes its runtime, so nothing is routed any more.
	f.detach(t, f.first)
	if got := f.routedBackends(t, f.first); len(got) != 1 {
		t.Fatal("a detached backend is no longer routed before the entry changed", got)
	}
	entry, err := f.app.store.GetServerByID(f.app.ctx, f.entry.ID)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app.finalizeCleanupLocalState(entry, false); err != nil {
		t.Fatal(err)
	}
	if got := f.routedBackends(t, f.first); len(got) != 0 {
		t.Fatal("entry cleanup kept its routes", got)
	}
}

func TestRoutedBackendKeepsTheRelayProfile(t *testing.T) {
	f := newHARemovalFixture(t)
	f.second.PrimaryProfile = model.TransportProfilePlainXHTTP
	f.second.EnabledProfiles = model.TransportProfilePlainXHTTP + "," + model.TransportProfileRealityTCPVision
	if err := f.app.store.UpdateServer(f.app.ctx, f.second); err != nil {
		t.Fatal(err)
	}
	f.detach(t, f.second)
	disable := func() error {
		cmd := f.app.serverCmd()
		cmd.SetArgs([]string{"profile", "disable", f.second.Name, model.TransportProfileRealityTCPVision})
		_, _, err := captureStdoutStderr(t, cmd.Execute)
		return err
	}
	if err := disable(); err == nil || !strings.Contains(err.Error(), "xraykeeper server ha-apply entry-fixture") {
		t.Fatal("a routed backend lost the relay profile", err)
	}
	if err := f.app.recordProxyRoutes(*f.entry, []model.Server{*f.first}); err != nil {
		t.Fatal(err)
	}
	if err := disable(); err != nil {
		t.Fatal("a backend the entry no longer routes to kept the guard", err)
	}
}

func TestHAApplyShrinksRoutesOnlyAfterTheEntryIsVerified(t *testing.T) {
	f := newHARemovalFixture(t)
	fakeRemote(t, f.app)
	f.detach(t, f.second)
	f.control.template = f.app
	plan, err := f.control.Prepare(f.app.ctx, f.haApplyRequest)
	if err != nil {
		t.Fatal(err)
	}
	var entry operations.Target
	for _, target := range plan.Targets {
		if target.Name == f.entry.Name {
			entry = target
		}
	}
	// The entry's HAProxy has not picked up the new config yet and still lists relay-b.
	stale := true
	up := true
	f.app.remoteHTTPHook = func(_ model.Server, _ string, url string, _ any) ([]byte, error) {
		switch {
		case strings.HasSuffix(url, "/health"):
			return json.Marshal(agentHealth{OK: true, XrayAPIReachable: &up})
		case strings.HasSuffix(url, "/ha/status"):
			status := haproxy.Status{Supported: true, CheckedAt: time.Now().UTC().Format(time.RFC3339)}
			status.Backends = []haproxy.Backend{{ServerID: fmt.Sprintf("node-%d", f.first.ID), Available: &up}}
			if stale {
				status.Backends = append(status.Backends, haproxy.Backend{ServerID: fmt.Sprintf("node-%d", f.second.ID), Available: &up})
			}
			return json.Marshal(status)
		}
		return []byte(`{}`), nil
	}
	apply := func() error {
		t.Helper()
		ctx, cancel := context.WithTimeout(f.app.ctx, 3*time.Second)
		defer cancel()
		_, err := f.control.Apply(ctx, plan, entry, false)
		return err
	}

	if err := apply(); err == nil || err.Error() != "APPLY_UNVERIFIED" {
		t.Fatal("the stale entry was verified:", err)
	}
	if got := strings.Join(f.routedBackends(t, f.first, f.second), ","); got != "relay-a,relay-b" {
		t.Fatal("routes shrank before the entry was verified:", got)
	}
	if f.serviceUsers(t, f.second) != 1 {
		t.Fatal("the detached backend lost the pool service user while the entry may still route to it")
	}
	if retry, err := f.control.Prepare(f.app.ctx, f.haApplyRequest); err != nil || strings.Join(targetNames(retry), ",") != "relay-a,entry-fixture,relay-b" {
		t.Fatal("a retried ha-apply no longer drains relay-b:", targetNames(retry), err)
	}

	stale = false
	if err := apply(); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(f.routedBackends(t, f.first, f.second), ","); got != "relay-a" {
		t.Fatal("a verified entry did not shrink its routes:", got)
	}
}
