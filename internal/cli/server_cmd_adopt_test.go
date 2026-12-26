package cli

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/ssh/sshtest"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/store/remote"
	"xraykeeper/internal/util"

	"github.com/spf13/cobra"
	cryptossh "golang.org/x/crypto/ssh"
)

const (
	botTokenFile   = "monitoring/secrets/telegram_bot_token"
	adminTokenFile = "monitoring/secrets/telegram_admin_token"
)

// installed is a fake server with the real store and the real rules of xraykeeper-agent. Only Xray is
// fake: it is the list of users who can connect.
type installed struct {
	t    *testing.T
	host string
	// hostKey is the known_hosts line of the server.
	hostKey string
	upload  string // the bundle of the last deploy
	files   map[string]string
	agent   *remote.Store
	xray    map[string]string // inbound and email -> UUID
	silent  bool              // the agent does not answer
	// delivery is set on a server that delivers subscriptions, and origin is their line in compose.
	delivery bool
	origin   string
	// chain is the certificate, and renewal the settings that XrayKeeper keeps for its own one.
	chain, renewal []byte
	// answer replaces the answer to commands that are not from adopt.
	answer func(command string) (string, bool)
	// commands are the SSH commands that adopt sent.
	commands []string
}

func (s *installed) AddUser(_ context.Context, inbound, email, uuid string) error {
	s.xray[inbound+" "+email] = uuid
	return nil
}

func (s *installed) RemoveUser(_ context.Context, inbound, email string) error {
	delete(s.xray, inbound+" "+email)
	return nil
}

func (s *installed) enforce() {
	s.t.Helper()
	now := time.Now().UTC()
	if err := errors.Join(
		(&stats.ExpiryEnforcer{Store: s.agent, Runtime: s}).Enforce(s.t.Context(), now),
		(&stats.QuotaEnforcer{Store: s.agent, Runtime: s}).Enforce(s.t.Context(), now)); err != nil {
		s.t.Fatal(err)
	}
}

func newInstalled(t *testing.T, host string) *installed {
	t.Helper()
	agent, err := remote.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = agent.Close() })
	return &installed{t: t, host: host, hostKey: hostKeyFor(t, host), upload: filepath.Join(t.TempDir(), "bundle"), agent: agent, xray: map[string]string{}}
}

func hostKeyFor(t *testing.T, host string) string {
	t.Helper()
	public, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	key, err := cryptossh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return host + " " + strings.TrimSpace(string(cryptossh.MarshalAuthorizedKey(key)))
}

// certificateFacts answers the question who renews the certificate.
func (s *installed) certificateFacts(command string) (string, bool) {
	if !strings.Contains(command, "CERT_CHAIN") {
		return "", false
	}
	encode := base64.StdEncoding.EncodeToString
	return "CERT_CHAIN=" + encode(s.chain) + "\nCERT_SETTINGS=" + encode(s.renewal) + "\nCERT_RENEWER=running\nCERT_END=1\n", true
}

// restart starts Xray with the files of the last deploy, as the server does.
func (s *installed) restart() {
	s.t.Helper()
	raw, err := os.ReadFile(s.upload)
	if err != nil {
		s.t.Fatal(err)
	}
	unzipped, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		s.t.Fatal(err)
	}
	before := s.files
	s.files = map[string]string{}
	for reader := tar.NewReader(unzipped); ; {
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			s.t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			s.t.Fatal(err)
		}
		s.files[strings.TrimPrefix(header.Name, "./")] = string(content)
	}
	// An empty token file keeps the token of the server.
	for _, name := range []string{botTokenFile, adminTokenFile} {
		if s.files[name] == "" {
			s.files[name] = before[name]
		}
	}
	if err := os.Remove(s.upload); err != nil {
		s.t.Fatal(err)
	}
	s.load()
}

func (s *installed) load() {
	s.t.Helper()
	config, err := parseAdoptedConfig([]byte(s.files["xray/config.json"]))
	if err != nil {
		s.t.Fatal(err)
	}
	inbounds, err := config.clients()
	if err != nil {
		s.t.Fatal(err)
	}
	clear(s.xray)
	for tag, clients := range inbounds {
		for email, client := range clients {
			s.xray[tag+" "+email] = client.id
		}
	}
	s.enforce()
}

// edit changes the saved configuration of the server.
func (s *installed) edit(change func(config map[string]any)) {
	s.t.Helper()
	var config map[string]any
	if err := json.Unmarshal([]byte(s.files["xray/config.json"]), &config); err != nil {
		s.t.Fatal(err)
	}
	change(config)
	raw, err := json.Marshal(config)
	if err != nil {
		s.t.Fatal(err)
	}
	s.files["xray/config.json"] = string(raw)
}

// inboundOf returns the first connection method of a configuration.
func inboundOf(config map[string]any) map[string]any {
	for _, inbound := range config["inbounds"].([]any) {
		inbound := inbound.(map[string]any)
		if _, ok := model.TransportProfileByInboundTag(inbound["tag"].(string)); ok {
			return inbound
		}
	}
	return nil
}

