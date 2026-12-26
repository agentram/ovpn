package cli

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/ssh/sshtest"
	"xraykeeper/internal/subscription"
)

const (
	testBundleName = "0123456789abcdef0123456789abcdef.json"
	testInviteHex  = "aa00000000000000000000000000000000000000000000000000000000000000"
)

func TestServerDeliveryCommand(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	app.remoteHTTPHook = quotaStatusHook()
	app.writer = io.Discard

	cmd := app.newServerDeliveryCmd()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{srv.Name})
	if err := cmd.Execute(); err == nil {
		t.Fatal("command without --enable or --disable succeeded")
	}
	cmd = app.newServerDeliveryCmd()
	cmd.SetArgs([]string{srv.Name, "--enable"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if on, err := app.store.SubscriptionDelivery(app.ctx, srv.ID); err != nil || !on {
		t.Fatalf("delivery = %v, %v; want enabled", on, err)
	}
	origin, err := app.deliveryOrigin("")
	if err != nil || origin != "https://"+srv.Domain {
		t.Fatalf("default origin = %q, %v", origin, err)
	}
	if origin, _ := app.deliveryOrigin("https://other.example.test"); origin != "https://other.example.test" {
		t.Fatalf("explicit origin replaced by %q", origin)
	}

	bundle, input, err := app.renderDeployBundle(srv, "", "")
	if err != nil {
		t.Fatal(err)
	}
	defer deploy.CleanupBundle(bundle)
	compose, err := os.ReadFile(filepath.Join(bundle.Dir, "docker-compose.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if !input.SubscriptionDelivery || !strings.Contains(string(compose), "xraykeeper-delivery:") {
		t.Fatal("deploy of a delivery server does not render the delivery service")
	}
	if !strings.Contains(string(compose), subscription.PublicOriginEnv+`: "https://`+srv.Domain+`"`) {
		t.Fatal("the delivery service does not learn its address")
	}
	// The operator's own proxy in front of the server.
	t.Setenv(subscription.PublicOriginEnv, "https://sub.example.test:8443")
	if _, input, err := app.renderDeployBundle(srv, "", ""); err != nil || input.DeliveryOrigin != "https://sub.example.test:8443" {
		t.Fatalf("address = %q, %v", input.DeliveryOrigin, err)
	}
	t.Setenv(subscription.PublicOriginEnv, "sub.example.test")
	if _, _, err := app.renderDeployBundle(srv, "", ""); err == nil {
		t.Fatal("a wrong address is deployed")
	}
	t.Setenv(subscription.PublicOriginEnv, "")

	cmd = app.newServerDeliveryCmd()
	cmd.SetArgs([]string{srv.Name, "--disable", "--offline"})
	if err := cmd.Execute(); err != nil {
		t.Fatal(err)
	}
	if _, err := app.deliveryOrigin(""); err == nil {
		t.Fatal("origin defaulted without a delivery server")
	}
}

func TestValidateDeliveryHost(t *testing.T) {
	ok := model.Server{Name: "a", Domain: "vpn.example.test", EnabledProfiles: model.TransportProfileTLSSelfSNIWeb}
	if err := validateDeliveryHost(ok); err != nil {
		t.Fatalf("valid host rejected: %v", err)
	}
	for name, srv := range map[string]model.Server{
		"no self-SNI": {Name: "b", Domain: "vpn.example.test", EnabledProfiles: model.TransportProfileRealityTCPVision},
		"IP domain":   {Name: "c", Domain: "192.0.2.10", EnabledProfiles: model.TransportProfileTLSSelfSNIWeb},
		"no domain":   {Name: "d", EnabledProfiles: model.TransportProfileTLSSelfSNIWeb},
	} {
		if validateDeliveryHost(srv) == nil {
			t.Errorf("%s: host accepted", name)
		}
	}
}

func writeDeliveryFixture(t *testing.T, dataDir string) {
	t.Helper()
	bundles := filepath.Join(dataDir, "delivery", "bundles")
	invites := filepath.Join(dataDir, "delivery", "invites")
	for _, dir := range []string{filepath.Join(bundles, "operations"), filepath.Join(bundles, "0123456789abcdef0123456789abcdef.lock"), invites} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(bundles, testBundleName):                "bundle",
		filepath.Join(bundles, ".publish-tmp"):                "partial",
		filepath.Join(bundles, "operations", "op.json"):       "operation",
		filepath.Join(invites, testInviteHex+".invite"):       "invite",
		filepath.Join(invites, testInviteHex+".claim"):        "local-claim",
		filepath.Join(invites, ".invite-0011"):                "partial",
		filepath.Join(invites, "bb"+testInviteHex[2:]+".tmp"): "other",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func archiveNames(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	tr := tar.NewReader(gz)
	var names []string
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, h.Name)
	}
	sort.Strings(names)
	return names
}

// fakeDeliveryHost answers the remote delivery scripts of one host.
type fakeDeliveryHost struct {
	claims  string
	copies  []string
	applied int
	wiped   int
	fail    error
}

func (h *fakeDeliveryHost) install(t *testing.T, app *App, host string) {
	app.lockHook = freeServers
	app.remoteFileHook = func(cfg ssh.Config, local, script string) error {
		if h.fail != nil {
			return h.fail
		}
		if cfg.Host != host {
			t.Errorf("copy to %q, want %q", cfg.Host, host)
		}
		h.copies = append(h.copies, strings.Join(archiveNames(t, local), " "))
		if !strings.Contains(script, deploy.RemoteDeliveryDir) {
			t.Errorf("apply script does not target %s", deploy.RemoteDeliveryDir)
		}
		h.applied++
		return nil
	}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if h.fail != nil {
			return ssh.Result{}, h.fail
		}
		switch {
		case cmd == deploy.OwnerCommand():
			return ssh.Result{Stdout: "none"}, nil
		case strings.Contains(cmd, "-name '*.claim'"):
			return ssh.Result{Stdout: h.claims}, nil
		case strings.Contains(cmd, "-delete"):
			h.wiped++
		case cmd == lastChangeCommand(), strings.Contains(cmd, deploy.RemoteChangeFile+".new"):
		default:
			t.Errorf("unexpected remote command %q", cmd)
		}
		return ssh.Result{}, nil
	}
}

