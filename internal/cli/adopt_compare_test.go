package cli

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/stats"
)

// client returns the settings of a user in the first connection method.
func clientOf(config map[string]any, email string) map[string]any {
	for _, client := range inboundOf(config)["settings"].(map[string]any)["clients"].([]any) {
		if client := client.(map[string]any); client["email"] == email {
			return client
		}
	}
	return nil
}

func realityOf(config map[string]any) map[string]any {
	return inboundOf(config)["streamSettings"].(map[string]any)["realitySettings"].(map[string]any)
}

func (s *installed) setEnv(name, value string) {
	s.t.Helper()
	lines := strings.Split(s.files[".env"], "\n")
	i := slices.IndexFunc(lines, func(line string) bool { return strings.HasPrefix(line, name+"=") })
	if i < 0 {
		s.t.Fatalf("no variable %s", name)
	}
	lines[i] = name + "=" + value
	s.files[".env"] = strings.Join(lines, "\n")
}

func (s *installed) setPolicies(change func([]model.UserPolicy) []model.UserPolicy) {
	s.t.Helper()
	policies, err := s.agent.ListUserPolicies(s.t.Context())
	if err != nil {
		s.t.Fatal(err)
	}
	if err := s.agent.ReplaceUserPolicies(s.t.Context(), change(policies)); err != nil {
		s.t.Fatal(err)
	}
}

// second makes another server of the old workspace with these connection methods. The fixture talks to
// the new server from now on, and first brings the old one back.
func (f *adoptFixture) second(host, profiles string) (first func()) {
	f.t.Helper()
	was := f.server
	st := f.open(f.old)
	defer st.Close()
	srv, err := st.GetServerByName(f.t.Context(), "old-name")
	if err != nil {
		f.t.Fatal(err)
	}
	before := *srv
	srv.PrimaryProfile, srv.EnabledProfiles = strings.Split(profiles, ",")[0], profiles
	if err := st.UpdateServer(f.t.Context(), srv); err != nil {
		f.t.Fatal(err)
	}
	f.server = newInstalled(f.t, host)
	if err := f.deploy(f.old); err != nil {
		f.t.Fatal(err)
	}
	if err := st.UpdateServer(f.t.Context(), &before); err != nil {
		f.t.Fatal(err)
	}
	// The end date that has passed on the first server is the same here.
	policies, err := was.agent.ListUserPolicies(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	f.server.setPolicies(func([]model.UserPolicy) []model.UserPolicy { return policies })
	f.server.enforce()
	return func() { f.server = was }
}

func (f *adoptFixture) args(name string, more ...string) []string {
	return append([]string{"--host", f.server.host, "--name", name, "--trust-fingerprint", "SHA256:shown", "--yes"}, more...)
}

func (f *adoptFixture) mustAdopt(name, want string) string {
	f.t.Helper()
	out, err := f.adopt("", f.args(name)...)
	if err != nil || !strings.Contains(out, want) {
		f.t.Fatalf("want %q: %v\n%s", want, err, out)
	}
	return out
}

func (f *adoptFixture) saved(name string) model.Server {
	f.t.Helper()
	st := f.open(f.dir)
	defer st.Close()
	srv, err := st.GetServerByName(f.t.Context(), name)
	if err != nil {
		f.t.Fatal(err)
	}
	return *srv
}

// TestAdoptRefusesValuesThatReachAShellOrALink is about a server that somebody else controls: its values
// must not reach the other servers.
func TestAdoptRefusesValuesThatReachAShellOrALink(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	files := maps.Clone(f.server.files)
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	link := func(from, to string) func() {
		return func() {
			f.server.files["monitoring/telegram-bot/link-config.json"] = strings.Replace(files["monitoring/telegram-bot/link-config.json"], from, to, 1)
		}
	}
	reality := func(name string, value any) func() {
		return func() { f.server.edit(func(config map[string]any) { realityOf(config)[name] = value }) }
	}
	user := func(change func(*model.UserPolicy)) func() {
		return func() {
			f.server.setPolicies(func(list []model.UserPolicy) []model.UserPolicy {
				i := slices.IndexFunc(list, func(p model.UserPolicy) bool { return p.Username == "disabled" })
				change(&list[i])
				return list
			})
		}
	}
	for name, test := range map[string]struct {
		change func()
		want   string
	}{
		"a command in the token":         {func() { f.server.setEnv("XRAYKEEPER_AGENT_TOKEN", "x$(ATTACK)") }, "agent token"},
		"a long token":                   {func() { f.server.setEnv("XRAYKEEPER_AGENT_TOKEN", strings.Repeat("ATTACK", 50)) }, "agent token"},
		"a command in the image":         {func() { f.server.setEnv("XRAY_IMAGE", "ghcr.io/xtls/xray-core:1;ATTACK") }, "version of Xray"},
		"a domain with more of a link":   {link("vpn.example.test", "ATTACK@vpn.example.test"), "domain"},
		"a domain that turns the text":   {link("vpn.example.test", "\u202eATTACK"), "domain"},
		"a server name with a parameter": {reality("serverNames", []string{"www.example.test&ATTACK"}), "REALITY server name"},
		"a target with a command":        {reality("target", "www.example.test:443;ATTACK"), "REALITY target"},
		"a short ID that is not hex":     {reality("shortIds", []string{"ATTACK"}), "short IDs"},
		"a client version":               {reality("minClientVer", "1;ATTACK"), "client version"},
		"a key with more of a link":      {user(func(p *model.UserPolicy) { p.UUID = "ATTACK@198.51.100.1" }), "not a UUID"},
		"a name that turns the text":     {user(func(p *model.UserPolicy) { p.Username = "a\u202eb" }), "not allowed in a name"},
	} {
		f.server.files = maps.Clone(files)
		if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
			t.Fatal(err)
		}
		test.change()
		out, err := f.adopt("", adoptArgs...)
		if err == nil || !strings.Contains(err.Error(), test.want) || strings.Contains(out+err.Error(), "ATTACK") || strings.Contains(out+err.Error(), "\u202e") {
			t.Errorf("%s: %v\n%s", name, err, out)
		}
		if _, err := os.Stat(f.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: a workspace was created", name)
		}
	}

	// Names of people in any script stay possible.
	f.server.files = maps.Clone(files)
	if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
		t.Fatal(err)
	}
	user(func(p *model.UserPolicy) { p.Username = "O'Brien & Анна می\u200cخواهم" })()
	if out, err := f.adopt("", append([]string{"--dry-run"}, adoptArgs...)...); err != nil || !strings.Contains(out, "O'Brien & Анна") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestAdoptStopsAnAnswerWithoutAnEnd(t *testing.T) {
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\nexec yes 'config AAAA'\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	d := &adoption{setup: &setup{App: &App{ctx: t.Context(), writer: io.Discard}}}
	if _, err := d.read(model.Server{Host: "203.0.113.10", SSHUser: "root", SSHPort: 22}); err == nil || !strings.Contains(err.Error(), "longer than 32 MB") {
		t.Error(err)
	}
}

