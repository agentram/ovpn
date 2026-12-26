package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"xraykeeper/internal/defaults"
	"xraykeeper/internal/deploy"
	"xraykeeper/internal/doctor"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/util"
	"xraykeeper/internal/version"
	"xraykeeper/internal/xraycfg"
)

// updateFixture is a deployed pool: main (alone), an entry and two pool servers behind it.
// ssh is a script that records every command; the doctor answers come from hooks.
type updateFixture struct {
	haRemovalFixture
	main *model.Server
	log  string
	fail string

	mu       sync.Mutex
	broken   map[string]bool // servers whose doctor fails after their deploy
	poolDown map[int64]bool
	exec     func(server, cmd string) (string, bool)
}

func newUpdateFixture(t *testing.T) *updateFixture {
	t.Helper()
	f := &updateFixture{haRemovalFixture: newHARemovalFixture(t), broken: map[string]bool{}, poolDown: map[int64]bool{}}
	a := f.app
	fakeRemote(t, a)
	dir := t.TempDir()
	f.log, f.fail = filepath.Join(dir, "log"), filepath.Join(dir, "fail")
	script := `#!/bin/sh
printf '%s\n' "$*" >> '` + f.log + `'
if [ -s '` + f.fail + `' ]; then case "$*" in *"$(cat '` + f.fail + `')"*) [ ! -e '` + f.fail + `.once' ] || rm '` + f.fail + `'; exit 1;; esac; fi
case "$*" in
  *"flock -n"*) printf 'XRAYKEEPER_LOCKED\n'; cat >/dev/null; exit 0;;
  */.config.json.*)
    cat > '` + f.log + `.config'
    for arg; do case "$arg" in root@*) cp '` + f.log + `.config' '` + f.log + `.config'."${arg#root@}";; esac; done
    exit 0;;
esac
exit 0
`
	for _, name := range []string{"ssh", "scp"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv(ssh.MultiplexEnv, "0")

	servers, err := a.store.ListServers(a.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range servers {
		srv := &servers[i]
		srv.Host, srv.XrayVersion = fmt.Sprintf("192.0.2.%d", srv.ID), "26.7.28"
		if err := a.store.UpdateServer(a.ctx, srv); err != nil {
			t.Fatal(err)
		}
		switch srv.Name {
		case "main":
			f.main = srv
		case f.entry.Name:
			f.entry = srv
		case f.first.Name:
			f.first = srv
		case f.second.Name:
			f.second = srv
		}
	}
	for i := range servers {
		f.markDeployed(t, &servers[i], "1.20.0")
	}
	a.remoteExecHook = f.remoteExec
	a.remoteHTTPHook = f.remoteHTTP
	a.sleepHook = func(time.Duration) {}
	old := haVerifyTimeout
	haVerifyTimeout = 0
	t.Cleanup(func() { haVerifyTimeout = old })
	return f
}

func (f *updateFixture) markDeployed(t *testing.T, srv *model.Server, core string) {
	t.Helper()
	a := f.app
	hash, err := a.store.DeploySettingsHash(a.ctx, *srv)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.RecordDeploy(a.ctx, srv.ID, hash); err != nil {
		t.Fatal(err)
	}
	if err := a.store.AddDeployRevision(a.ctx, &model.DeployRevision{ServerID: srv.ID, Revision: "r", Status: "ok", Description: "core=" + core + " commit=unknown"}); err != nil {
		t.Fatal(err)
	}
}

// deployed reports whether the script log has a compose up for the host.
func (f *updateFixture) commands(t *testing.T, srv *model.Server, part string) int {
	t.Helper()
	raw, err := os.ReadFile(f.log)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	n := 0
	for _, entry := range strings.Split(string(raw), "\n-") {
		if strings.Contains(entry, "root@"+srv.Host) && strings.Contains(entry, part) {
			n++
		}
	}
	return n
}

// config returns the Xray configuration that was written last to a server.
func (f *updateFixture) config() string {
	raw, err := os.ReadFile(f.log + ".config")
	if err != nil {
		return `{"inbounds":[{"tag":"vless-reality","settings":{"clients":[]}}]}`
	}
	return string(raw)
}

func (f *updateFixture) remoteExec(cfg ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.exec != nil {
		if out, ok := f.exec(cfg.Host, cmd); ok {
			return ssh.Result{Stdout: out}, nil
		}
	}
	raw, _ := os.ReadFile(f.log)
	replaced := false
	for _, entry := range strings.Split(string(raw), "\n-") {
		replaced = replaced || strings.Contains(entry, "root@"+cfg.Host) && strings.Contains(entry, "up -d --force-recreate")
	}
	switch {
	case cmd == deploy.OwnerCommand():
		// After an upload the server has the configuration of this workspace.
		for _, entry := range strings.Split(string(raw), "\n-") {
			if strings.Contains(entry, "root@"+cfg.Host) && strings.Contains(entry, "/opt/xraykeeper/.incoming") {
				return ssh.Result{Stdout: util.SHA256Bytes([]byte(xraycfg.NormalizeRealityKey(f.main.RealityPrivateKey))) + "\ninstalled\n"}, nil
			}
		}
		return ssh.Result{Stdout: "none\n"}, nil
	case cmd == serverSettingsCommand():
		return ssh.Result{Stdout: plainSettingsAnswer}, nil
	case cmd == serverConfigCommand():
		return ssh.Result{Stdout: f.config() + "\n" + serverConfigEnd + "\n"}, nil
	case cmd == runtimeVersionsCommand:
		image := "ghcr.io/xtls/xray-core:26.7.28"
		if replaced {
			image = defaults.DefaultXrayImage("")
		}
		return ssh.Result{Stdout: "IMAGE_xraykeeper-xray=" + image + "\nIMAGE_xraykeeper-agent=" + defaults.DefaultAgentImage + "\n"}, nil
	case strings.Contains(cmd, "ps --all --format json"):
		state := "running"
		if replaced && f.broken[cfg.Host] {
			state = "exited"
		}
		return ssh.Result{Stdout: `[{"Service":"xray","State":"` + state + `"},{"Service":"xraykeeper-agent","State":"running"},{"Service":"haproxy","State":"running"}]`}, nil
	case strings.Contains(cmd, "EXISTS_"):
		out := "BACKUP_DIR=1\n"
		for _, name := range []string{"", "/docker-compose.yml", "/.env", "/xray/config.json", "/agent/xraykeeper-agent", "/haproxy/haproxy.cfg", "/geodata/geosite.dat", "/geodata/geoip.dat"} {
			out += "EXISTS_" + sanitizeKey("/opt/xraykeeper"+name) + "=1\n"
		}
		return ssh.Result{Stdout: out}, nil
	case strings.Contains(cmd, "PROXY_SERVICE_IDENTITY"):
		return ssh.Result{Stdout: "PROXY_SERVICE_IDENTITY=1\n"}, nil
	}
	return successfulDoctorExecHook(cfg, 0, cmd)
}

func (f *updateFixture) remoteHTTP(srv model.Server, _, url string, _ any) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case strings.Contains(url, "/health"):
		return []byte(`{"ok":true,"xray_api_reachable":true,"last_collect_at":"2099-01-02T03:04:05Z"}`), nil
	case strings.Contains(url, "/ha/status"):
		var backends []string
		for _, backend := range []*model.Server{f.first, f.second} {
			backends = append(backends, fmt.Sprintf(`{"serverId":"node-%d","available":%t}`, backend.ID, !f.poolDown[backend.ID]))
		}
		return []byte(fmt.Sprintf(`{"supported":true,"state":"ok","checkedAt":%q,"backends":[%s]}`, time.Now().UTC().Format(time.RFC3339), strings.Join(backends, ","))), nil
	}
	return []byte(`{}`), nil
}

