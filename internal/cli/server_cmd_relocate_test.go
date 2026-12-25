package cli

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
)

const relocateFingerprint = "SHA256:synthetic-new-host"

type relocateEnv struct {
	app     *App
	out     *bytes.Buffer
	sshTo   []string
	scanned []string
	// installed is what the new address answers to the question whose installation it has.
	installed string
}

func newRelocateEnv(t *testing.T) *relocateEnv {
	t.Helper()
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "data")
	st, err := local.Open(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	env := &relocateEnv{out: &bytes.Buffer{}, installed: "none"}
	env.app = &App{ctx: ctx, store: st, dataDir: dir, writer: env.out}
	env.app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		return nil, errors.New("remote access is not allowed in this test")
	}
	env.app.remoteExecHook = func(cfg ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd == deploy.OwnerCommand() {
			return ssh.Result{Stdout: env.installed}, nil
		}
		env.sshTo = append(env.sshTo, cfg.Host)
		return ssh.Result{}, nil
	}
	previous := scanHostKeysFn
	scanHostKeysFn = func(_ *cobra.Command, host string, _ int) ([]hostKey, error) {
		env.scanned = append(env.scanned, host)
		return []hostKey{{Fingerprint: relocateFingerprint, Line: host + " ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAISyntheticKeyForTestsOnly"}}, nil
	}
	t.Cleanup(func() { scanHostKeysFn = previous })
	return env
}

func (e *relocateEnv) addServer(t *testing.T, name, host, domain string, users ...string) *model.Server {
	t.Helper()
	srv := &model.Server{
		Name: name, Host: host, Domain: domain, SSHUser: "operator", SSHPort: 22, SSHStrictHostKey: true,
		XrayVersion: "26.3.27", RealityPrivateKey: "synthetic-private", RealityPublicKey: "synthetic-public", RealityShortIDs: "abcd",
		RealityServerName: "www.example.test", RealityTarget: "www.example.test:443",
		VLESSClientEncryption: "synthetic-client", VLESSServerDecryption: "synthetic-server",
		PrimaryProfile: model.TransportProfileTLSSelfSNIWeb, EnabledProfiles: model.TransportProfileTLSSelfSNIWeb + "," + model.TransportProfilePlainXHTTP,
		Enabled: true,
	}
	if err := e.app.store.AddServer(e.app.ctx, srv); err != nil {
		t.Fatal(err)
	}
	for i, name := range users {
		u := &model.User{ServerID: srv.ID, Username: name, UUID: "1111111" + string(rune('0'+i)) + "-1111-4111-8111-111111111111", Email: name + "@example.test", Enabled: true}
		if err := e.app.store.AddUser(e.app.ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	return srv
}

func (e *relocateEnv) run(cmd *cobra.Command, args ...string) error {
	e.out.Reset()
	cmd.SetArgs(args)
	cmd.SetOut(e.out)
	cmd.SetErr(e.out)
	cmd.SetContext(e.app.ctx)
	cmd.SilenceUsage = true
	cmd.SilenceErrors = true
	return cmd.Execute()
}

func localBackups(t *testing.T, dataDir string) int {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dataDir, "backups", "xraykeeper-server-*.tgz"))
	if err != nil {
		t.Fatal(err)
	}
	return len(matches)
}

