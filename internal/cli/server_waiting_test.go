package cli

import (
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/errtext"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
)

func TestCommandsRefuseAServerThatWaits(t *testing.T) {
	f := newAdoptFixture(t)
	f.install()
	f.server.setEnv("XRAYKEEPER_CONNECTION_DIAGNOSTICS", "full")
	f.mustAdopt("main", "out of use")
	control := &deskControl{dataDir: f.dir, template: &App{ctx: t.Context(), dataDir: f.dir, writer: io.Discard}}
	refused := func(id string, values map[string]string, arguments ...string) bool {
		t.Helper()
		_, err := control.Prepare(t.Context(), operations.Request{Action: id, Values: values, Arguments: arguments})
		return errtext.Code(err) == "SERVER_NOT_ACCEPTED"
	}
	named := map[string]string{"server": "main"}
	for _, test := range []struct {
		id        string
		values    map[string]string
		arguments []string
		refused   bool
	}{
		{"server.add", map[string]string{"name": "new", "host": "203.0.113.30", "domain": "vpn.example.test"}, nil, true},
		{"deploy", nil, []string{"main"}, true},
		{"restart", nil, []string{"main"}, true},
		{"server.init", nil, []string{"main"}, true},
		{"server.enable", nil, []string{"main"}, true},
		{"server.cleanup", map[string]string{"confirm": "main"}, []string{"main"}, true},
		{"server.monitor.up", nil, []string{"main"}, true},
		{"server.monitor.down", nil, []string{"main"}, true},
		{"server.monitor.telegram-setup", nil, []string{"main"}, true},
		{"server.delivery", map[string]string{"enable": "true"}, []string{"main"}, true},
		{"server.take-over", nil, []string{"main"}, true},
		{"server.certificate", nil, []string{"main"}, true},
		{"server.restore", map[string]string{"remote-path": "/opt/xraykeeper-backups/main-1.tgz"}, []string{"main"}, true},
		{"server.settings", nil, []string{"main"}, false},
		{"server.set-settings", nil, []string{"main", "SECURITY_PROFILE=off"}, false},
		{"server.backend.attach", map[string]string{"proxy": "entry", "backend": "main"}, nil, true},
		{"update.apply", nil, []string{"main"}, true},
		{"user.debug.start", map[string]string{"server": "main", "username": "active"}, nil, true},
		{"user.reconcile", map[string]string{"from-server": "main", "all": "true", "apply": "true"}, nil, true},
		{"user.add", map[string]string{"username": "new"}, nil, true}, // no other server is in use
		{"server.set-country", nil, []string{"main", "none"}, false},
		{"server.profile.enable", nil, []string{"main", "vless-xhttp-vlessenc"}, true},
		{"server.profile.switch", nil, []string{"main", "vless-xhttp-vlessenc"}, true},
		{"server.profile.enable", nil, []string{"main", "vless-xhttp-plain"}, false},
		{"server.remove", map[string]string{"confirm": "main"}, []string{"main"}, false},
		{"doctor", nil, []string{"main"}, false},
		{"user.list", named, nil, false},
	} {
		if got := refused(test.id, test.values, test.arguments...); got != test.refused {
			_, err := control.Prepare(t.Context(), operations.Request{Action: test.id, Values: test.values, Arguments: test.arguments})
			t.Errorf("%s: refused %v, want %v (%v)", test.id, got, test.refused, err)
		}
	}

	// setup must stop before it touches the new server or the waiting one.
	for _, host := range []string{"203.0.113.30", f.server.host} {
		s := &setup{App: &App{ctx: t.Context(), dataDir: f.dir, writer: io.Discard, remoteExecHook: func(ssh.Config, time.Duration, string) (ssh.Result, error) {
			t.Error("setup reached a server")
			return ssh.Result{}, errors.New("no")
		}}, setupOptions: setupOptions{host: host, sshUser: "root", sshPort: 22, fingerprint: "SHA256:shown", username: "new"}}
		if err := s.run(); errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
			t.Errorf("setup of %s: %v", host, err)
		}
	}
}