// run executes a command through the same entry point as the binary.
func (f *updateFixture) run(t *testing.T, args ...string) (string, error) {
	t.Helper()
	t.Setenv("XRAYKEEPER_LOG_LEVEL", "error")
	a := f.app
	app := &App{ctx: context.Background(), dataDir: filepath.Join(a.dataDir, "data"), remoteExecHook: a.remoteExecHook, remoteHTTPHook: a.remoteHTTPHook, sleepHook: a.sleepHook}
	root := newRootCmd(app)
	root.SilenceErrors = true
	root.SetArgs(append([]string{"--data-dir", app.dataDir}, args...))
	stdout, _, err := captureStdoutStderr(t, root.Execute)
	return stdout, err
}

func (f *updateFixture) server(t *testing.T, id int64) model.Server {
	t.Helper()
	srv, err := f.app.store.GetServerByID(f.app.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return *srv
}

func (f *updateFixture) state(t *testing.T, id int64) (deploy, core string) {
	t.Helper()
	state, err := f.app.store.ServerDeployState(f.app.ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	core, err = f.app.deployedCore(id)
	if err != nil {
		t.Fatal(err)
	}
	return state.Deploy, core
}

const upCommand = "up -d --force-recreate --remove-orphans"

func TestUpdateApplyAllUpdatesTheEntryLast(t *testing.T) {
	f := newUpdateFixture(t)
	out, err := f.run(t, "update", "apply", "--all")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	last := -1
	for _, srv := range []*model.Server{f.main, f.first, f.second, f.entry} {
		at := strings.Index(out, srv.Name+": updated\n")
		if at <= last {
			t.Fatalf("%s is not updated in its turn:\n%s", srv.Name, out)
		}
		last = at
		if got := f.server(t, srv.ID).XrayVersion; got != defaults.DefaultXrayVersion {
			t.Errorf("%s keeps Xray %s", srv.Name, got)
		}
		if deploy, core := f.state(t, srv.ID); deploy != model.DeployCurrent || core != version.Current() {
			t.Errorf("%s: deploy state %s, XrayKeeper %s", srv.Name, deploy, core)
		}
		if n := f.commands(t, srv, "snapshot /opt/xraykeeper-backups/"); n != 1 {
			t.Errorf("%s: %d backups, want 1", srv.Name, n)
		}
	}
	// The second run finds nothing to do and restarts nothing.
	if err := os.Remove(f.log); err != nil {
		t.Fatal(err)
	}
	f.exec = func(_, cmd string) (string, bool) {
		return "IMAGE_xraykeeper-xray=" + defaults.DefaultXrayImage("") + "\n", cmd == runtimeVersionsCommand
	}
	if out, err = f.run(t, "update", "apply", "--all"); err != nil || strings.Count(out, "already up to date") != 4 {
		t.Fatalf("second run: %v\n%s", err, out)
	}
	if f.commands(t, f.main, upCommand) != 0 || f.commands(t, f.main, "snapshot /opt/xraykeeper-backups/") != 0 {
		t.Fatal("an up-to-date server was changed")
	}
}

func TestUpdateRollsBackAndStopsAtTheFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*updateFixture) string
	}{
		{"a check fails after the update", func(f *updateFixture) string {
			f.broken[f.main.Host] = true
			return "Compose stack state"
		}},
		{"the services do not start", func(f *updateFixture) string {
			for name, text := range map[string]string{f.fail: upCommand, f.fail + ".once": "1"} {
				if err := os.WriteFile(name, []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			return "exit status 1"
		}},
		{"the agent refuses the users", func(f *updateFixture) string {
			// Only the deploy: the rollback uses the same command afterwards.
			f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
				if srv.ID == f.main.ID && strings.Contains(url, "/users/sync") {
					return nil, fmt.Errorf("agent is down")
				}
				return f.remoteHTTP(srv, method, url, body)
			}
			return "agent is down"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdateFixture(t)
			reason := tc.spoil(f)
			out, err := f.run(t, "update", "apply", "--all")
			if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), reason) {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if f.commands(t, f.main, "sudo tar -xzf") != 1 {
				t.Fatal("the backup was not restored")
			}
			if got := f.server(t, f.main.ID).XrayVersion; got != f.main.XrayVersion {
				t.Fatalf("saved Xray version = %s, want the previous %s", got, f.main.XrayVersion)
			}
			if deploy, core := f.state(t, f.main.ID); deploy != model.DeployCurrent || core != "1.20.0" {
				t.Fatalf("after the rollback: deploy state %s, XrayKeeper %s", deploy, core)
			}
			for _, srv := range []*model.Server{f.first, f.second, f.entry} {
				if f.commands(t, srv, upCommand) != 0 || f.server(t, srv.ID).XrayVersion != srv.XrayVersion {
					t.Fatalf("%s was changed after a failure", srv.Name)
				}
			}
		})
	}
}