func TestAdoptNamesAServerOfVersionOne(t *testing.T) {
	d := &adoption{setup: &setup{App: &App{ctx: t.Context(), writer: io.Discard, remoteExecHook: func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{Stdout: "old\n"}, nil
	}}}}
	_, err := d.read(model.Server{Host: "203.0.113.10"})
	if text := errtext.Format(err); errtext.Code(err) != "SERVER_TOO_OLD" || strings.Contains(text, "setup") || !strings.Contains(text, "1.x") {
		t.Error(text)
	}
}

// TestAdoptNamesHiddenDifferences has the differences that a comparison by name or by part could miss.
func TestAdoptNamesHiddenDifferences(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	files := maps.Clone(f.server.files)
	policies, err := f.server.agent.ListUserPolicies(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	repeat := func(list string) func() {
		return func() {
			f.server.edit(func(config map[string]any) {
				items := config[list].([]any)
				config[list] = append([]any{map[string]any{"tag": items[0].(map[string]any)["tag"], "protocol": "other"}}, items...)
			})
		}
	}
	for _, test := range []struct {
		want   string
		change func()
	}{
		{"setting outbounds", repeat("outbounds")},
		{"setting inbounds", repeat("inbounds")},
		{"user active: a deploy changes the connection settings", func() {
			f.server.edit(func(config map[string]any) { clientOf(config, "active@global")["level"] = 1 })
		}},
		{"variable HAND_MADE: a deploy removes it", func() { f.server.files[".env"] += "HAND_MADE=1\n" }},
		{"variable XRAYKEEPER_AGENT_HOST_PORT: the server does not have it, and a deploy sets it", func() {
			f.server.files[".env"] = strings.Replace(files[".env"], "XRAYKEEPER_AGENT_HOST_PORT=", "#", 1)
		}},
		{"domain: it is not known", func() { delete(f.server.files, "monitoring/telegram-bot/link-config.json") }},
		{"users Active and active: Xray ignores letter case", func() {
			f.server.setPolicies(func(list []model.UserPolicy) []model.UserPolicy {
				return append(list, model.UserPolicy{Username: "Active", Email: "Active@global", UUID: bobUUID, Enabled: true})
			})
		}},
	} {
		f.server.files = maps.Clone(files)
		if err := f.server.agent.ReplaceUserPolicies(t.Context(), policies); err != nil {
			t.Fatal(err)
		}
		test.change()
		out, err := f.adopt("", append([]string{"--dry-run"}, adoptArgs...)...)
		if err != nil || !strings.Contains(out, "\n  - "+test.want) {
			t.Errorf("want %q: %v\n%s", test.want, err, out)
		}
		f.noSecrets(out)
	}

	f.server.files = maps.Clone(files)
	f.server.edit(func(config map[string]any) {
		settings := inboundOf(config)["settings"].(map[string]any)
		settings["clients"] = append(settings["clients"].([]any), clientOf(config, "active@global"))
	})
	if out, err := f.adopt("", adoptArgs...); err == nil || !strings.Contains(err.Error(), `"active@global" twice`) {
		t.Errorf("a user twice: %v\n%s", err, out)
	}
}

func TestAdoptWithoutREALITYThenWithIt(t *testing.T) {
	for _, profiles := range []string{model.TransportProfilePlainXHTTP, model.TransportProfileTLSSelfSNIWeb} {
		t.Run(profiles, func(t *testing.T) {
			f := newAdoptFixture(t)
			f.install()
			first := f.second("203.0.113.11", profiles)
			st := f.open(f.old)
			was, err := st.GetServerByName(t.Context(), "old-name")
			st.Close()
			if err != nil {
				t.Fatal(err)
			}
			if out := f.mustAdopt("plain", "so the server is in use"); !strings.Contains(out, "until you adopt a server that has the key") {
				t.Errorf("the output does not say what the key is:\n%s", out)
			}
			if f.saved("plain").RealityPrivateKey == was.RealityPrivateKey {
				t.Fatal("the server knew the REALITY key")
			}
			plain := f.server
			// One more without the key must not stop the later one that has it.
			f.server = newInstalled(t, "203.0.113.12")
			f.server.files, f.server.agent, f.server.xray = plain.files, plain.agent, plain.xray
			f.mustAdopt("plain-2", "so the server is in use")

			first()
			out, err := f.adopt("", f.args("main")...)
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			for _, name := range []string{"plain", "plain-2", "main"} {
				if srv := f.saved(name); srv.RealityPrivateKey != was.RealityPrivateKey || srv.RealityPublicKey != was.RealityPublicKey || srv.RealityShortIDs != was.RealityShortIDs {
					t.Errorf("%s has another REALITY key", name)
				}
			}
			st = f.open(f.dir)
			defer st.Close()
			if marked, err := st.HasPlaceholderReality(t.Context(), f.saved("plain").ID); err != nil || marked {
				t.Errorf("the key still counts as made up: %v", err)
			}
			if err := (&App{ctx: t.Context(), store: st}).ensureRealityParity(); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestAdoptKeepsAREALITYKeyThatIsUsed: once people connect with the key that was made up, it is real.
func TestAdoptKeepsAREALITYKeyThatIsUsed(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	first := f.second("203.0.113.11", model.TransportProfilePlainXHTTP)
	f.mustAdopt("plain", "so the server is in use")
	st := f.open(f.dir)
	srv, err := st.GetServerByName(t.Context(), "plain")
	if err != nil {
		t.Fatal(err)
	}
	srv.EnabledProfiles += "," + model.TransportProfileRealityTCPVision
	if err := st.UpdateServer(t.Context(), srv); err != nil {
		t.Fatal(err)
	}
	st.Close()
	first()
	if out, err := f.adopt("", f.args("main")...); errtext.Code(err) != "SERVER_ADOPT_CONFLICT" || !strings.Contains(err.Error(), "server plain has another REALITY key") {
		t.Errorf("%v\n%s", err, out)
	}
	if got := f.saved("plain").RealityPrivateKey; got != srv.RealityPrivateKey {
		t.Error("a key in use was replaced")
	}
}

func TestAcceptReadsTheServerAgain(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
	f.mustAdopt("main", "out of use")
	waits := func(want bool) {
		t.Helper()
		if srv := f.saved("main"); srv.Enabled == want || (srv.LastDeployAt == nil) != want {
			t.Errorf("waits %v: enabled %v, deployed %v", want, srv.Enabled, srv.LastDeployAt)
		}
	}
	accept := func(args ...string) (string, error) {
		return f.adopt("", append([]string{"--accept", "main"}, args...)...)
	}

	// The same state gives the same list.
	if out, err := accept("--dry-run"); err != nil || strings.Contains(out, "(new)") || strings.Contains(out, "changed since") || !strings.Contains(out, "XRAYKEEPER_CONNECTION_DIAGNOSTICS") {
		t.Errorf("%v\n%s", err, out)
	}
	f.server.silent = true
	if out, err := accept("--yes"); err == nil || !strings.Contains(err.Error(), "does not answer") {
		t.Errorf("accepted without a reading: %v\n%s", err, out)
	}
	f.server.silent = false
	waits(true)

	// Something new was changed on the old computer. --yes accepts only what was shown before.
	f.server.setEnv("XRAYKEEPER_AGENT_HOST_PORT", "19999")
	f.server.setPolicies(func(list []model.UserPolicy) []model.UserPolicy {
		return append(list, model.UserPolicy{Username: "late", Email: "late@global", UUID: bobUUID, Enabled: true})
	})
	f.server.xray["vless-reality late@global"] = bobUUID
	out, err := accept("--yes")
	if errtext.Code(err) != "STALE_PLAN" {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, want := range []string{"variable XRAYKEEPER_AGENT_HOST_PORT (new)", "user late: is not in this workspace, and a deploy removes the access (new)", "changed since main was adopted"} {
		if !strings.Contains(out, want) {
			t.Errorf("the output misses %q:\n%s", want, out)
		}
	}
	waits(true)
	if err := f.deploy(f.dir); errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
		t.Errorf("deploy: %v", err)
	}
	// Less than was shown needs no second look.
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "")
	if out, err := accept("--yes"); err != nil || strings.Contains(out, "(new)") {
		t.Fatalf("%v\n%s", err, out)
	}
	waits(false)
	if _, err := accept("--yes"); err == nil {
		t.Error("accepted twice")
	}
}

// TestAcceptAsksAndComparesAgain accepts only what the operator has seen.
func TestAcceptAsksAndComparesAgain(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
	f.mustAdopt("main", "out of use")
	f.server.setEnv("XRAYKEEPER_AGENT_HOST_PORT", "19999")
	accept := func(answers io.Reader) (string, error) {
		out := &bytes.Buffer{}
		d := &adoption{setup: &setup{App: &App{ctx: t.Context(), dataDir: f.dir, writer: out, remoteExecHook: f.server.ssh}, answers: bufio.NewReader(answers)}, accept: "main"}
		err := d.acceptDifferences(false)
		if !strings.Contains(out.String(), "XRAYKEEPER_AGENT_HOST_PORT (new)") {
			t.Errorf("the new difference was not shown:\n%s", out)
		}
		return out.String(), err
	}
	if out, err := accept(strings.NewReader("no\n")); err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		t.Errorf("%v\n%s", err, out)
	}
	meanwhile := readerFunc(func(p []byte) (int, error) {
		st := f.open(f.dir)
		defer st.Close()
		if err := st.DeleteUser(t.Context(), f.saved("main").ID, "active"); err != nil {
			t.Error(err)
		}
		return copy(p, "yes\n"), nil
	})
	if out, err := accept(meanwhile); errtext.Code(err) != "STALE_PLAN" || f.saved("main").Enabled {
		t.Errorf("%v\n%s", err, out)
	}
	if out, err := accept(strings.NewReader("yes\n")); err != nil || !f.saved("main").Enabled {
		t.Errorf("%v\n%s", err, out)
	}
}

// TestTwoWaitingServersGetTheSameUsers: whatever is accepted first, the lists name what a deploy does.
func TestTwoWaitingServersGetTheSameUsers(t *testing.T) {
	for _, order := range [][2]string{{"one", "two"}, {"two", "one"}} {
		f := newAdoptFixture(t)
		f.install()
		f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
		servers := map[string]*installed{"one": f.server}
		f.second("203.0.113.11", model.TransportProfileRealityTCPVision)
		f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
		servers["two"] = f.server
		// The user "active" is only on the first server.
		f.server.setPolicies(func(list []model.UserPolicy) []model.UserPolicy {
			return slices.DeleteFunc(list, func(p model.UserPolicy) bool { return p.Username == "active" })
		})
		f.server.edit(func(config map[string]any) {
			settings := inboundOf(config)["settings"].(map[string]any)
			settings["clients"] = slices.DeleteFunc(settings["clients"].([]any), func(client any) bool { return client.(map[string]any)["email"] == "active@global" })
		})
		for _, name := range []string{"one", "two"} {
			f.server = servers[name]
			if out := f.mustAdopt(name, "out of use"); strings.Contains(out, "user active:") {
				t.Errorf("a server that waits decides about users:\n%s", out)
			}
		}
		f.server = servers[order[0]]
		if out, err := f.adopt("", "--accept", order[0], "--yes"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		f.server = servers[order[1]]
		want := map[string]string{"two": "user active: is not on this server, and a deploy gives access there", "one": "user active: is only on this server, and a deploy of the others gives access there too"}[order[1]]
		if out, err := f.adopt("", "--accept", order[1], "--yes"); errtext.Code(err) != "STALE_PLAN" || !strings.Contains(out, want) {
			t.Errorf("want %q: %v\n%s", want, err, out)
		}
		if out, err := f.adopt("", "--accept", order[1], "--yes"); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		st := f.open(f.dir)
		app := &App{ctx: t.Context(), dataDir: f.dir, store: st}
		for _, name := range []string{"one", "two"} {
			wanted, err := app.canonicalUsersOnServer(f.saved(name))
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(wanted.users, func(u model.User) bool { return u.Username == "active" })
			j := slices.IndexFunc(wanted.users, func(u model.User) bool { return u.Username == "unlimited" })
			if len(wanted.users) != len(adoptUsers()) || i < 0 || !wanted.users[i].Enabled || j < 0 || wanted.users[j].QuotaEnabled {
				t.Errorf("%s first: %s gets %+v", order[0], name, wanted.users)
			}
		}
		st.Close()
	}
}

func TestAnUnlimitedUserStaysUnlimitedOnAnotherServer(t *testing.T) {
	f := newAdoptFixture(t)
	st := f.open(f.old)
	defer st.Close()
	srv, err := st.GetServerByName(t.Context(), "old-name")
	if err != nil {
		t.Fatal(err)
	}
	other := *srv
	other.Name, other.Host, other.Enabled = "other", "203.0.113.11", false
	if err := st.AddServer(t.Context(), &other); err != nil {
		t.Fatal(err)
	}
	if _, err := (&App{ctx: t.Context(), dataDir: f.old, store: st}).takeServerIntoUse(other); err != nil {
		t.Fatal(err)
	}
	for _, want := range adoptUsers() {
		if u, err := st.GetUser(t.Context(), other.ID, want.Username); err != nil || u.QuotaEnabled != want.QuotaEnabled {
			t.Errorf("user %s: %+v, %v", want.Username, u, err)
		}
	}
}

func TestAdoptLeavesNoPreviewBehind(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	scratch, inside := t.TempDir(), 0
	d := &adoption{setup: &setup{App: &App{ctx: t.Context(), dataDir: f.dir, writer: io.Discard}}, scratch: func() (string, error) { inside++; return t.TempDir(), nil }}
	found := &deploy.Installation{Config: []byte(f.server.files["xray/config.json"]), Env: []byte(f.server.files[".env"]), Link: []byte(f.server.files["monitoring/telegram-bot/link-config.json"])}
	found.Users, _ = json.Marshal(f.server.status())
	base := model.Server{Name: "main", Host: f.server.host, SSHUser: "root", SSHPort: 22}
	// Nothing with keys may be outside the folder that an interrupt removes.
	d.scratch = func() (string, error) { inside++; return scratch, os.Chmod(tmp, 0o500) }
	if _, err := d.plan(found, base); err != nil {
		t.Error(err)
	}
	if err := os.Chmod(tmp, 0o700); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(scratch); err != nil || len(left) > 0 || inside == 0 {
		t.Errorf("left %v, %v", left, err)
	}
}

// TestAdoptReadsAServerOfVersion210: testdata has the files that version 2.1.0 made. A change of the
// configuration or of .env that needs no decision of the operator must not stop at an acceptance.
func TestAdoptReadsAServerOfVersion210(t *testing.T) {
	clearTelegramSetupEnv(t)
	setRuntimeBinaryOverrides(t)
	t.Setenv("XRAYKEEPER_AGENT_TOKEN", "")
	private, public, err := generateX25519Pair()
	if err != nil {
		t.Fatal(err)
	}
	seed := make([]byte, 64)
	if _, err := rand.Read(seed); err != nil {
		t.Fatal(err)
	}
	fill := strings.NewReplacer("@REALITY@", private, "@PUBLIC@", public, "@TOKEN@", "a-token", "@VLESS@", model.VLESSEncryptionServerPrefix+base64.RawURLEncoding.EncodeToString(seed))
	file := func(name string) []byte {
		raw, err := os.ReadFile(filepath.Join("testdata", "installed-2.1.0", name))
		if err != nil {
			t.Fatal(err)
		}
		return []byte(fill.Replace(string(raw)))
	}
	found := &deploy.Installation{Config: file("config.json"), Env: file("env.txt"), Link: file("link-config.json")}
	found.Users, err = json.Marshal(model.UserStatusResponse{Users: []model.UserAccessStatus{
		{Username: "anna", Email: "anna@global", UUID: "00000000-0000-4000-8000-000000000001", Enabled: true, EffectiveEnabled: true, QuotaPolicyKnown: true, QuotaEnabled: true, Window30DQuotaByte: stats.DefaultWindow30DQuotaBytes, HasRuntimeIdentity: true},
		{Username: "boris", Email: "boris@global", UUID: "00000000-0000-4000-8000-000000000002"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	d := &adoption{setup: &setup{App: &App{ctx: t.Context(), dataDir: filepath.Join(t.TempDir(), "none"), writer: io.Discard}}, scratch: func() (string, error) { return t.TempDir(), nil }}
	plan, err := d.plan(found, model.Server{Name: "main", Host: "203.0.113.10", SSHUser: "root", SSHPort: 22})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.differences)+len(plan.conflicts) > 0 {
		t.Errorf("a deploy changes %q, conflicts %q", plan.differences, plan.conflicts)
	}
	if srv := plan.server; srv.XrayVersion != "26.12.22" || srv.Domain != "vpn.example.test" || len(srv.NormalizedEnabledProfiles()) != 3 || srv.RealityPublicKey != public || len(plan.users) != 2 {
		t.Errorf("read %d users, Xray %s, domain %s, %v", len(plan.users), srv.XrayVersion, srv.Domain, srv.NormalizedEnabledProfiles())
	}
}

// TestAdoptInAnEncryptedWorkspace runs the main tests again with a secret key, which a process reads once.
func TestAdoptInAnEncryptedWorkspace(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.v", "-test.run", "^(TestAdoptThenDeployKeepsAccessOfEveryUser|TestAdoptWithoutREALITYThenWithIt|TestAcceptReadsTheServerAgain|TestAdoptKeepsTheSettingsOfTheServer)$")
	cmd.Env = append(os.Environ(), testEncrypted+"=1")
	if out, err := cmd.CombinedOutput(); err != nil || strings.Count(string(out), "\n--- PASS: Test") != 4 {
		t.Errorf("%v\n%s", err, out)
	}
}

// testEncrypted makes the adopt tests use a secret key.
const testEncrypted = "XRAYKEEPER_TEST_ENCRYPTED"