func TestPushSubscriptionDelivery(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	writeDeliveryFixture(t, app.dataDir)
	host := &fakeDeliveryHost{}
	host.install(t, app, srv.Host)

	// Without a delivery server nothing leaves the workspace.
	if err := app.pushSubscriptionDelivery(); err != nil || len(host.copies) != 0 {
		t.Fatalf("push without delivery server: %v, %d copies", err, len(host.copies))
	}
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}

	// Activations recorded on the host are saved locally before the copy.
	nodeClaim := "dd" + testInviteHex[2:] + ".claim"
	receipt := strings.Repeat("e", 64)
	host.claims = nodeClaim + " " + receipt + "\n" + testInviteHex + ".claim " + strings.Repeat("f", 64) + "\n../x.claim " + receipt + "\n"
	if err := app.pushSubscriptionDelivery(); err != nil {
		t.Fatal(err)
	}
	invites := filepath.Join(app.dataDir, "delivery", "invites")
	if raw, err := os.ReadFile(filepath.Join(invites, nodeClaim)); err != nil || string(raw) != receipt {
		t.Fatalf("node claim not saved: %q, %v", raw, err)
	}
	if raw, _ := os.ReadFile(filepath.Join(invites, testInviteHex+".claim")); string(raw) != "local-claim" {
		t.Fatalf("existing local claim overwritten: %q", raw)
	}
	want := "bundles/ bundles/" + testBundleName + " invites/ invites/" + testInviteHex + ".claim invites/" + testInviteHex + ".invite invites/" + nodeClaim
	if len(host.copies) != 1 || host.copies[0] != want || host.applied != 1 {
		t.Fatalf("archive = %q (applied %d), want %q", host.copies, host.applied, want)
	}
	if app.deliveryPending() {
		t.Fatal("pending marker left after a successful copy")
	}

	// A failed copy is retried by the next sync even when nothing changed locally.
	host.fail = errors.New("connection refused")
	if err := app.pushSubscriptionDelivery(); err == nil {
		t.Fatal("failed push reported success")
	}
	if !app.deliveryPending() {
		t.Fatal("failed push did not leave a pending marker")
	}
	host.fail = nil
	if err := app.refreshDelivery(false, false); err != nil {
		t.Fatal(err)
	}
	if host.applied != 2 || app.deliveryPending() {
		t.Fatalf("pending copy not retried: applied %d, pending %v", host.applied, app.deliveryPending())
	}
	// Without changes a refresh only reads activations.
	if err := app.refreshDelivery(false, false); err != nil || host.applied != 2 {
		t.Fatalf("unchanged refresh copied state: %v, applied %d", err, host.applied)
	}

	// A workspace without bundles never replaces the host's copy.
	if err := os.RemoveAll(filepath.Join(app.dataDir, "delivery", "bundles")); err != nil {
		t.Fatal(err)
	}
	if err := app.pushSubscriptionDelivery(); err == nil || host.applied != 2 {
		t.Fatalf("push without local bundles: %v, applied %d", err, host.applied)
	}
}

