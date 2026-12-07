package cli

import (
	"archive/tar"
	"compress/gzip"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"ovpn/internal/deploy"
	"ovpn/internal/model"
	"ovpn/internal/ssh"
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
	if !input.SubscriptionDelivery || !strings.Contains(string(compose), "ovpn-delivery:") {
		t.Fatal("deploy of a delivery server does not render the delivery service")
	}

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
	app.remoteCopyHook = func(cfg ssh.Config, local, _ string) error {
		if cfg.Host != host {
			t.Errorf("copy to %q, want %q", cfg.Host, host)
		}
		h.copies = append(h.copies, strings.Join(archiveNames(t, local), " "))
		return nil
	}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if h.fail != nil {
			return ssh.Result{}, h.fail
		}
		switch {
		case strings.Contains(cmd, "-name '*.claim'"):
			return ssh.Result{Stdout: h.claims}, nil
		case strings.Contains(cmd, "mktemp"):
			if !strings.Contains(cmd, deploy.RemoteDeliveryDir) {
				t.Errorf("apply script does not target %s", deploy.RemoteDeliveryDir)
			}
			h.applied++
		case strings.Contains(cmd, "-delete"):
			h.wiped++
		case strings.HasPrefix(cmd, "rm -f "):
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
	if err := app.refreshDelivery(false); err != nil {
		t.Fatal(err)
	}
	if host.applied != 2 || app.deliveryPending() {
		t.Fatalf("pending copy not retried: applied %d, pending %v", host.applied, app.deliveryPending())
	}
	// Without changes a refresh only reads activations.
	if err := app.refreshDelivery(false); err != nil || host.applied != 2 {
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

	runDeliveryScript(t, deliveryApplyScript(archive), remote)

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
	if _, err := os.Stat(archive); !errors.Is(err, os.ErrNotExist) {
		t.Error("uploaded archive was not removed")
	}

	// A second run with the same state changes nothing.
	if err := writeDeliveryArchive(archive, filepath.Join(local, "delivery", "bundles"), filepath.Join(local, "delivery", "invites")); err != nil {
		t.Fatal(err)
	}
	runDeliveryScript(t, deliveryApplyScript(archive), remote)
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
	if err := writeDeliveryArchive(archive, filepath.Join(empty, "bundles"), filepath.Join(empty, "invites")); err != nil {
		t.Fatal(err)
	}
	runDeliveryScript(t, deliveryApplyScript(archive), remote)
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