func TestUpdateWithACertificateThatWasBadBefore(t *testing.T) {
	const day = 24 * time.Hour
	for name, tc := range map[string]struct {
		served  time.Duration // the end of the certificate in the memory of Xray
		updates bool
	}{
		"ended everywhere":          {-day, true},
		"Xray still has a good one": {30 * day, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpdateFixture(t)
			f.main.PrimaryProfile, f.main.EnabledProfiles = model.TransportProfileTLSSelfSNIWeb, model.TransportProfileTLSSelfSNIWeb
			if err := f.app.store.UpdateServer(f.app.ctx, f.main); err != nil {
				t.Fatal(err)
			}
			f.markDeployed(t, f.main, "1.0.0")
			encode := base64.StdEncoding.EncodeToString
			chain, served := testChain(f.main.Domain, -91*day, -day), testChain(f.main.Domain, -60*day, tc.served)
			f.exec = func(host, cmd string) (string, bool) {
				switch {
				case host != f.main.Host:
				case strings.Contains(cmd, "CERT_END"):
					return "CERT_CHAIN=" + encode(chain) + "\nCERT_SERVED=" + encode(served) + "\nCERT_END=1\n", true
				case strings.Contains(cmd, "ps --all --format json"):
					return `[{"Service":"xray","State":"running"},{"Service":"xraykeeper-agent","State":"running"},{"Service":"xraykeeper-web","State":"running"}]`, true
				}
				return "", false
			}
			out, err := f.run(t, "update", "apply", "main")
			if !tc.updates {
				if err == nil || !strings.Contains(err.Error(), "was not changed") || f.commands(t, f.main, upCommand) != 0 {
					t.Fatalf("the update cuts everyone off: %v\n%s", err, out)
				}
				return
			}
			if err != nil || !strings.Contains(out, "main: updated") || !strings.Contains(out, "warning: the certificate ended on") {
				t.Fatalf("%v\n%s", err, out)
			}
		})
	}
}