// Two workspaces could both see an unchanged server and then replace each other's subscriptions.
func TestSubscriptionCopyHoldsTheLockOfTheServer(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	app.sleepHook = func(time.Duration) {}
	writeDeliveryFixture(t, app.dataDir)
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	host := &fakeDeliveryHost{}
	host.install(t, app, srv.Host)
	locked, tries := false, 0
	var busy error
	app.lockHook = func(cfg ssh.Config) (func(), error) {
		if tries++; busy != nil {
			return nil, busy
		}
		if cfg.Host != srv.Host || locked {
			t.Errorf("lock of %s, locked already: %t", cfg.Host, locked)
		}
		locked = true
		return func() { locked = false }, nil
	}
	exec, file := app.remoteExecHook, app.remoteFileHook
	var steps []string
	app.remoteExecHook = func(cfg ssh.Config, d time.Duration, cmd string) (ssh.Result, error) {
		for name, part := range map[string]string{"check": lastChangeCommand(), "activations": "-name '*.claim'", "mark": deploy.RemoteChangeFile + ".new", "wipe": "-delete"} {
			if strings.Contains(cmd, part) {
				steps = append(steps, fmt.Sprintf("%s %t", name, locked))
			}
		}
		return exec(cfg, d, cmd)
	}
	app.remoteFileHook = func(cfg ssh.Config, local, script string) error {
		steps = append(steps, fmt.Sprintf("copy %t", locked))
		return file(cfg, local, script)
	}
	if err := app.pushSubscriptionDelivery(); err != nil {
		t.Fatal(err)
	}
	wantNames(t, "steps under the lock", steps, "check true", "activations true", "mark true", "copy true")
	if locked {
		t.Fatal("the lock was not released")
	}

	// Another command works on the server: the copy waits a little, and then stays pending.
	busy, tries, steps = errors.New("another operation is running on the server"), 0, nil
	if err := app.pushSubscriptionDelivery(); err == nil || tries != deliveryLockTries || len(steps) != 0 || !app.deliveryPending() {
		t.Fatalf("err = %v after %d tries, steps %v", err, tries, steps)
	}
	if err := app.disableDelivery(srv, false); err == nil || len(steps) != 0 {
		t.Fatalf("err = %v, steps %v", err, steps)
	}

	// A deploy holds the lock already; a second one would wait for the first.
	sshtest.Install(t)
	lease, release, err := (&ssh.Runner{}).Lock(app.ctx, sshFromServer(srv))
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer app.useContext(context.WithoutCancel(lease))()
	if err := app.pushSubscriptionDelivery(); err != nil || app.deliveryPending() {
		t.Fatalf("copy during a deploy: %v", err)
	}
}

func TestServerDeliveryDisable(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	app.writer = io.Discard
	host := &fakeDeliveryHost{claims: "dd" + testInviteHex[2:] + ".claim " + strings.Repeat("e", 64) + "\n"}
	host.install(t, app, srv.Host)
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}

	host.fail = errors.New("no route to host")
	if err := app.disableDelivery(srv, false); err == nil {
		t.Fatal("disable succeeded without reaching the server")
	}
	if on, _ := app.store.SubscriptionDelivery(app.ctx, srv.ID); !on {
		t.Fatal("delivery disabled locally although the server still serves")
	}

	host.fail = nil
	if err := app.disableDelivery(srv, false); err != nil {
		t.Fatal(err)
	}
	if host.wiped != 1 {
		t.Fatalf("server data removed %d times, want 1", host.wiped)
	}
	if _, err := os.Stat(filepath.Join(app.dataDir, "delivery", "invites", "dd"+testInviteHex[2:]+".claim")); err != nil {
		t.Fatal("activation from the server was not saved before removal")
	}
	if on, _ := app.store.SubscriptionDelivery(app.ctx, srv.ID); on {
		t.Fatal("delivery still enabled")
	}

	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	host.fail = errors.New("no route to host")
	if err := app.disableDelivery(srv, true); err != nil {
		t.Fatalf("offline disable: %v", err)
	}
	if on, _ := app.store.SubscriptionDelivery(app.ctx, srv.ID); on {
		t.Fatal("offline disable kept delivery enabled")
	}
}