func (s *installed) http(_ model.Server, method, url string, payload any) ([]byte, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	switch {
	case method == "POST" && strings.HasSuffix(url, "/users/sync"):
		if sent, err := os.ReadFile(s.upload); err == nil && bytes.HasPrefix(sent, []byte("{")) {
			s.files["xray/config.json"] = string(sent) // written without a restart
		} else if err == nil {
			s.restart()
		}
		var req struct{ Users []model.UserPolicy }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if err := s.agent.ReplaceUserPolicies(s.t.Context(), req.Users); err != nil {
			return nil, err
		}
		s.enforce()
	case method == "POST" && strings.HasSuffix(url, "/quota/sync"):
		var req struct{ Users []model.QuotaUserPolicy }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if err := s.agent.ReplaceQuotaPolicies(s.t.Context(), req.Users); err != nil {
			return nil, err
		}
		s.enforce()
	case strings.HasSuffix(url, "/users/status"):
		return json.Marshal(s.status())
	case strings.HasSuffix(url, "/runtime/user/remove"):
		var user struct {
			InboundTag string `json:"inbound_tag"`
			Email      string `json:"email"`
		}
		if err := json.Unmarshal(raw, &user); err != nil {
			return nil, err
		}
		return []byte(`{"ok":true}`), s.RemoveUser(s.t.Context(), user.InboundTag, user.Email)
	case strings.HasSuffix(url, "/quota/status"):
		status, err := s.agent.QuotaStatus(s.t.Context(), time.Now().UTC(), stats.DefaultQuotaWindow, stats.DefaultWindow30DQuotaBytes, "")
		if err != nil {
			return nil, err
		}
		return json.Marshal(status)
	}
	return []byte(`{"ok":true}`), nil
}

func (s *installed) status() model.UserStatusResponse {
	s.t.Helper()
	status, err := s.agent.UserStatus(s.t.Context(), time.Now().UTC(), stats.DefaultQuotaWindow, stats.DefaultWindow30DQuotaBytes, "")
	if err != nil {
		s.t.Fatal(err)
	}
	return status
}

// ssh answers the commands of adopt.
func (s *installed) ssh(cfg ssh.Config, _ time.Duration, command string) (ssh.Result, error) {
	if cfg.Host != s.host {
		return ssh.Result{}, fmt.Errorf("asked %s", cfg.Host)
	}
	known, err := os.ReadFile(cfg.KnownHostsFile)
	if err != nil || !cfg.StrictHostKey || !slices.Contains(strings.Split(string(known), "\n"), s.hostKey) {
		s.t.Errorf("connected without the confirmed host key: %q, %v", known, err)
	}
	s.commands = append(s.commands, command)
	if s.answer != nil {
		if out, ok := s.answer(command); ok {
			return ssh.Result{Stdout: out}, nil
		}
	}
	switch command {
	case deploy.ReadInstallationCommand():
	case lastChangeCommand():
		return ssh.Result{Stdout: s.files["last-change"]}, nil
	case serverConfigCommand():
		return ssh.Result{Stdout: s.files["xray/config.json"] + "\n" + serverConfigEnd + "\n"}, nil
	default:
		return ssh.Result{Stdout: "x86_64"}, nil
	}
	var out strings.Builder
	put := func(name, value string) {
		fmt.Fprintln(&out, name, base64.StdEncoding.EncodeToString([]byte(value)))
	}
	if s.files == nil {
		return ssh.Result{Stdout: "none\n"}, nil
	}
	for name, file := range map[string]string{"change": "last-change", "bot": botTokenFile, "admin": adminTokenFile} {
		if s.files[file] != "" {
			put(name, s.files[file])
		}
	}
	put("config", s.files["xray/config.json"])
	put("env", s.files[".env"])
	put("link", s.files["monitoring/telegram-bot/link-config.json"])
	if s.files["haproxy/haproxy.cfg"] != "" {
		out.WriteString("haproxy\n")
	}
	if s.delivery {
		out.WriteString("delivery\n")
		put("origin", s.origin)
	}
	if !s.silent {
		status, err := json.Marshal(s.status())
		if err != nil {
			return ssh.Result{}, err
		}
		put("users", string(status))
	}
	out.WriteString("end\n")
	return ssh.Result{Stdout: out.String()}, nil
}

// adoptUsers have one user for every way to have or not to have access.
func adoptUsers() []*model.User {
	past, future := time.Now().UTC().AddDate(0, -1, 0).Truncate(24*time.Hour), time.Now().UTC().AddDate(0, 1, 0).Truncate(24*time.Hour)
	own := int64(5 << 30)
	users := []*model.User{
		{Username: "active", Notes: "a private note"},
		{Username: "disabled"},
		{Username: "ending", ExpiryDate: &future},
		{Username: "expired", ExpiryDate: &past},
		{Username: "lapsed", ExpiryDate: &future},
		{Username: "limited", TrafficLimitByte: &own},
		{Username: "over", TrafficLimitByte: &own},
		{Username: "over-later", TrafficLimitByte: &own},
		{Username: "unlimited"},
	}
	for i, u := range users {
		u.UUID = fmt.Sprintf("00000000-0000-4000-8000-%012d", i+1)
		u.Email = u.Username + "@global"
		u.Enabled, u.QuotaEnabled = u.Username != "disabled", u.Username != "unlimited"
	}
	return users
}

// adoptFixture is an old workspace with one deployed server, and an empty new one.
type adoptFixture struct {
	t        *testing.T
	server   *installed
	old, dir string
}