// waits makes a server one that was adopted and that nobody accepted yet.
func waits(t *testing.T, st *local.Store, name string) {
	t.Helper()
	srv, err := st.GetServerByName(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	srv.Enabled = false
	if err := errors.Join(st.UpdateServer(t.Context(), srv), st.SetAdoptDifferences(t.Context(), srv.ID, []string{"one"})); err != nil {
		t.Fatal(err)
	}
}

// TestUserChangesNameAServerThatWaits: a removed person keeps the access there.
func TestUserChangesNameAServerThatWaits(t *testing.T) {
	const want = "note: second was adopted and waits for your answer, so this change does not reach it, and people keep their present access there. To take it into use: `xraykeeper server adopt --accept second`"
	f := newFleet(t)
	if out := f.mustRun("user", "disable", "--username", "bob"); strings.Contains(out, "adopt") {
		t.Errorf("a note without a server that waits:\n%s", out)
	}
	st := f.open()
	waits(t, st, "second")
	st.Close()
	stdout, stderr, err := captureStdoutStderr(t, func() error {
		app := f.app(nil)
		app.writer = nil
		root := newRootCmd(app)
		root.SetArgs([]string{"--data-dir", f.dir, "user", "rm", "--username", "alice"})
		return root.Execute()
	})
	if err != nil || strings.Count(stderr, want) != 1 || strings.Contains(stdout, "note:") {
		t.Errorf("the terminal: %v\n%s\n%s", err, stdout, stderr)
	}
	for _, failure := range []string{"", "the agent refuses"} {
		f.mu.Lock()
		f.broken["main"] = failure != ""
		f.mu.Unlock()
		service := operations.New(t.Context(), f.dir, &deskControl{dataDir: f.dir, interactive: true, template: f.app(nil)})
		plan, err := service.Plan(t.Context(), operations.Request{Action: "user.enable", Values: map[string]string{"username": "bob"}})
		if err != nil {
			t.Fatal(err)
		}
		job, err := service.Start(t.Context(), operations.Start{PlanID: plan.ID, Digest: plan.Digest, Key: operationRequestKey(), Confirmed: true})
		if err != nil {
			t.Fatal(err)
		}
		waitForJob(service, job.ID, time.Minute)
		if result, err := service.Result(job.ID); err != nil || strings.Count(result.Text, want) != 1 || (service.Failure(job.ID) == nil) != (failure == "") {
			t.Errorf("Desk, failure %q: %v, %v: %q", failure, err, service.Failure(job.ID), result.Text)
		}
		service.Close()
	}
}

func TestUpdateNamesAServerThatWaits(t *testing.T) {
	f := newUpdateFixture(t)
	waits(t, f.app.store, f.main.Name)
	const accept = "`xraykeeper server adopt --accept main`"
	for _, args := range [][]string{{"update", "--offline"}, {"--dry-run", "update", "apply", "--all"}} {
		if out, err := f.run(t, args...); err != nil || strings.Count(out, accept) != 1 {
			t.Errorf("%v: %v\n%s", args, err, out)
		}
	}
	_, stderr, err := captureStdoutStderr(t, func() error {
		root := newRootCmd(&App{ctx: t.Context(), remoteExecHook: f.app.remoteExecHook, remoteHTTPHook: f.app.remoteHTTPHook, sleepHook: f.app.sleepHook})
		root.SetArgs([]string{"--data-dir", filepath.Join(f.app.dataDir, "data"), "update", "apply", "--all"})
		return root.Execute()
	})
	if err != nil || strings.Count(stderr, accept) != 1 {
		t.Errorf("update apply: %v\n%s", err, stderr)
	}
	if out, err := f.run(t, "update", "--offline", "--json"); err != nil || !strings.Contains(out, `"waiting_servers"`) || strings.Contains(out, "note:") {
		t.Errorf("%v\n%s", err, out)
	}
	if result, err := f.desk(t, operations.Request{Action: "update.apply", Values: map[string]string{"all": "true"}}); err != nil || strings.Count(result.Text, accept) != 1 {
		t.Errorf("Desk: %v: %q", err, result.Text)
	}
	for _, srv := range []string{f.entry.Name, f.first.Name, f.second.Name} {
		waits(t, f.app.store, srv)
	}
	if _, err := f.run(t, "update", "apply", "--all"); errtext.Code(err) != "SERVER_NOT_ACCEPTED" {
		t.Errorf("only servers that wait: %v", err)
	}
}