// TestDeliveryApplyScript runs the remote update script against local directories.
func TestDeliveryApplyScript(t *testing.T) {
	for _, tool := range []string{"sh", "tar", "install", "find", "ln", "mktemp"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s not available", tool)
		}
	}
	local := t.TempDir()
	writeDeliveryFixture(t, local)
	archive := filepath.Join(t.TempDir(), "delivery.tar.gz")
	if err := writeDeliveryArchive(archive, filepath.Join(local, "delivery", "bundles"), filepath.Join(local, "delivery", "invites")); err != nil {
		t.Fatal(err)
	}

	remote := filepath.Join(t.TempDir(), "delivery")
	stale := "ffffffffffffffffffffffffffffffff.json"
	for path, body := range map[string]string{
		filepath.Join(remote, "bundles", testBundleName):                  "old",
		filepath.Join(remote, "bundles", stale):                           "revoked",
		filepath.Join(remote, "invites", testInviteHex+".claim"):          "node-claim",
		filepath.Join(remote, "invites", "cc"+testInviteHex[2:]+".claim"): "other-device",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	before, err := os.Stat(filepath.Join(remote, "bundles"))
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv(ssh.UploadVar, archive)
	runDeliveryScript(t, deliveryApplyScript(), remote)

	read := func(path string) string {
		raw, err := os.ReadFile(filepath.Join(remote, path))
		if err != nil {
			return "<missing>"
		}
		return string(raw)
	}
	checks := map[string]string{
		"bundles/" + testBundleName:                 "bundle",
		"bundles/" + stale:                          "<missing>",
		"invites/" + testInviteHex + ".invite":      "invite",
		"invites/" + testInviteHex + ".claim":       "node-claim",
		"invites/cc" + testInviteHex[2:] + ".claim": "other-device",
	}
	for path, want := range checks {
		if got := read(path); got != want {
			t.Errorf("%s = %q, want %q", path, got, want)
		}
	}
	after, err := os.Stat(filepath.Join(remote, "bundles"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("bundle directory was replaced; the delivery service would keep serving the old one")
	}
	entries, _ := os.ReadDir(filepath.Join(remote, "bundles"))
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") || entry.IsDir() {
			t.Errorf("unexpected entry %s in remote bundles", entry.Name())
		}
	}

	// A second run with the same state changes nothing.
	runDeliveryScript(t, deliveryApplyScript(), remote)
	for path, want := range checks {
		if got := read(path); got != want {
			t.Errorf("second run: %s = %q, want %q", path, got, want)
		}
	}

	// Activations are read back with their receipts.
	claims := runDeliveryScript(t, deliveryClaimsScript(), remote)
	for _, line := range []string{testInviteHex + ".claim node-claim", "cc" + testInviteHex[2:] + ".claim other-device"} {
		if !strings.Contains(claims, line+"\n") {
			t.Errorf("claims output misses %q:\n%s", line, claims)
		}
	}

	// Revoking every subscription empties the bundles but keeps activation records.
	empty := t.TempDir()
	if err := os.Remove(archive); err != nil {
		t.Fatal(err)
	}
	if err := writeDeliveryArchive(archive, filepath.Join(empty, "bundles"), filepath.Join(empty, "invites")); err != nil {
		t.Fatal(err)
	}
	runDeliveryScript(t, deliveryApplyScript(), remote)
	if got := read("bundles/" + testBundleName); got != "<missing>" {
		t.Errorf("revoked bundle still served: %q", got)
	}
	if got := read("invites/" + testInviteHex + ".claim"); got != "node-claim" {
		t.Errorf("claim lost after an empty update: %q", got)
	}

	// Disabling delivery removes every served file but keeps the directories.
	runDeliveryScript(t, deliveryWipeScript(), remote)
	for _, dir := range []string{"bundles", "invites"} {
		entries, err := os.ReadDir(filepath.Join(remote, dir))
		if err != nil || len(entries) != 0 {
			t.Errorf("%s after wipe: %d entries, %v", dir, len(entries), err)
		}
	}
	after, err = os.Stat(filepath.Join(remote, "bundles"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("wipe replaced the bundle directory")
	}
}

// runDeliveryScript runs a remote delivery script against a local directory standing in for
// the server's delivery directory.
func runDeliveryScript(t *testing.T, script, remote string) string {
	t.Helper()
	script = strings.ReplaceAll(script, "sudo ", "")
	script = strings.ReplaceAll(script, deploy.RemoteDeliveryDir, shellQuote(remote))
	out, err := exec.Command("sh", "-c", script).CombinedOutput()
	if err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	return string(out)
}