func TestUpdateLeavesTheServerAloneWhenItCannotStart(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		prepare    func(t *testing.T, f *updateFixture)
	}{
		{"image download fails", "was not changed", func(t *testing.T, f *updateFixture) {
			if err := os.WriteFile(f.fail, []byte("config --images"), 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"doctor already fails", "already has a problem", func(_ *testing.T, f *updateFixture) {
			f.exec = func(_, cmd string) (string, bool) {
				return "DF=/,100,99,1,99%\nBACKUP_DIR=1\n", strings.Contains(cmd, "df -Pk")
			}
		}},
		{"no other pool server", "disconnect its users", func(_ *testing.T, f *updateFixture) { f.poolDown[f.second.ID] = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdateFixture(t)
			tc.prepare(t, f)
			out, err := f.run(t, "update", "apply", f.first.Name)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if f.commands(t, f.first, upCommand) != 0 || f.commands(t, f.first, "sudo tar -xzf") != 0 {
				t.Fatal("the running services were touched")
			}
			if got := f.server(t, f.first.ID).XrayVersion; got != f.first.XrayVersion {
				t.Fatalf("saved Xray version changed to %s", got)
			}
			if deploy, core := f.state(t, f.first.ID); deploy != model.DeployCurrent || core != "1.20.0" {
				t.Fatalf("deploy state %s, XrayKeeper %s", deploy, core)
			}
		})
	}
}

func TestUpdateRollsBackWhenThePoolLosesTheServer(t *testing.T) {
	f := newUpdateFixture(t)
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if strings.Contains(url, "/ha/status") && f.commands(t, f.first, upCommand) > 0 {
			f.mu.Lock()
			f.poolDown[f.first.ID] = true
			f.mu.Unlock()
		}
		return f.remoteHTTP(srv, method, url, body)
	}
	_, err := f.run(t, "update", "apply", f.first.Name)
	if err == nil || !strings.Contains(err.Error(), "cannot use "+f.first.Name) || !strings.Contains(err.Error(), "rolled back") {
		t.Fatal(err)
	}
}

