package cli

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/app"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/machine"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"

	"github.com/spf13/cobra"
)

const setupHostKey = "203.0.113.10 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJdD7y3aLq454yWBdwLWbieU1ebz9/cu7/QEXn9OIeZJ"

func newSetupTest(t *testing.T, answers string) (*setup, *bytes.Buffer) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	previous := scanHostKeysFn
	scanHostKeysFn = func(*cobra.Command, string, int) ([]hostKey, error) {
		return []hostKey{{Fingerprint: "SHA256:shown", Line: setupHostKey}}, nil
	}
	t.Cleanup(func() { scanHostKeysFn = previous })
	out := &bytes.Buffer{}
	s := &setup{App: &App{ctx: context.Background(), dataDir: t.TempDir(), writer: out}, setupOptions: setupOptions{host: "203.0.113.10", sshUser: "root", sshPort: 22}}
	if answers != "" {
		s.answers = bufio.NewReader(strings.NewReader(answers))
	}
	s.readPassword = func() (string, error) { t.Error("asked for a password"); return "", nil }
	return s, out
}

func TestSetupSavesTheConfirmedServer(t *testing.T) {
	s, out := newSetupTest(t, "yes\n")
	identity := filepath.Join(os.Getenv("HOME"), ".ssh", "id_ed25519")
	if _, err := ssh.EnsureKey(identity); err != nil {
		t.Fatal(err)
	}
	s.remoteExecHook = func(cfg ssh.Config, _ time.Duration, _ string) (ssh.Result, error) {
		if known, err := os.ReadFile(cfg.KnownHostsFile); err != nil || !cfg.StrictHostKey || strings.TrimSpace(string(known)) != setupHostKey {
			t.Errorf("logged in without the confirmed host key: %q, %v", known, err)
		}
		return ssh.Result{Stdout: "x86_64"}, nil
	}
	if srv, err := s.findServer(nil); err != nil || srv != nil || s.name != "main" {
		t.Fatalf("new server: %v, %v, name %q", srv, err, s.name)
	}
	srv, err := s.register(nil)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if srv.Name != "main" || srv.Domain != "203.0.113.10" || srv.SSHIdentityFile != identity || !srv.SSHStrictHostKey {
		t.Errorf("saved %+v", srv)
	}
	if !strings.Contains(out.String(), "SHA256:shown") || !strings.Contains(out.String(), "$ xraykeeper server add --name main") {
		t.Errorf("output:\n%s", out)
	}

	// The second run finds the server, and another address gets another name.
	servers, err := s.servers()
	if err != nil {
		t.Fatal(err)
	}
	s.name = ""
	if again, err := s.findServer(servers); err != nil || again == nil || again.Name != "main" {
		t.Errorf("second run: %v, %v", again, err)
	}
	s.host = "203.0.113.11"
	if other, err := s.findServer(servers); err != nil || other != nil || s.name != "server-2" {
		t.Errorf("another server: %v, %v, name %q", other, err, s.name)
	}
	s.name = "main"
	if _, err := s.findServer(servers); err == nil {
		t.Error("took the name of a server with another address")
	}
}

func TestSetupStopsWithoutAConfirmation(t *testing.T) {
	for _, test := range []struct{ answers, fingerprint, want string }{
		{"no\n", "", "not confirmed"},
		{"", "", "--trust-fingerprint"},
		{"yes\n", "SHA256:other", "SSH_HOST_KEY_CHANGED"},
	} {
		s, _ := newSetupTest(t, test.answers)
		s.name, s.fingerprint = "main", test.fingerprint
		s.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
			t.Error("reached the server")
			return ssh.Result{}, nil
		}
		if _, err := s.register(nil); err == nil || !strings.Contains(err.Error()+errtext.Code(err), test.want) {
			t.Errorf("answers %q: %v", test.answers, err)
		}
		if servers, err := s.servers(); err != nil || len(servers) != 0 {
			t.Errorf("answers %q saved %v, %v", test.answers, servers, err)
		}
	}
}

func TestSetupAsksForAPasswordOnlyWhenNoKeyWorks(t *testing.T) {
	refused := func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{}, &detailedError{code: "SSH_ACCESS_FAILED", detail: errors.New("refused")}
	}
	s, _ := newSetupTest(t, "")
	s.hostKeyLine, s.remoteExecHook = setupHostKey, refused
	if _, err := s.login(); err == nil || !strings.Contains(err.Error(), "--ssh-identity") {
		t.Errorf("nobody to answer: %v", err)
	}

	s, out := newSetupTest(t, "yes\n")
	s.hostKeyLine, s.remoteExecHook = setupHostKey, refused
	asked := 0
	s.readPassword = func() (string, error) { asked++; return "", nil }
	if _, err := s.login(); err == nil || asked != 1 {
		t.Errorf("an empty password must stop: %v, asked %d times", err, asked)
	}
	if !strings.Contains(out.String(), "The password is not saved") {
		t.Errorf("output:\n%s", out)
	}

	// A chosen key is the only one to try, and other failures are not about the key.
	s, _ = newSetupTest(t, "yes\n")
	s.hostKeyLine, s.remoteExecHook, s.sshIdentity = setupHostKey, refused, "/keys/mine"
	if _, err := s.login(); errtext.Code(err) != "SSH_ACCESS_FAILED" {
		t.Errorf("chosen key: %v", err)
	}
}

func TestSetupFindsThePerson(t *testing.T) {
	s, out := newSetupTest(t, "")
	store, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	server := model.Server{Name: "main", Host: "203.0.113.10", Domain: "vpn.example.com", SSHUser: "root", SSHPort: 22, XrayVersion: "26.1.1", RealityPrivateKey: "a", RealityPublicKey: "b", RealityShortIDs: "ab", RealityServerName: "example.com", RealityTarget: "example.com:443", Enabled: true}
	if err := store.AddServer(s.ctx, &server); err != nil {
		t.Fatal(err)
	}
	if err := store.AddUser(s.ctx, &model.User{ServerID: server.ID, Username: "anna", Email: "anna@main", UUID: "11111111-1111-4111-8111-111111111111", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	_ = store.Close()
	s.username = "anna"
	if err := s.person(); err != nil || !strings.Contains(out.String(), "anna has access already") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestAccessRequestNeedsTheConfirmedHostKey(t *testing.T) {
	s, _ := newSetupTest(t, "")
	backend := app.NewDesktopService(context.Background(), s.dataDir)
	defer backend.Close()
	backend.AttachControl(context.Background(), &deskControl{dataDir: s.dataDir, template: s.App})
	const password = "do-not-print-me"
	request := func(fingerprint string) string {
		var out bytes.Buffer
		in := `{"id":"1","method":"engine.hello","params":{"protocolVersion":1}}` + "\n" +
			`{"id":"2","method":"access.install","params":{"host":"203.0.113.10","port":22,"user":"root","password":"` + password + `","fingerprint":"` + fingerprint + `"}}` + "\n"
		if err := machine.Serve(context.Background(), strings.NewReader(in), &out, backend); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	for fingerprint, want := range map[string]string{"SHA256:other": "SSH_HOST_KEY_CHANGED", "": "INVALID_PARAMS"} {
		answer := request(fingerprint)
		if !strings.Contains(answer, `"access.install"`) || !strings.Contains(answer, want) || strings.Contains(answer, password) {
			t.Errorf("fingerprint %q: %s", fingerprint, answer)
		}
	}
	if _, err := os.Stat(workspaceKey(s.dataDir)); err == nil {
		t.Error("made a key for a server that was not confirmed")
	}
}