func newAdoptFixture(t *testing.T) *adoptFixture {
	t.Helper()
	clearTelegramSetupEnv(t)
	setRuntimeBinaryOverrides(t)
	sshtest.Install(t)
	t.Setenv("XRAYKEEPER_AGENT_TOKEN", "")
	if os.Getenv(testEncrypted) != "" {
		t.Setenv("XRAYKEEPER_SECRET_KEY", strings.Repeat("k", 32))
	}
	newSetupTest(t, "")
	if _, err := ssh.EnsureKey(filepath.Join(os.Getenv("HOME"), ".ssh", "id_ed25519")); err != nil {
		t.Fatal(err)
	}
	f := &adoptFixture{t: t, server: newInstalled(t, "203.0.113.10"), old: t.TempDir(), dir: filepath.Join(t.TempDir(), "workspace")}
	scanHostKeysFn = func(*cobra.Command, string, int) ([]hostKey, error) {
		return []hostKey{{Fingerprint: "SHA256:shown", Line: f.server.hostKey}}, nil
	}
	private, public, err := generateX25519Pair()
	if err != nil {
		t.Fatal(err)
	}
	st := f.open(f.old)
	defer st.Close()
	srv := &model.Server{Name: "old-name", Host: f.server.host, Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22, XrayVersion: "26.12.22", Role: model.ServerRoleVPN,
		RealityPrivateKey: private, RealityPublicKey: public, RealityShortIDs: "abcd1234", RealityServerName: "www.example.test", RealityTarget: "www.example.test:443", Enabled: true}
	if err := st.AddServer(t.Context(), srv); err != nil {
		t.Fatal(err)
	}
	for _, u := range adoptUsers() {
		u.ServerID = srv.ID
		limited := u.QuotaEnabled
		if err := st.AddUser(t.Context(), u); err != nil {
			t.Fatal(err)
		}
		if u.QuotaEnabled = limited; !limited {
			if err := st.UpdateUser(t.Context(), u); err != nil {
				t.Fatal(err)
			}
		}
	}
	return f
}