// An agent from before 1.13.0 answers 404; its pool cannot be checked before the update, but is after it.
func TestUpdateOfAPoolWithAnOldEntry(t *testing.T) {
	for _, healthy := range []bool{true, false} {
		f := newUpdateFixture(t)
		f.poolDown[f.first.ID], f.poolDown[f.second.ID] = !healthy, !healthy
		f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
			if strings.Contains(url, "/ha/status") && f.commands(t, f.entry, upCommand) == 0 {
				return nil, agentStatusError(srv, method, url, http.StatusNotFound, "404 page not found")
			}
			return f.remoteHTTP(srv, method, url, body)
		}
		if out, err := f.run(t, "update", "apply", f.first.Name); err != nil || !strings.Contains(out, "so the pool is not checked") {
			t.Fatalf("%v\n%s", err, out)
		}
		out, err := f.run(t, "update", "apply", f.entry.Name)
		if healthy && err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		if !healthy && (err == nil || !strings.Contains(err.Error(), "cannot use any server of its pool")) {
			t.Fatalf("err = %v\n%s", err, out)
		}
	}
}

func TestUpdateRollsBackWhenAServiceKeepsRestarting(t *testing.T) {
	f := newUpdateFixture(t)
	f.exec = func(host, cmd string) (string, bool) {
		if host != f.entry.Host || !strings.Contains(cmd, "ps --all --format json") || f.commands(t, f.entry, upCommand) == 0 {
			return "", false
		}
		return `[{"Service":"xray","State":"running"},{"Service":"xraykeeper-agent","State":"running"},{"Service":"haproxy","State":"restarting"}]`, true
	}
	if _, err := f.run(t, "update", "apply", f.entry.Name); err == nil || !strings.Contains(err.Error(), "haproxy keeps restarting") || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
}

// Ctrl-C after the restart still returns the server to the backup and leaves the others alone.
func TestUpdateInterruptedRollsBack(t *testing.T) {
	for _, busy := range []bool{false, true} {
		t.Run(fmt.Sprintf("another writer %t", busy), func(t *testing.T) { testUpdateInterrupted(t, busy) })
	}
}