func TestServerSetHostKeepsIdentity(t *testing.T) {
	env := newRelocateEnv(t)
	before := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test", "alice", "bob")
	beforeUsers, err := env.app.store.ListUsers(env.app.ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}

	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", "SHA256:not-the-key"); err == nil {
		t.Fatal("an unreviewed host key was accepted")
	}
	if len(env.sshTo) != 0 {
		t.Fatal("SSH was used before the host key was trusted")
	}

	env.installed = "installed"
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint); errtext.Code(err) != "SERVER_IN_USE" {
		t.Fatalf("moved to the server of another workspace: %v", err)
	}
	if kept, err := env.app.store.GetServerByName(env.app.ctx, "edge"); err != nil || kept.Host != "192.0.2.10" {
		t.Fatalf("saved %+v, %v", kept, err)
	}
	env.installed, env.sshTo = "none", nil
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint); err != nil {
		t.Fatalf("set-host: %v\n%s", err, env.out)
	}
	if !strings.Contains(env.out.String(), "client links: unchanged") {
		t.Fatalf("preview does not say links are unchanged:\n%s", env.out)
	}
	if len(env.sshTo) != 1 || env.sshTo[0] != "198.51.100.20" {
		t.Fatalf("SSH verified against %v, want the new address", env.sshTo)
	}
	// The backup is taken before the host key is pinned, so the rejected attempts made one too.
	if localBackups(t, env.app.dataDir) != 3 {
		t.Fatal("no local backup before the address change")
	}

	after, err := env.app.store.GetServerByName(env.app.ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}
	if after.Host != "198.51.100.20" {
		t.Fatalf("host = %s", after.Host)
	}
	if after.SSHKnownHostsFile == "" || !after.SSHStrictHostKey {
		t.Fatal("new host key is not pinned")
	}
	known, err := os.ReadFile(after.SSHKnownHostsFile)
	if err != nil || !strings.Contains(string(known), "198.51.100.20 ") {
		t.Fatal("known_hosts has no entry for the new address")
	}
	// Everything a client link depends on must stay as it was.
	want := *before
	want.Host, want.SSHKnownHostsFile, want.UpdatedAt = after.Host, after.SSHKnownHostsFile, after.UpdatedAt
	if !serversEqual(want, *after) {
		t.Fatalf("server identity changed:\nbefore %+v\nafter  %+v", want, *after)
	}
	afterUsers, err := env.app.store.ListUsers(env.app.ctx, after.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterUsers) != len(beforeUsers) {
		t.Fatalf("users = %d, want %d", len(afterUsers), len(beforeUsers))
	}
	for i := range beforeUsers {
		for _, profile := range []string{model.TransportProfileTLSSelfSNIWeb, model.TransportProfilePlainXHTTP} {
			old, err := buildUserProfileLink(*before, beforeUsers[i], profile, userLinkOptions{})
			if err != nil {
				t.Fatal(err)
			}
			now, err := buildUserProfileLink(*after, afterUsers[i], profile, userLinkOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if old != now {
				t.Errorf("%s/%s: client link changed", profile, beforeUsers[i].Username)
			}
		}
	}
}

func serversEqual(a, b model.Server) bool {
	a.CreatedAt, b.CreatedAt = time.Time{}, time.Time{}
	a.LastDeployAt, b.LastDeployAt = nil, nil
	return a == b
}

func TestServerSetHostWhenDomainIsTheAddress(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "192.0.2.10", "alice")
	err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint)
	if err == nil || !strings.Contains(err.Error(), "--move-domain") {
		t.Fatalf("links would silently keep the old address: %v", err)
	}
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint, "--move-domain"); err != nil {
		t.Fatal(err)
	}
	srv, err := env.app.store.GetServerByName(env.app.ctx, "edge")
	if err != nil {
		t.Fatal(err)
	}
	if srv.Host != "198.51.100.20" || srv.Domain != "198.51.100.20" {
		t.Fatalf("host=%s domain=%s", srv.Host, srv.Domain)
	}
}

func TestServerSetHostRejectsAddressOfAnotherServer(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	env.addServer(t, "spare", "198.51.100.20", "spare.example.test")
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--trust-fingerprint", relocateFingerprint); err == nil {
		t.Fatal("two servers would share one address")
	}
}

func TestServerSetHostDryRunChangesNothing(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	env.app.dryRun = true
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20"); err != nil {
		t.Fatal(err)
	}
	srv, _ := env.app.store.GetServerByName(env.app.ctx, "edge")
	if srv.Host != "192.0.2.10" || len(env.scanned)+len(env.sshTo) != 0 {
		t.Fatal("dry run changed state or contacted the network")
	}
}