func (f *adoptFixture) open(dir string) *local.Store {
	f.t.Helper()
	st, err := local.Open(context.Background(), dir)
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

// deploy runs the real deploy of the only server of a workspace.
func (f *adoptFixture) deploy(dir string) error {
	f.t.Helper()
	st := f.open(dir)
	defer st.Close()
	servers, err := st.ListServers(f.t.Context())
	if err != nil || len(servers) != 1 {
		f.t.Fatalf("servers: %v, %v", servers, err)
	}
	f.t.Setenv("FAKE_SSH_STDIN", f.server.upload)
	app := &App{ctx: f.t.Context(), dataDir: dir, store: st, writer: io.Discard, remoteHTTPHook: f.server.http, sleepHook: func(time.Duration) {},
		remoteExecHook: func(cfg ssh.Config, _ time.Duration, command string) (ssh.Result, error) {
			if answer, ok := f.server.certificateFacts(command); ok {
				return ssh.Result{Stdout: answer}, nil
			}
			return (&ssh.Runner{}).Exec(f.t.Context(), cfg, command)
		}}
	return app.deployServer(servers[0], false)
}

// install deploys from the old workspace, and lets time pass: one user goes over the limit before the
// last deploy, one after it, and one comes to the end date after it.
func (f *adoptFixture) install() {
	f.t.Helper()
	traffic := func(user string, bytes int64) {
		if err := f.server.agent.AddDelta(f.t.Context(), user+"@global", bytes, 0, time.Now().UTC()); err != nil {
			f.t.Fatal(err)
		}
	}
	if err := f.deploy(f.old); err != nil {
		f.t.Fatal(err)
	}
	traffic("over", 6<<30)
	traffic("unlimited", 6<<40)
	f.server.enforce()
	if err := f.deploy(f.old); err != nil {
		f.t.Fatal(err)
	}
	traffic("over-later", 6<<30)
	policies, err := f.server.agent.ListUserPolicies(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	past := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	for i := range policies {
		if policies[i].Username == "lapsed" {
			policies[i].ExpiryAt = &past
		}
	}
	if err := f.server.agent.ReplaceUserPolicies(f.t.Context(), policies); err != nil {
		f.t.Fatal(err)
	}
	f.server.enforce()
}

// adopt runs the command in the new workspace. With answers it runs as in a terminal.
func (f *adoptFixture) adopt(answers string, args ...string) (string, error) {
	f.t.Helper()
	if answers != "" {
		return f.adoptWithAnswers(strings.NewReader(answers))
	}
	out := &bytes.Buffer{}
	app := &App{ctx: f.t.Context(), dataDir: f.dir, writer: out, remoteExecHook: f.server.ssh}
	root := newRootCmd(app)
	root.SetArgs(append([]string{"--data-dir", f.dir, "server", "adopt"}, args...))
	root.SilenceUsage, root.SilenceErrors = true, true
	root.SetOut(out)
	err := root.Execute()
	return out.String(), err
}

func (f *adoptFixture) adoptWithAnswers(answers io.Reader) (string, error) {
	f.t.Helper()
	out := &bytes.Buffer{}
	app := &App{ctx: f.t.Context(), dataDir: f.dir, writer: out, remoteExecHook: f.server.ssh}
	d := &adoption{setup: &setup{App: app, setupOptions: setupOptions{host: f.server.host, sshUser: "root", sshPort: 22}, program: "xraykeeper server adopt", answers: bufio.NewReader(answers)}}
	d.readPassword = func() (string, error) { f.t.Error("asked for a password"); return "", errors.New("no") }
	err := d.run(false)
	return out.String(), err
}

var adoptArgs = []string{"--host", "203.0.113.10", "--trust-fingerprint", "SHA256:shown", "--yes"}

func (f *adoptFixture) noSecrets(out string) {
	f.t.Helper()
	st := f.open(f.old)
	defer st.Close()
	servers, err := st.ListServers(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	secrets := []string{servers[0].RealityPrivateKey, servers[0].RealityPublicKey, servers[0].RealityShortIDs, servers[0].VLESSServerDecryption, servers[0].VLESSClientEncryption, parseServerEnv([]byte(f.server.files[".env"]))["XRAYKEEPER_AGENT_TOKEN"]}
	for _, u := range adoptUsers() {
		secrets = append(secrets, u.UUID)
	}
	for _, secret := range secrets {
		if secret != "" && strings.Contains(out, secret) {
			f.t.Errorf("the output shows a secret:\n%s", out)
		}
	}
}

// access is what must not change: who can connect with which key, and the state of each user.
func (f *adoptFixture) access() (map[string]string, map[string]model.UserAccessStatus) {
	users := map[string]model.UserAccessStatus{}
	for _, u := range f.server.status().Users {
		state := model.UserAccessStatus{Username: u.Username, UUID: u.UUID, Enabled: u.Enabled, EffectiveEnabled: u.EffectiveEnabled}
		if u.ExpiryAt != nil {
			state.ExpiryDate = u.ExpiryAt.UTC().String()
		}
		if u.EffectiveEnabled {
			state.QuotaEnabled, state.Window30DQuotaByte, state.BlockedByQuota = u.QuotaEnabled, u.Window30DQuotaByte, u.BlockedByQuota
		}
		users[u.Email] = state
	}
	return maps.Clone(f.server.xray), users
}

func TestAdoptThenDeployKeepsAccessOfEveryUser(t *testing.T) {
	for _, profiles := range []string{
		"",
		strings.Join([]string{model.TransportProfileRealityTCPVision, model.TransportProfileVLESSEncXHTTP}, ","),
		strings.Join([]string{model.TransportProfileRealityTCPVision, model.TransportProfileXHTTPReality, model.TransportProfileHysteria2}, ","),
	} {
		t.Run(profiles, func(t *testing.T) {
			f := newAdoptFixture(t)
			if profiles != "" {
				st := f.open(f.old)
				srv, err := st.GetServerByName(t.Context(), "old-name")
				if err != nil {
					t.Fatal(err)
				}
				srv.EnabledProfiles = profiles
				if srv.IsTransportProfileEnabled(model.TransportProfileVLESSEncXHTTP) {
					seed := make([]byte, 64)
					if _, err := rand.Read(seed); err != nil {
						t.Fatal(err)
					}
					srv.VLESSServerDecryption = model.VLESSEncryptionServerPrefix + base64.RawURLEncoding.EncodeToString(seed)
					if srv.VLESSClientEncryption, err = vlessClientEncryption(srv.VLESSServerDecryption); err != nil {
						t.Fatal(err)
					}
				}
				if err := st.UpdateServer(t.Context(), srv); err != nil {
					t.Fatal(err)
				}
				st.Close()
			}
			f.install()
			xray, users := f.access()
			var names []string
			for key := range xray {
				if name, ok := strings.CutPrefix(key, "vless-reality "); ok {
					names = append(names, strings.TrimSuffix(name, "@global"))
				}
			}
			slices.Sort(names)
			if want := []string{"active", "ending", "limited", "unlimited"}; !slices.Equal(names, want) {
				t.Fatalf("the fake server lets in %v", names)
			}

			out, err := f.adopt("", adoptArgs...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			f.noSecrets(out)
			for _, want := range []string{"Saved as main", "so the server is in use", "over the limit", "notes and tags", "Issue them again", "server subscription <server>", "traffic limits of users without access: disabled, expired"} {
				if !strings.Contains(out, want) {
					t.Errorf("the output misses %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, "a private note") {
				t.Error("the note was on the server")
			}
			if !slices.Equal(f.server.commands, []string{f.server.commands[0], deploy.ReadInstallationCommand()}) || !strings.Contains(f.server.commands[0], "uname") {
				t.Errorf("adopt sent %q", f.server.commands)
			}
			f.sameKeys()

			if err := f.deploy(f.dir); err != nil {
				t.Fatal(err)
			}
			afterXray, afterUsers := f.access()
			if !maps.Equal(xray, afterXray) {
				t.Errorf("who can connect changed:\n%v\n%v", xray, afterXray)
			}
			if !reflect.DeepEqual(users, afterUsers) {
				t.Errorf("the state of users changed:\n%+v\n%+v", users, afterUsers)
			}
		})
	}
}

// sameKeys compares the new record of the server with the old one.
func (f *adoptFixture) sameKeys() {
	f.t.Helper()
	oldStore, newStore := f.open(f.old), f.open(f.dir)
	defer oldStore.Close()
	defer newStore.Close()
	was, err := oldStore.GetServerByName(f.t.Context(), "old-name")
	if err != nil {
		f.t.Fatal(err)
	}
	is, err := newStore.GetServerByName(f.t.Context(), "main")
	if err != nil {
		f.t.Fatal(err)
	}
	if is.RealityPrivateKey != was.RealityPrivateKey || is.RealityPublicKey != was.RealityPublicKey || is.RealityShortIDs != was.RealityShortIDs || is.VLESSServerDecryption != was.VLESSServerDecryption || is.VLESSClientEncryption != was.VLESSClientEncryption {
		f.t.Error("the keys of the server changed")
	}
	if raw, err := os.ReadFile(filepath.Join(f.dir, "xraykeeper.db")); err != nil || bytes.Contains(raw, []byte(was.RealityPrivateKey)) != (os.Getenv(testEncrypted) == "") {
		f.t.Errorf("the key is not saved as the secret key asks: %v", err)
	}
	if !slices.Equal(is.NormalizedEnabledProfiles(), was.NormalizedEnabledProfiles()) {
		f.t.Errorf("profiles %q, want %q", is.EnabledProfiles, was.EnabledProfiles)
	}
	if is.Domain != was.Domain || is.XrayVersion != was.XrayVersion || is.LastDeployAt == nil || !is.Enabled || !is.SSHStrictHostKey {
		f.t.Errorf("saved %+v", is)
	}
	one, err := os.ReadFile(filepath.Join(f.old, "secrets", agentTokenFileName))
	if err != nil {
		f.t.Fatal(err)
	}
	two, err := os.ReadFile(filepath.Join(f.dir, "secrets", agentTokenFileName))
	if err != nil || strings.TrimSpace(string(one)) != strings.TrimSpace(string(two)) {
		f.t.Errorf("the agent token was not kept: %v", err)
	}
	if known, err := os.ReadFile(is.SSHKnownHostsFile); err != nil || strings.TrimSpace(string(known)) != f.server.hostKey {
		f.t.Errorf("the host key was not kept: %q, %v", known, err)
	}
}

func TestAdoptSavesNothingWithoutAYes(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	for name, test := range map[string]struct {
		answers string
		args    []string
		want    string
	}{
		"a dry run":                {"", append([]string{"--dry-run"}, adoptArgs...), ""},
		"an answer of no":          {"yes\nno\n", nil, "nothing was saved"},
		"a host key not confirmed": {"no\n", nil, "not confirmed"},
		"another host key":         {"", []string{"--host", f.server.host, "--trust-fingerprint", "SHA256:other", "--yes"}, "SSH_HOST_KEY_CHANGED"},
		"no terminal":              {"", []string{"--host", f.server.host, "--yes"}, "--trust-fingerprint"},
	} {
		f.server.commands = nil
		out, err := f.adopt(test.answers, test.args...)
		if got := fmt.Sprint(err, errtext.Code(err)); test.want == "" && err != nil || !strings.Contains(got, test.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		if strings.Contains(name, "host key") && len(f.server.commands) > 0 {
			t.Errorf("%s: reached the server", name)
		}
		if _, err := os.Stat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a workspace was created", name)
		}
	}
}

func TestAdoptRefusesWhatItCannotRead(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	good := maps.Clone(f.server.files)
	config := good["xray/config.json"]
	for name, test := range map[string]struct {
		change func()
		want   string
	}{
		"nothing installed": {func() { f.server.files = nil }, "XrayKeeper is not installed"},
		"a silent agent":    {func() { f.server.silent = true }, "xraykeeper-agent does not answer"},
		"an entry server":   {func() { f.server.files["haproxy/haproxy.cfg"] = "x" }, "entry server of an HA pool"},
		"a server of a pool": {func() {
			f.server.files["xray/config.json"] = strings.Replace(config, "active@global", proxyServiceEmail(), 1)
		}, "belongs to an HA pool"},
	} {
		f.server.files, f.server.silent = maps.Clone(good), false
		test.change()
		out, err := f.adopt("", adoptArgs...)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		if _, err := os.Stat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a workspace was created", name)
		}
	}
}

func TestAdoptRefusesControlCharactersFromTheServer(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	policies[0].Username = "a\x1b[2Kb"
	if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
		t.Fatal(err)
	}
	out, err := f.adopt("", adoptArgs...)
	if err == nil || strings.Contains(out+err.Error(), "\x1b") {
		t.Errorf("%v\n%q", err, out)
	}
}

func TestAgentTokenFileCanBeUndone(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secrets", agentTokenFileName)
	undo, err := agentTokenFile(dir, "first")()
	if err != nil {
		t.Fatal(err)
	}
	undo()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a new file stays: %v", err)
	}
	if _, err := agentTokenFile(dir, "first")(); err != nil {
		t.Fatal(err)
	}
	if undo, err = agentTokenFile(dir, "second")(); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(path); strings.TrimSpace(string(raw)) != "second" {
		t.Errorf("saved %q", raw)
	}
	undo()
	if raw, _ := os.ReadFile(path); strings.TrimSpace(string(raw)) != "first" {
		t.Errorf("restored %q", raw)
	}
}

func TestAdoptWithDifferencesRefusesADeployUntilTheyAreAccepted(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.server.files["xray/config.json"] = strings.Replace(f.server.files["xray/config.json"], `"domainStrategy": "`, `"domainStrategy": "secret-value`, 1)
	f.server.files[".env"] = strings.Replace(f.server.files[".env"], "XRAYKEEPER_CONNECTION_DIAGNOSTICS=", "XRAYKEEPER_CONNECTION_DIAGNOSTICS=secret-value", 1)
	xray, users := f.access()

	out, err := f.adopt("", adoptArgs...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f.noSecrets(out)
	for _, want := range []string{"setting routing.domainStrategy (XRAYKEEPER_SECURITY_PROFILE)", "variable XRAYKEEPER_CONNECTION_DIAGNOSTICS", "out of use", "server adopt --accept main"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output misses %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "secret-value") {
		t.Errorf("the output shows a value:\n%s", out)
	}
	refused := func(what string, err error) {
		t.Helper()
		if errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
			t.Errorf("%s: %v", what, err)
		}
	}
	refused("deploy", f.deploy(f.dir))
	st := f.open(f.dir)
	srv, err := st.GetServerByName(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	app := &App{ctx: t.Context(), dataDir: f.dir, store: st, writer: io.Discard}
	refused("init", app.deployServer(*srv, true))
	_, err = app.takeServerIntoUse(*srv)
	refused("enable", err)
	st.Close()
	if _, err := os.Stat(f.server.upload); !errors.Is(err, os.ErrNotExist) {
		t.Error("something was sent to the server")
	}

	if out, err := f.adopt("", adoptArgs...); errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
		t.Errorf("adopted again: %v\n%s", err, out)
	}
	if out, err := f.adopt("", "--accept", "main", "--dry-run"); err != nil || !strings.Contains(out, "domainStrategy") {
		t.Errorf("%v\n%s", err, out)
	}
	refused("deploy after a dry run", f.deploy(f.dir))
	if out, err := f.adopt("", "--accept", "main", "--yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := f.deploy(f.dir); err != nil {
		t.Fatal(err)
	}
	afterXray, afterUsers := f.access()
	if !maps.Equal(xray, afterXray) || !reflect.DeepEqual(users, afterUsers) {
		t.Errorf("access changed:\n%v\n%v\n%+v\n%+v", xray, afterXray, users, afterUsers)
	}
	if out, err := f.adopt("", "--accept", "main", "--yes"); err == nil {
		t.Errorf("accepted twice:\n%s", out)
	}
}

func TestAdoptListsAUserThatTheAgentDoesNotKnow(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	policies = slices.DeleteFunc(policies, func(p model.UserPolicy) bool { return p.Username == "active" })
	if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
		t.Fatal(err)
	}
	out, err := f.adopt("", adoptArgs...)
	if err != nil || !strings.Contains(out, "user active: has access, but the agent does not know this user") {
		t.Fatalf("%v\n%s", err, out)
	}
	if err := f.deploy(f.dir); errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
		t.Errorf("deploy: %v", err)
	}
}

// TestAdoptNamesEveryDifference changes one thing at a time on the server.
func TestAdoptNamesEveryDifference(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	files := maps.Clone(f.server.files)
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	quotas, err := f.server.agent.ListQuotaPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	without := func(list []model.QuotaUserPolicy, email string) []model.QuotaUserPolicy {
		return slices.DeleteFunc(slices.Clone(list), func(p model.QuotaUserPolicy) bool { return p.Email == email })
	}
	for _, test := range []struct {
		want   string
		change func() error
		args   []string
	}{
		{want: "user active: the configuration and the agent have different keys", change: func() error {
			changed := slices.Clone(policies)
			for i := range changed {
				if changed[i].Username == "active" {
					changed[i].UUID = bobUUID
				}
			}
			return f.server.agent.ReplaceUserPolicies(t.Context(), changed)
		}},
		{want: "user active: the server applies no traffic limit", change: func() error {
			return f.server.agent.ReplaceQuotaPolicies(t.Context(), without(quotas, "active@global"))
		}},
		{want: "user active: gets access with a deploy", change: func() error {
			f.server.edit(func(config map[string]any) {
				settings := inboundOf(config)["settings"].(map[string]any)
				settings["clients"] = slices.DeleteFunc(settings["clients"].([]any), func(client any) bool { return client.(map[string]any)["email"] == "active@global" })
			})
			return f.server.agent.ReplaceQuotaPolicies(t.Context(), without(quotas, "active@global"))
		}},
		{want: "subscriptions: a deploy stops their delivery", change: func() error { f.server.delivery = true; return nil }},
		{want: "domain: links of the server use vpn.example.test, and a deploy sets other.example.test", args: []string{"--domain", "other.example.test"}},
	} {
		f.server.files, f.server.delivery = maps.Clone(files), false
		if err := errors.Join(f.server.agent.ReplaceUserPolicies(t.Context(), policies), f.server.agent.ReplaceQuotaPolicies(t.Context(), quotas)); err != nil {
			t.Fatal(err)
		}
		if test.change != nil {
			if err := test.change(); err != nil {
				t.Fatal(err)
			}
		}
		out, err := f.adopt("", slices.Concat([]string{"--dry-run"}, adoptArgs, test.args)...)
		if err != nil || !strings.Contains(out, "A deploy from this computer would change:") || !strings.Contains(out, "  - "+test.want) {
			t.Errorf("want %q: %v\n%s", test.want, err, out)
		}
		f.noSecrets(out)
	}
}

// TestAdoptChecksTheWorkspaceAgainAfterTheQuestion changes the workspace while the question waits.
func TestAdoptChecksTheWorkspaceAgainAfterTheQuestion(t *testing.T) {
	for name, test := range map[string]struct{ host, want string }{
		"the same server":           {"203.0.113.10", "in your workspace already"},
		"a server with another key": {"203.0.113.20", "STALE_PLAN"},
	} {
		f := newAdoptFixture(t)
		f.install()
		private, public, err := generateX25519Pair()
		if err != nil {
			t.Fatal(err)
		}
		meanwhile := readerFunc(func(p []byte) (int, error) {
			st := f.open(f.dir)
			defer st.Close()
			if err := st.AddServer(t.Context(), &model.Server{Name: "other", Host: test.host, Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22, XrayVersion: "26.12.22", Role: model.ServerRoleVPN,
				RealityPrivateKey: private, RealityPublicKey: public, RealityShortIDs: "abcd1234", RealityServerName: "www.example.test", RealityTarget: "www.example.test:443", Enabled: true}); err != nil {
				t.Error(err)
			}
			return copy(p, "yes\n"), nil
		})
		out, err := f.adoptWithAnswers(io.MultiReader(strings.NewReader("yes\n"), meanwhile))
		if err == nil || !strings.Contains(err.Error()+errtext.Code(err), test.want) {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		st := f.open(f.dir)
		if servers, err := st.ListServers(t.Context()); err != nil || len(servers) != 1 {
			t.Errorf("%s: %d servers, %v", name, len(servers), err)
		}
		st.Close()
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestAdoptStopsAtAnotherVLESSKey(t *testing.T) {
	st, err := local.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key := func() string {
		seed := make([]byte, 64)
		if _, err := rand.Read(seed); err != nil {
			t.Fatal(err)
		}
		return model.VLESSEncryptionServerPrefix + base64.RawURLEncoding.EncodeToString(seed)
	}
	srv := model.Server{Name: "main", Host: "203.0.113.10", Domain: "vpn.example.test", SSHUser: "root", SSHPort: 22, XrayVersion: "26.12.22", Role: model.ServerRoleVPN,
		RealityPrivateKey: "private", RealityPublicKey: "public", RealityShortIDs: "abcd1234", RealityServerName: "www.example.test", RealityTarget: "www.example.test:443", VLESSServerDecryption: key()}
	if srv.VLESSClientEncryption, err = vlessClientEncryption(srv.VLESSServerDecryption); err != nil {
		t.Fatal(err)
	}
	saved := srv
	saved.Enabled = false
	if err := st.AddServer(t.Context(), &saved); err != nil {
		t.Fatal(err)
	}
	app := &App{ctx: t.Context(), dataDir: t.TempDir(), store: st}
	for _, same := range []bool{true, false} {
		plan := &adoptPlan{server: srv, status: map[string]model.UserAccessStatus{}}
		if !same {
			plan.server.VLESSServerDecryption = key()
		}
		if err := plan.compare(app); err != nil || same != (len(plan.conflicts) == 0) {
			t.Errorf("same %v: %v, %v", same, plan.conflicts, err)
		}
	}
}

func TestAdoptASecondServer(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	if out, err := f.adopt("", adoptArgs...); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := f.adopt("", adoptArgs...); err == nil || !strings.Contains(err.Error(), "in your workspace already") {
		t.Errorf("the same server twice: %v\n%s", err, out)
	}
	f.server.host = "203.0.113.11"
	second := []string{"--host", f.server.host, "--name", "second", "--trust-fingerprint", "SHA256:shown", "--yes"}
	if out, err := f.adopt("", second...); err == nil || !strings.Contains(err.Error(), "has the SSH host key of main") {
		t.Errorf("the same server under another address: %v\n%s", err, out)
	}
	f.server.hostKey = hostKeyFor(t, f.server.host)
	good := maps.Clone(f.server.files)
	savedNothing := func() {
		t.Helper()
		st := f.open(f.dir)
		defer st.Close()
		if servers, err := st.ListServers(t.Context()); err != nil || len(servers) != 1 {
			t.Fatalf("servers: %d, %v", len(servers), err)
		}
	}

	// Other keys, another agent token and another key of one user.
	private, _, err := generateX25519Pair()
	if err != nil {
		t.Fatal(err)
	}
	st := f.open(f.old)
	was, err := st.GetServerByName(t.Context(), "old-name")
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	f.server.files["xray/config.json"] = strings.NewReplacer(was.RealityPrivateKey, private, adoptUsers()[0].UUID, bobUUID).Replace(good["xray/config.json"])
	f.server.files[".env"] = strings.Replace(good[".env"], "XRAYKEEPER_AGENT_TOKEN=", "XRAYKEEPER_AGENT_TOKEN=other", 1)
	out, err := f.adopt("", second...)
	if errtext.Code(err) != "SERVER_ADOPT_CONFLICT" {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"server main has another REALITY key", "agent token differs", "user active has another key"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the error misses %q: %v", want, err)
		}
	}
	f.noSecrets(out + err.Error())
	savedNothing()

	// The same server with a user who has access only there and one with another state.
	f.server.files = maps.Clone(good)
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	changed := slices.Clone(policies)
	for i := range changed {
		switch changed[i].Username {
		case "disabled":
			changed[i].Enabled = true
		case "ending":
			changed[i].Username = "renamed"
		}
	}
	if err := f.server.agent.ReplaceUserPolicies(t.Context(), changed); err != nil {
		t.Fatal(err)
	}
	out, err = f.adopt("", second...)
	if errtext.Code(err) != "SERVER_ADOPT_CONFLICT" || !strings.Contains(err.Error(), "user disabled: access is on on the server and off in this workspace") || !strings.Contains(err.Error(), "user renamed has the key of ending") {
		t.Fatalf("%v\n%s", err, out)
	}
	savedNothing()

	// An equal server joins, with the notes of the workspace.
	if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
		t.Fatal(err)
	}
	st = f.open(f.dir)
	first, err := st.GetServerByName(t.Context(), "main")
	if err != nil {
		t.Fatal(err)
	}
	u, err := st.GetUser(t.Context(), first.ID, "active")
	if err != nil {
		t.Fatal(err)
	}
	u.Notes = "a note"
	if err := st.UpdateUser(t.Context(), u); err != nil {
		t.Fatal(err)
	}

	// Users on one side only and another limit are named, and decided by the operator.
	limited, err := st.GetUser(t.Context(), first.ID, "limited")
	if err != nil {
		t.Fatal(err)
	}
	was5, limit := *limited, int64(7<<30)
	limited.TrafficLimitByte = &limit
	added := &model.User{ServerID: first.ID, Username: "added", UUID: bobUUID, Email: "added@global", Enabled: true}
	if err := errors.Join(st.UpdateUser(t.Context(), limited), st.DeleteUser(t.Context(), first.ID, "unlimited"), st.AddUser(t.Context(), added)); err != nil {
		t.Fatal(err)
	}
	out, err = f.adopt("", append([]string{"--dry-run"}, second...)...)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"user limited: the traffic limit is 5.00GB on the server and 7.00GB in this workspace", "user unlimited: is only on this server", "user added: is not on this server, and a deploy gives access there"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output misses %q:\n%s", want, out)
		}
	}
	unlimited := &model.User{ServerID: first.ID, Username: "unlimited", UUID: adoptUsers()[8].UUID, Email: "unlimited@global", Enabled: true}
	if err := errors.Join(st.UpdateUser(t.Context(), &was5), st.DeleteUser(t.Context(), first.ID, "added"), st.AddUser(t.Context(), unlimited)); err != nil {
		t.Fatal(err)
	}
	unlimited.QuotaEnabled = false
	if err := st.UpdateUser(t.Context(), unlimited); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if out, err := f.adopt("", second...); err != nil || !strings.Contains(out, "so the server is in use") {
		t.Fatalf("%v\n%s", err, out)
	}
	st = f.open(f.dir)
	defer st.Close()
	joined, err := st.GetServerByName(t.Context(), "second")
	if err != nil {
		t.Fatal(err)
	}
	if u, err := st.GetUser(t.Context(), joined.ID, "active"); err != nil || u.Notes != "a note" {
		t.Errorf("the note was not taken from the workspace: %+v, %v", u, err)
	}
}