func testUpdateInterrupted(t *testing.T, busy bool) {
	f := newUpdateFixture(t)
	var once sync.Once
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && strings.Contains(cmd, "ps --all --format json") && f.commands(t, f.main, upCommand) > 0 {
			once.Do(func() {
				// The signal also ends the SSH sessions, so the check fails.
				f.broken[f.main.Host] = true
				if busy {
					if err := os.WriteFile(f.fail, []byte("flock -n"), 0o600); err != nil {
						t.Error(err)
					}
				}
				self, err := os.FindProcess(os.Getpid())
				if err == nil {
					err = self.Signal(os.Interrupt)
				}
				if err != nil {
					t.Error(err)
				}
				time.Sleep(300 * time.Millisecond) // the signal arrives while the check runs
			})
		}
		return "", false
	}
	out, err := f.run(t, "update", "apply", "--all")
	if busy {
		// Never two writers at once: the operator gets the command instead.
		if err == nil || !strings.Contains(err.Error(), "another command changes this server now") || !strings.Contains(err.Error(), "xraykeeper server restore main") || f.commands(t, f.main, "sudo tar -xzf") != 0 {
			t.Fatalf("err = %v\n%s", err, out)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(out, "Stopping.") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	if got := f.server(t, f.main.ID).XrayVersion; got != f.main.XrayVersion || f.commands(t, f.main, "sudo tar -xzf") != 1 {
		t.Fatalf("the server did not return to the backup, Xray %s", got)
	}
	// The connection that held the lock ended with the interrupt.
	if n := f.commands(t, f.main, "flock -n"); n != 2 {
		t.Fatalf("the lock was taken %d times, want 2", n)
	}
	if f.commands(t, f.first, upCommand) != 0 {
		t.Fatal("the next server was updated after an interrupt")
	}
}

func TestUpdateRollbackWaitsForTheConnection(t *testing.T) {
	f := newUpdateFixture(t)
	f.broken[f.main.Host] = true
	down, waited := false, 0
	f.exec = func(host, cmd string) (string, bool) {
		if !down && host == f.main.Host && strings.Contains(cmd, "ps --all --format json") && f.commands(t, f.main, upCommand) > 0 {
			down = true
			if err := os.WriteFile(f.fail, []byte("root@"+f.main.Host), 0o600); err != nil {
				t.Error(err)
			}
		}
		return "", false
	}
	f.app.sleepHook = func(d time.Duration) {
		if d == updateReconnectDelay {
			if waited++; waited == 3 {
				_ = os.Remove(f.fail)
			}
		}
	}
	out, err := f.run(t, "update", "apply", "main")
	if err == nil || !strings.Contains(err.Error(), "was rolled back") || waited != 3 {
		t.Fatalf("waited %d times: %v\n%s", waited, err, out)
	}
}

// Desk reads JSON lines from the output of its worker, so an update must not write to it.
func TestUpdateFromDeskKeepsTheProtocolClean(t *testing.T) {
	f := newUpdateFixture(t)
	a := f.app
	template := &App{ctx: a.ctx, dataDir: filepath.Join(a.dataDir, "data"), remoteExecHook: a.remoteExecHook, remoteHTTPHook: a.remoteHTTPHook, sleepHook: a.sleepHook}
	control := &deskControl{dataDir: template.dataDir, template: template, interactive: true}
	target := operations.Target{ID: fmt.Sprintf("node-%d", f.main.ID), Name: f.main.Name}
	plan := operations.Plan{Action: "update.apply", Mutation: true, Targets: []operations.Target{target}, Request: operations.Request{Action: "update.apply", Arguments: []string{"main"}, Values: map[string]string{}}}
	var result operations.Result
	stdout, _, err := captureStdoutStderr(t, func() (err error) {
		if err = control.Backup(a.ctx, plan, target); err == nil {
			result, err = control.Apply(a.ctx, plan, target, false)
		}
		return err
	})
	if err != nil || stdout != "" {
		t.Fatalf("err = %v, output %q", err, stdout)
	}
	if !strings.Contains(result.Text, "main: updated") {
		t.Fatalf("the job result has no report: %q", result.Text)
	}
	// The worker lives for days. An archive of an earlier job is not a backup of this one.
	if err := os.Remove(f.log); err != nil {
		t.Fatal(err)
	}
	if _, err := control.Apply(a.ctx, plan, target, false); err == nil || !strings.Contains(err.Error(), "no fresh backup") {
		t.Fatalf("err = %v", err)
	}
}

func TestUpdateRefusesServersThatAreNotReady(t *testing.T) {
	f := newUpdateFixture(t)
	a := f.app
	pending := f.server(t, f.main.ID)
	pending.RealityTarget = "www.example.org:443"
	if err := a.store.UpdateServer(a.ctx, &pending); err != nil {
		t.Fatal(err)
	}
	f.markDeployed(t, f.second, "99.0.0")
	fresh := addServerBackendTestServer(t, a, "fresh", model.ServerRoleVPN, f.poolKey, "")
	for args, want := range map[string]string{
		"--all":                 "xraykeeper deploy main",
		f.second.Name:           "upgrade this CLI first",
		fresh.Name:              "not deployed yet",
		"missing":               `"missing" not found`,
		"":                      "pass --all",
		"--all " + f.first.Name: "pass --all",
	} {
		_, err := f.run(t, append([]string{"update", "apply"}, strings.Fields(args)...)...)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("update apply %s: %v, want %q", args, err, want)
		}
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatal("a refused update reached a server")
	}
}