func TestServerRemoveWorksOffline(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "vpn.example.test", "alice", "carol")
	spare := env.addServer(t, "spare", "198.51.100.20", "spare.example.test", "alice")
	env.app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		t.Fatal("remove contacted the server")
		return ssh.Result{}, nil
	}

	env.app.dryRun = true
	if err := env.run(env.app.newServerRemoveCmd(), "edge"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.out.String(), "exist only here and will be deleted: carol") {
		t.Fatalf("preview does not name users that will be lost:\n%s", env.out)
	}
	env.app.dryRun = false
	if err := env.run(env.app.newServerRemoveCmd(), "edge"); err == nil {
		t.Fatal("removed without confirmation")
	}
	if err := env.run(env.app.newServerRemoveCmd(), "edge", "--confirm", "spare"); err == nil {
		t.Fatal("removed with the name of another server")
	}
	if _, err := env.app.store.GetServerByName(env.app.ctx, "edge"); err != nil {
		t.Fatal("server removed before confirmation")
	}
	if err := env.run(env.app.newServerRemoveCmd(), "edge", "--confirm", "edge"); err != nil {
		t.Fatalf("remove: %v\n%s", err, env.out)
	}
	if _, err := env.app.store.GetServerByName(env.app.ctx, "edge"); err == nil {
		t.Fatal("server still in local state")
	}
	if localBackups(t, env.app.dataDir) != 1 {
		t.Fatal("no local backup before removal")
	}
	users, err := env.app.store.ListUsers(env.app.ctx, spare.ID)
	if err != nil || len(users) != 1 || users[0].Username != "alice" {
		t.Fatalf("users on the remaining server changed: %v %v", users, err)
	}
}

func TestServerRemoveProtectsHABackend(t *testing.T) {
	env := newRelocateEnv(t)
	proxy := env.addServer(t, "proxy", "192.0.2.1", "proxy.example.test")
	edge := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	if err := env.app.store.AddProxyBackend(env.app.ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: edge.ID, Enabled: true, Priority: 100}); err != nil {
		t.Fatal(err)
	}
	err := env.run(env.app.newServerRemoveCmd(), "edge", "--confirm", "edge")
	if err == nil || !strings.Contains(err.Error(), "only backend of HA proxy proxy") {
		t.Fatalf("sole HA backend removed without --detach-ha: %v", err)
	}
	if err := env.run(env.app.newServerRemoveCmd(), "edge", "--confirm", "edge", "--detach-ha"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.out.String(), "xraykeeper server ha-apply proxy") {
		t.Fatalf("no HA follow-up printed:\n%s", env.out)
	}
	backends, err := env.app.store.ListProxyBackends(env.app.ctx, proxy.ID)
	if err != nil || len(backends) != 0 {
		t.Fatalf("HA attachment left behind: %v %v", backends, err)
	}
}

func TestServerRemoveCountsSameNameWithOtherUUIDAsLost(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "vpn.example.test", "alice")
	spare := env.addServer(t, "spare", "198.51.100.20", "spare.example.test")
	if err := env.app.store.AddUser(env.app.ctx, &model.User{ServerID: spare.ID, Username: "alice", UUID: "99999999-9999-4999-8999-999999999999", Email: "alice@example.test", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	env.app.dryRun = true
	if err := env.run(env.app.newServerRemoveCmd(), "edge"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(env.out.String(), "will be deleted: alice") {
		t.Fatalf("a user with another UUID elsewhere was reported as kept:\n%s", env.out)
	}
}

func TestServerRemoveProxyKeepsBackends(t *testing.T) {
	env := newRelocateEnv(t)
	proxy := env.addServer(t, "proxy", "192.0.2.1", "proxy.example.test")
	edge := env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	if err := env.app.store.AddProxyBackend(env.app.ctx, &model.ProxyBackend{ProxyServerID: proxy.ID, BackendServerID: edge.ID, Enabled: true, Priority: 100}); err != nil {
		t.Fatal(err)
	}
	if err := env.run(env.app.newServerRemoveCmd(), "proxy", "--confirm", "proxy"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.app.store.GetServerByName(env.app.ctx, "edge"); err != nil {
		t.Fatal("backend removed together with its proxy")
	}
	backends, err := env.app.store.ListProxyBackends(env.app.ctx, proxy.ID)
	if err != nil || len(backends) != 0 {
		t.Fatalf("HA attachment of the removed proxy left behind: %v %v", backends, err)
	}
}

func TestServerSetHostWithNewSSHPort(t *testing.T) {
	env := newRelocateEnv(t)
	env.addServer(t, "edge", "192.0.2.10", "vpn.example.test")
	if err := env.run(env.app.newServerSetHostCmd(), "edge", "--host", "198.51.100.20", "--ssh-port", "2222", "--trust-fingerprint", relocateFingerprint); err != nil {
		t.Fatal(err)
	}
	srv, err := env.app.store.GetServerByName(env.app.ctx, "edge")
	if err != nil || srv.SSHPort != 2222 {
		t.Fatalf("ssh port not moved: %v %v", srv, err)
	}
}