func TestVLESSClientEncryptionIsComputedAsXrayDoes(t *testing.T) {
	// The expected value is the checksum of what `xray mlkem768 -i` prints for this seed.
	seed := make([]byte, 64)
	for i := range seed {
		seed[i] = byte(i)
	}
	client, err := vlessClientEncryption(model.VLESSEncryptionServerPrefix + base64.RawURLEncoding.EncodeToString(seed))
	if err != nil {
		t.Fatal(err)
	}
	if got := util.SHA256Bytes([]byte(strings.TrimPrefix(client, model.VLESSEncryptionClientPrefix))); got != "4a129442ff00a7dfbcd1eefc4675e6d1b3921f25d971ef2f8499f6f6883d7175" {
		t.Errorf("checksum %s", got)
	}
	if _, err := vlessClientEncryption("none"); err == nil {
		t.Error("accepted an unknown form")
	}
}

// TestAdoptNeverLogsTheAnswerOfTheServer stops the command in the middle of the answer.
func TestAdoptNeverLogsTheAnswerOfTheServer(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\necho 'config c2VjcmV0'\necho 'lost' >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	var logged bytes.Buffer
	app := &App{ctx: t.Context(), dataDir: t.TempDir(), writer: io.Discard, logger: slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))}
	d := &adoption{setup: &setup{App: app, setupOptions: setupOptions{host: "203.0.113.10"}, hostKeyLine: setupHostKey}}
	_, err := d.read(model.Server{Host: "203.0.113.10", SSHUser: "root", SSHPort: 22, SSHStrictHostKey: true})
	if err == nil || strings.Contains(err.Error()+logged.String(), "c2VjcmV0") {
		t.Errorf("error %v, log:\n%s", err, logged.String())
	}
}