// An entry is a REALITY client of its pool, so one that is too old goes before the pool servers.
func TestUpdateStartsWithAnEntryThatIsTooOld(t *testing.T) {
	f := newUpdateFixture(t)
	entry := f.server(t, f.entry.ID)
	entry.XrayVersion = "26.2.6"
	if err := f.app.store.UpdateServer(f.app.ctx, &entry); err != nil {
		t.Fatal(err)
	}
	f.markDeployed(t, &entry, "1.20.0")
	if _, err := f.run(t, "update", "apply", f.first.Name); err == nil || !strings.Contains(err.Error(), "xraykeeper update apply "+f.entry.Name) || f.commands(t, f.first, upCommand) != 0 {
		t.Fatalf("err = %v", err)
	}
	out, err := f.run(t, "update", "apply", "--all", "--drop-old-clients")
	if err != nil || strings.Index(out, f.entry.Name+": updated") > strings.Index(out, f.first.Name+": updated") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestDropsOldClients(t *testing.T) {
	for _, tc := range []struct {
		pin, minimum, target string
		want                 bool
	}{
		{"26.7.28", "", "26.12.22", false},     // Xray already refuses them
		{"26.7.28", "1.0.0", "26.12.22", true}, // the operator lets them in
		{"26.7.28", "26.3.27", "26.12.22", false},
		{"26.3.27", "", "26.12.22", true},      // before Xray had a default minimum
		{"26.9.9", "1.0.0", "26.12.22", false}, // they are cut off already
		{"26.3.27", "1.0.0", "26.7.28", false},
	} {
		srv := model.Server{XrayVersion: tc.pin, RealityMinClientVersion: tc.minimum}
		if got := dropsOldClients(srv, tc.target); got != tc.want {
			t.Errorf("%+v: got %t", tc, got)
		}
	}
	web := model.Server{XrayVersion: "26.3.27", PrimaryProfile: model.TransportProfileTLSSelfSNIWeb}
	if dropsOldClients(web, "26.12.22") {
		t.Error("the rule is about REALITY only")
	}
}

func TestUpdateAsksBeforeItCutsOffOldClients(t *testing.T) {
	f := newUpdateFixture(t)
	srv := f.server(t, f.main.ID)
	srv.RealityMinClientVersion = "1.0.0"
	if err := f.app.store.UpdateServer(f.app.ctx, &srv); err != nil {
		t.Fatal(err)
	}
	f.markDeployed(t, &srv, "1.20.0")
	out, err := f.run(t, "update", "--offline")
	if err != nil || !strings.Contains(out, "main: "+oldClientsNote) {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err = f.run(t, "update", "apply", "--all"); err == nil || !strings.Contains(err.Error(), "--drop-old-clients") {
		t.Fatalf("err = %v", err)
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatal("a refused update reached a server")
	}
	if out, err = f.run(t, "update", "apply", "main", "--drop-old-clients"); err != nil || !strings.Contains(out, "main: updated") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestUpdateDryRunOnlyShowsThePlan(t *testing.T) {
	f := newUpdateFixture(t)
	out, err := f.run(t, "--dry-run", "update", "apply", "--all")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"1. main: xraykeeper 1.20.0 -> " + version.Current(), "xray 26.7.28 -> " + defaults.DefaultXrayVersion, "4. " + f.entry.Name, "Nothing was changed"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if _, err := os.Stat(f.log); !os.IsNotExist(err) {
		t.Fatal("a preview changed a server")
	}
}

func TestUpdateOverview(t *testing.T) {
	f := newUpdateFixture(t)
	release := "99.1.0"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("User-Agent") != "xraykeeper" {
			t.Errorf("User-Agent = %q", r.Header.Get("User-Agent"))
		}
		fmt.Fprintf(w, `{"tag_name":%q}`, release)
	}))
	defer server.Close()
	old := latestReleaseURL
	latestReleaseURL = server.URL
	t.Cleanup(func() { latestReleaseURL = old })
	f.exec = func(host, cmd string) (string, bool) {
		if cmd != runtimeVersionsCommand || host != f.main.Host {
			return "", false
		}
		return "IMAGE_xraykeeper-xray=ghcr.io/xtls/xray-core:26.7.28\nIMAGE_xraykeeper-grafana=grafana/grafana:12.4.12\nIMAGE_other=private/app:1\nRESTART_NEEDED=1\nMPTCP=1\n", true
	}
	out, err := f.run(t, "update")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"99.1.0 is available", "26.7.28 -> " + defaults.DefaultXrayVersion, "security: main: grafana", "MPTCP is on for the public port", "main: the host waits for a restart", "xraykeeper update apply main", "xraykeeper update apply --all"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	if strings.Contains(out, "private/app") {
		t.Error("the report names a container that is not part of XrayKeeper")
	}
	release = "not a version"
	if out, err = f.run(t, "update"); err != nil || !strings.Contains(out, "could not be read from GitHub") {
		t.Fatalf("%v\n%s", err, out)
	}
	server.Close()
	out, err = f.run(t, "update", "--offline", "--json")
	var report updateReport
	if err != nil || json.Unmarshal([]byte(out), &report) != nil || len(report.Servers) != 4 || report.Servers[0].State != updateAvailable || report.LatestError != "" {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestTargetXrayVersionKeepsTheOperatorsChoice(t *testing.T) {
	for pin, want := range map[string]string{
		"26.7.28": defaults.DefaultXrayVersion, "v26.7.28": defaults.DefaultXrayVersion, "": "",
		"99.1.1": "99.1.1", "latest": "latest", "dev-abc": "dev-abc",
	} {
		if got := targetXrayVersion(pin); got != want {
			t.Errorf("targetXrayVersion(%q) = %q, want %q", pin, got, want)
		}
	}
}

// The command runs in a real shell; ss prints what it prints on a server.
func TestMPTCPCheckIgnoresTheResolverOfDocker(t *testing.T) {
	const resolver = "LISTEN 0      4096   127.0.0.11:34219 0.0.0.0:*\n"
	for listeners, want := range map[string]bool{
		"":       false,
		resolver: false,
		"LISTEN 0      4096   [::1]:34219 [::]:*\n":           false,
		"LISTEN 0      4096            *:443         *:*\n":   true,
		"LISTEN 0      4096      0.0.0.0:443   0.0.0.0:*\n":   true,
		resolver + "LISTEN 0      4096   [::]:443   [::]:*\n": true,
	} {
		dir := t.TempDir()
		for name, body := range map[string]string{
			"sudo":    `shift; exec "$@"`,
			"docker":  `if [ "$1" = inspect ]; then echo 4242; else echo IMAGE_xraykeeper-xray=example/xray:1; fi`,
			"nsenter": "cat <<'EOF'\n" + listeners + "EOF",
			"ss":      "exit 1",
		} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		cmd := exec.Command("sh", "-c", runtimeVersionsCommand)
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "IMAGE_xraykeeper-xray=example/xray:1") {
			t.Fatalf("%v\n%s", err, out)
		}
		if got := strings.Contains(string(out), "MPTCP=1"); got != want {
			t.Errorf("listeners %q: MPTCP reported %v, want %v", listeners, got, want)
		}
	}
}

func TestDoctorWarnsAboutVersionsAndRestart(t *testing.T) {
	a := newTestAppWithServer(t, false)
	for out, want := range map[string]doctor.Status{
		"IMAGE_xraykeeper-xray=" + defaults.DefaultXrayImage(""):                        doctor.StatusPass,
		"IMAGE_xraykeeper-prometheus=prom/prometheus:v3.15.0":                           doctor.StatusWarn,
		"IMAGE_xraykeeper-xray=" + defaults.DefaultXrayImage("") + "\nRESTART_NEEDED=1": doctor.StatusWarn,
		"IMAGE_xraykeeper-xray=" + defaults.DefaultXrayImage("") + "\nMPTCP=1":          doctor.StatusWarn,
	} {
		a.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) { return ssh.Result{Stdout: out}, nil }
		if got := a.checkVersions(nil, ssh.Config{}, model.Server{Name: "main"}); got.Status != want {
			t.Errorf("%s: %s (%s), want %s", out, got.Status, got.Message, want)
		}
	}
}
