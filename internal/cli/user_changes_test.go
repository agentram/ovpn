package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh/sshtest"
	"xraykeeper/internal/stats"
	"xraykeeper/internal/store/local"
)

// fleet runs commands through the operation coordinator against two fake servers, "main"
// (192.0.2.1) and "second" (192.0.2.2), that keep the users their agents were given.
type fleet struct {
	t       *testing.T
	dir     string
	modes   string
	servers map[string]int64

	mu     sync.Mutex
	broken map[string]bool // agents that refuse every change
	live   map[string]map[string]model.UserAccessStatus
	xray   map[string]map[string]string // email -> uuid
	calls  []string
	// keepsLimits makes the agents answer with an old traffic limit.
	keepsLimits bool
	onChange    func()
}

const (
	aliceUUID = "11111111-1111-1111-1111-111111111111"
	bobUUID   = "22222222-2222-2222-2222-222222222222"
)

func newFleet(t *testing.T) *fleet {
	t.Helper()
	clearTelegramSetupEnv(t)
	setRuntimeBinaryOverrides(t)
	sshtest.Install(t)
	real := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	f := &fleet{t: t, dir: filepath.Join(t.TempDir(), "data"), modes: t.TempDir(), servers: map[string]int64{},
		broken: map[string]bool{}, live: map[string]map[string]model.UserAccessStatus{}, xray: map[string]map[string]string{}}
	// A server can be down, or refuse the backup or the changes that follow it.
	wrapper := t.TempDir()
	script := `#!/bin/sh
last=""
for a in "$@"; do last="$a"; case "$a" in *192.0.2.1) host=main;; *192.0.2.2) host=second;; esac; done
mode=$(cat "` + f.modes + `/$host" 2>/dev/null)
case "$mode" in
  down) echo "connect to host: Connection refused" >&2; exit 255;;
  backup) case "$last" in *flock*) ;; *) echo "disk is full" >&2; exit 1;; esac;;
  apply) case "$last" in *"docker compose"*) echo "docker is not running" >&2; exit 1;; esac;;
esac
exec "` + real + `/ssh" "$@"
`
	if err := os.WriteFile(filepath.Join(wrapper, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", wrapper+string(os.PathListSeparator)+os.Getenv("PATH"))

	st := f.open()
	defer st.Close()
	for i, name := range []string{"main", "second"} {
		host := fmt.Sprintf("192.0.2.%d", i+1)
		srv := addGlobalUsersTestServer(t, st, name)
		srv.Host = host
		if err := st.UpdateServer(context.Background(), srv); err != nil {
			t.Fatal(err)
		}
		if err := st.RecordDeploy(context.Background(), srv.ID, ""); err != nil {
			t.Fatal(err)
		}
		f.servers[name] = srv.ID
		f.live[name], f.xray[name] = map[string]model.UserAccessStatus{}, map[string]string{}
		for user, id := range map[string]string{"alice": aliceUUID, "bob": bobUUID} {
			email := user + "@global"
			if err := st.AddUser(context.Background(), &model.User{ServerID: srv.ID, Username: user, UUID: id, Email: email, Enabled: true, QuotaEnabled: true}); err != nil {
				t.Fatal(err)
			}
			f.live[name][email] = model.UserAccessStatus{Window30DQuotaByte: stats.DefaultWindow30DQuotaBytes, Username: user, Email: email, UUID: id, Enabled: true, EffectiveEnabled: true, QuotaEnabled: true, HasRuntimeIdentity: true}
			f.xray[name][email] = id
		}
	}
	return f
}

func (f *fleet) app(st *local.Store) *App {
	return &App{ctx: context.Background(), dataDir: f.dir, store: st, writer: io.Discard, remoteHTTPHook: f.agent, sleepHook: func(time.Duration) {}}
}

func (f *fleet) open() *local.Store {
	f.t.Helper()
	st, err := local.Open(context.Background(), f.dir)
	if err != nil {
		f.t.Fatal(err)
	}
	return st
}

// agent answers as xraykeeper-agent does.
func (f *fleet) agent(srv model.Server, method, url string, payload any) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := "/" + strings.SplitN(strings.SplitN(url, "://", 2)[1], "/", 2)[1]
	path = strings.SplitN(path, "?", 2)[0]
	raw, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if method == "POST" {
		if f.onChange != nil {
			f.onChange()
		}
		if f.broken[srv.Name] {
			return nil, errors.New("agent refused the change")
		}
		f.calls = append(f.calls, srv.Name+" "+path)
	}
	live, xray := f.live[srv.Name], f.xray[srv.Name]
	switch path {
	case "/health":
		return []byte(`{"xray_api_reachable":true}`), nil
	case "/runtime/user/add", "/runtime/user/remove":
		var req struct{ Email, UUID string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if path == "/runtime/user/remove" {
			delete(xray, req.Email)
			return []byte(`{"ok":true}`), nil
		}
		if policy, ok := live[req.Email]; ok && !policy.EffectiveEnabled {
			return nil, errors.New("409: user is disabled")
		}
		if _, ok := xray[req.Email]; ok {
			return nil, errors.New("500: user already exists")
		}
		xray[req.Email] = req.UUID
	case "/users/sync":
		var req struct{ Users []model.UserPolicy }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		clear(live)
		for _, u := range req.Users {
			live[u.Email] = model.UserAccessStatus{Username: u.Username, Email: u.Email, UUID: u.UUID, Enabled: u.Enabled,
				ExpiryDate: model.ExpiryDateString(u.ExpiryAt), EffectiveEnabled: model.IsEffectivelyEnabled(u.Enabled, u.ExpiryAt, time.Now())}
		}
	case "/quota/sync":
		var req struct{ Users []model.QuotaUserPolicy }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		for _, u := range req.Users {
			s := live[u.Email]
			s.HasRuntimeIdentity, s.QuotaEnabled = true, u.QuotaEnabled
			s.Window30DQuotaByte = stats.DefaultWindow30DQuotaBytes
			if u.MonthlyQuotaByte != nil && !f.keepsLimits {
				s.Window30DQuotaByte = *u.MonthlyQuotaByte
			} else if f.keepsLimits {
				s.Window30DQuotaByte = 4096
			}
			live[u.Email] = s
		}
	case "/users/status":
		var status model.UserStatusResponse
		for _, u := range live {
			status.Users = append(status.Users, u)
		}
		return json.Marshal(status)
	case "/quota/status":
		return []byte(`{"users":[]}`), nil
	}
	return []byte(`{"ok":true}`), nil
}

// mode sets how a server fails: "down", "backup", "apply" or "" for a healthy one.
func (f *fleet) mode(server, mode string) {
	f.t.Helper()
	if err := os.WriteFile(filepath.Join(f.modes, server), []byte(mode), 0o600); err != nil {
		f.t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.broken[server] = mode == "apply" || mode == "down"
	f.calls = nil
}

func (f *fleet) run(args ...string) (string, error) {
	f.t.Helper()
	stdout, _, err := captureStdoutStderr(f.t, func() error {
		app := f.app(nil)
		app.writer = nil
		root := newRootCmd(app)
		root.SetArgs(append([]string{"--data-dir", f.dir}, args...))
		root.SilenceUsage, root.SilenceErrors = true, true
		return root.Execute()
	})
	return stdout, err
}

func (f *fleet) mustRun(args ...string) string {
	f.t.Helper()
	out, err := f.run(args...)
	if err != nil {
		f.t.Fatalf("xraykeeper %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

// user returns the local record on a server, nil when there is none.
func (f *fleet) user(server, name string) *model.User {
	f.t.Helper()
	st := f.open()
	defer st.Close()
	u, err := st.GetUser(context.Background(), f.servers[server], name)
	if isNotFoundErr(err) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return u
}

// waiting returns the names that wait on a server.
func (f *fleet) waiting(server string) []string {
	f.t.Helper()
	st := f.open()
	defer st.Close()
	rows, err := st.ListPendingUserChanges(context.Background(), f.servers[server])
	if err != nil {
		f.t.Fatal(err)
	}
	names := []string{}
	for _, row := range rows {
		names = append(names, row.Username)
	}
	return names
}

func (f *fleet) serves(server string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	emails := []string{}
	for email := range f.xray[server] {
		emails = append(emails, strings.TrimSuffix(email, "@global"))
	}
	sort.Strings(emails)
	return emails
}

func (f *fleet) status(server, user string) model.UserAccessStatus {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live[server][user+"@global"]
}

func wantNames(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if len(got) == 0 && len(want) == 0 {
		return
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func TestUserChangeWithOneServerDownIsFinishedByTheSameCommand(t *testing.T) {
	changes := []struct {
		name    string
		args    []string
		local   func(*model.User) bool
		applied func(f *fleet, server string) bool
	}{
		{"remove", []string{"user", "rm", "--username", "alice"},
			func(u *model.User) bool { return u == nil },
			func(f *fleet, server string) bool {
				return reflect.DeepEqual(f.serves(server), []string{"bob"}) && f.status(server, "alice").UUID == ""
			}},
		{"disable", []string{"user", "disable", "--username", "alice"},
			func(u *model.User) bool { return u != nil && !u.Enabled },
			func(f *fleet, server string) bool {
				return reflect.DeepEqual(f.serves(server), []string{"bob"}) && !f.status(server, "alice").Enabled
			}},
		{"limit", []string{"user", "quota-set", "--username", "alice", "--monthly-bytes", "4096"},
			func(u *model.User) bool { return u != nil && u.TrafficLimitByte != nil && *u.TrafficLimitByte == 4096 },
			func(f *fleet, server string) bool { return f.status(server, "alice").Window30DQuotaByte == 4096 }},
		{"end date", []string{"user", "expiry-set", "--username", "alice", "--date", "2099-01-02"},
			func(u *model.User) bool { return u != nil && model.ExpiryDateString(u.ExpiryDate) == "2099-01-02" },
			func(f *fleet, server string) bool { return f.status(server, "alice").ExpiryDate == "2099-01-02" }},
	}
	failures := []struct{ mode, reason string }{{"down", "Connection refused"}, {"backup", "disk is full"}, {"apply", "docker is not running"}}
	for _, change := range changes {
		t.Run(change.name, func(t *testing.T) {
			f := newFleet(t)
			// The first run changes main; the next ones find another reason to fail on second.
			for _, failure := range failures {
				f.mode("second", failure.mode)
				_, err := f.run(change.args...)
				if err == nil {
					t.Fatalf("%s: a partly finished change reported success", failure.mode)
				}
				for _, want := range []string{"done: main", "still waits: second", failure.reason, "xraykeeper deploy second"} {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("%s: message misses %q:\n%v", failure.mode, want, err)
					}
				}
				for server := range f.servers {
					if !change.local(f.user(server, "alice")) {
						t.Fatalf("%s: the wanted state is not saved for %s", failure.mode, server)
					}
				}
				wantNames(t, "waiting on main", f.waiting("main"))
				wantNames(t, "waiting on second", f.waiting("second"), "alice")
				if !change.applied(f, "main") || change.applied(f, "second") {
					t.Fatalf("%s: wrong servers have the change", failure.mode)
				}
			}

			// A deploy of the healthy server does not bring anything back.
			f.mustRun("deploy", "main")
			if !change.local(f.user("main", "alice")) {
				t.Fatal("deploy undid the change")
			}

			f.mode("second", "")
			f.mustRun(change.args...)
			wantNames(t, "waiting on second", f.waiting("second"))
			if !change.applied(f, "second") {
				t.Fatalf("the repeated command did not finish: serves %v, status %+v", f.serves("second"), f.status("second", "alice"))
			}
		})
	}
}

func TestDeployFinishesWaitingChangesAndOtherUsersCanChange(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	if _, err := f.run("user", "rm", "--username", "alice"); err == nil {
		t.Fatal("removal with a server down reported success")
	}
	_, err := f.run("user", "disable", "--username", "bob")
	if err == nil || !strings.Contains(err.Error(), "done: main") || !strings.Contains(err.Error(), "still waits: second") {
		t.Fatalf("another user could not be changed: %v", err)
	}
	wantNames(t, "served by main", f.serves("main"))
	wantNames(t, "waiting on second", f.waiting("second"), "alice", "bob")

	out, _ := f.run("doctor", "second")
	if !strings.Contains(out, "saved user changes wait for this server") || !strings.Contains(out, "alice, bob") {
		t.Fatalf("doctor does not warn:\n%s", out)
	}

	f.mode("second", "")
	f.mustRun("deploy", "second")
	wantNames(t, "waiting on second", f.waiting("second"))
	if f.user("second", "alice") != nil || f.status("second", "alice").UUID != "" || f.status("second", "bob").Enabled {
		t.Fatal("deploy did not apply the wanted state")
	}
}

func TestNextChangeAppliesEverythingThatWaits(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	if _, err := f.run("user", "rm", "--username", "alice"); err == nil {
		t.Fatal("removal with a server down reported success")
	}
	f.mode("second", "")
	f.mustRun("user", "quota-set", "--username", "bob", "--monthly-bytes", "4096")
	wantNames(t, "waiting on second", f.waiting("second"))
	wantNames(t, "served by second", f.serves("second"), "bob")
}

func TestQuotaResetNamesTheServersItDidNotReach(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	_, err := f.run("user", "quota-reset", "--username", "alice")
	if err == nil {
		t.Fatal("a partly finished reset reported success")
	}
	for _, want := range []string{"traffic block of user alice", "done: main", "second", "Run the same command again"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("message misses %q:\n%v", want, err)
		}
	}
	wantNames(t, "waiting on second", f.waiting("second"))
}

func TestUserAddWithOneServerDown(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	if _, err := f.run("user", "add", "--username", "carol"); err == nil || !strings.Contains(err.Error(), "xraykeeper deploy second") {
		t.Fatalf("unexpected result: %v", err)
	}
	_, err := f.run("user", "add", "--username", "carol")
	if err == nil || !strings.Contains(err.Error(), "already exists on main, second") || !strings.Contains(err.Error(), "xraykeeper deploy second") {
		t.Fatalf("the refusal does not say how to finish: %v", err)
	}
	f.mode("second", "")
	f.mustRun("deploy", "second")
	if a, b := f.user("main", "carol"), f.user("second", "carol"); a == nil || b == nil || a.UUID != b.UUID {
		t.Fatalf("carol differs between servers: %+v %+v", a, b)
	}
	wantNames(t, "waiting on second", f.waiting("second"))
}

func TestRemovedUserAddedAgainReplacesTheOldIdentity(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	_, _ = f.run("user", "rm", "--username", "alice")
	_, _ = f.run("user", "add", "--username", "alice")
	wantNames(t, "waiting on second", f.waiting("second"), "alice", "alice")
	f.mode("second", "")
	f.mustRun("user", "disable", "--username", "bob")
	wantNames(t, "served by second", f.serves("second"), "alice")
	if got, want := f.xray["second"]["alice@global"], f.user("second", "alice").UUID; got != want || got == aliceUUID {
		t.Fatalf("second serves the identity %s, want %s", got, want)
	}
	wantNames(t, "waiting on second", f.waiting("second"))
}

func TestResumeAfterACrashBetweenTheSaveAndTheFirstServer(t *testing.T) {
	f := newFleet(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	d := &deskControl{dataDir: f.dir, template: f.app(nil)}
	plan, err := d.Prepare(ctx, operations.Request{Action: "user.rm", Values: map[string]string{"username": "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	plan.ID = "plan-1"
	if err := d.BeforeApply(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if f.user("main", "alice") != nil || f.user("second", "alice") != nil {
		t.Fatal("the change is not saved for every server")
	}
	archives, _ := filepath.Glob(filepath.Join(f.dir, "backups", "*"))
	if len(archives) == 0 {
		t.Fatal("no backup of the state before the change")
	}

	// A new process continues the job.
	d = &deskControl{dataDir: f.dir, template: f.app(nil)}
	if err := d.CanResume(ctx, plan); err != nil {
		t.Fatal(err)
	}
	if err := d.BeforeApply(ctx, plan); err != nil {
		t.Fatal(err)
	}
	for _, target := range plan.Targets {
		if err := d.Backup(ctx, plan, target); err != nil {
			t.Fatal(err)
		}
		if _, err := d.Apply(ctx, plan, target, true); err != nil {
			t.Fatalf("%s: %v", target.Name, err)
		}
		wantNames(t, "served by "+target.Name, f.serves(target.Name), "bob")
		wantNames(t, "waiting on "+target.Name, f.waiting(target.Name))
	}
}

// Older versions changed the local record server by server, so a server that was down could
// keep another state than the rest.
func TestPartialStateOfAnOlderVersionIsRepaired(t *testing.T) {
	edit := func(f *fleet, change func(*local.Store, *model.User) error) {
		t.Helper()
		st := f.open()
		defer st.Close()
		u, err := st.GetUser(context.Background(), f.servers["main"], "alice")
		if err == nil {
			err = change(st, u)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Run("removed on one server", func(t *testing.T) {
		f := newFleet(t)
		edit(f, func(st *local.Store, u *model.User) error {
			return st.DeleteUser(context.Background(), u.ServerID, u.Username)
		})
		f.mustRun("user", "rm", "--username", "alice")
		for server := range f.servers {
			wantNames(t, "served by "+server, f.serves(server), "bob")
			if f.user(server, "alice") != nil {
				t.Fatalf("alice is still recorded on %s", server)
			}
		}
	})
	t.Run("disabled on one server", func(t *testing.T) {
		f := newFleet(t)
		edit(f, func(st *local.Store, u *model.User) error {
			u.Enabled = false
			return st.UpdateUser(context.Background(), u)
		})
		_, err := f.run("user", "quota-set", "--username", "bob", "--monthly-bytes", "4096")
		if err == nil || !strings.Contains(err.Error(), "alice") || err.Error() == "IDENTITY_CONFLICT" {
			t.Fatalf("the conflict does not name the user: %v", err)
		}
		f.mustRun("user", "disable", "--username", "alice")
		wantNames(t, "served by second", f.serves("second"), "bob")
	})
	t.Run("end date on one server", func(t *testing.T) {
		f := newFleet(t)
		edit(f, func(st *local.Store, u *model.User) error {
			u.ExpiryDate, _ = model.ParseExpiryDate("2098-01-01")
			return st.UpdateUser(context.Background(), u)
		})
		f.mustRun("user", "expiry-set", "--username", "alice", "--date", "2099-01-02")
		if a, b := f.status("main", "alice"), f.status("second", "alice"); a.ExpiryDate != "2099-01-02" || b.ExpiryDate != "2099-01-02" {
			t.Fatalf("end dates differ: %s %s", a.ExpiryDate, b.ExpiryDate)
		}
	})
}

func TestDeskKeepsTheConflictCodes(t *testing.T) {
	f := newFleet(t)
	d := &deskControl{dataDir: f.dir, template: f.app(nil)}
	_, err := d.Prepare(context.Background(), operations.Request{Action: "user.add", Values: map[string]string{"username": "alice"}})
	if err == nil || err.Error() != "USER_ASSIGNMENT_CONFLICT" {
		t.Fatalf("unexpected code %v", err)
	}
	_, err = d.Prepare(context.Background(), operations.Request{Action: "user.rm", Values: map[string]string{"username": "nobody"}})
	if err == nil || err.Error() != "USER_ASSIGNMENT_CONFLICT" || errorDetail(err).Error() != "user nobody does not exist" {
		t.Fatalf("unexpected error %v", err)
	}
}

func TestServerOutOfUseAndBack(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	if out := f.mustRun("server", "disable", "second"); !strings.Contains(out, "xraykeeper server cleanup second") {
		t.Fatalf("no warning about the running server:\n%s", out)
	}
	f.mustRun("user", "rm", "--username", "alice")
	f.mustRun("user", "disable", "--username", "bob")
	f.mustRun("user", "quota-set", "--username", "bob", "--monthly-bytes", "4096")
	f.mustRun("user", "add", "--username", "carol")

	f.mode("second", "")
	out := f.mustRun("server", "enable", "second")
	if !strings.Contains(out, "alice") || !strings.Contains(out, "xraykeeper deploy second") {
		t.Fatalf("unexpected output:\n%s", out)
	}
	if f.user("second", "alice") != nil || f.user("second", "bob").Enabled || limitOf(*f.user("second", "bob")) != 4096 || f.user("second", "carol") == nil {
		t.Fatal("the server did not get the current users")
	}
	wantNames(t, "waiting on second", f.waiting("second"), "alice", "bob", "carol")
	f.mustRun("deploy", "second")
	wantNames(t, "waiting on second", f.waiting("second"))
}

func TestDeployOfADisabledServerDoesNotBringUsersBack(t *testing.T) {
	f := newFleet(t)
	f.mustRun("server", "disable", "second")
	f.mustRun("user", "rm", "--username", "alice")
	f.mustRun("deploy", "second")
	if f.user("second", "alice") != nil || f.status("second", "alice").UUID != "" {
		t.Fatal("a removed user came back")
	}
}

func TestLastUserRemovedDoesNotReturnWithADisabledServer(t *testing.T) {
	f := newFleet(t)
	f.mustRun("server", "disable", "second")
	f.mustRun("user", "rm", "--username", "alice")
	f.mustRun("user", "rm", "--username", "bob")
	f.mustRun("server", "enable", "second")
	f.mustRun("deploy", "second")
	f.mustRun("deploy", "main")
	for server := range f.servers {
		if f.user(server, "alice") != nil || f.user(server, "bob") != nil || len(f.waiting(server)) != 0 {
			t.Fatalf("a removed user came back on %s", server)
		}
	}
}

func TestUsersOnlyOnADisabledServerNeedAChoice(t *testing.T) {
	prepare := func(t *testing.T) *fleet {
		f := newFleet(t)
		st := f.open()
		defer st.Close()
		if err := st.AddUser(context.Background(), &model.User{ServerID: f.servers["second"], Username: "erin", UUID: "44444444-4444-4444-4444-444444444444", Email: "erin@global", Enabled: true, QuotaEnabled: true}); err != nil {
			t.Fatal(err)
		}
		srv, err := st.GetServerByName(context.Background(), "second")
		if err != nil {
			t.Fatal(err)
		}
		srv.Enabled = false
		if err := st.UpdateServer(context.Background(), srv); err != nil {
			t.Fatal(err)
		}
		return f
	}
	f := prepare(t)
	for _, args := range [][]string{{"server", "enable", "second"}, {"--dry-run", "server", "enable", "second"}, {"deploy", "second"}, {"--dry-run", "deploy", "second"}} {
		out, err := f.run(args...)
		if err == nil || !strings.Contains(err.Error()+out, "erin") || !strings.Contains(err.Error()+out, "--extra-users") {
			t.Fatalf("%v did not ask about erin: %v\n%s", args, err, out)
		}
		if f.user("second", "erin") == nil {
			t.Fatalf("%v deleted erin", args)
		}
	}
	st := f.open()
	srv, err := st.GetServerByName(context.Background(), "second")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.app(st).initOrDeployServer(*srv, true); err == nil || !strings.Contains(err.Error(), "erin") {
		t.Fatalf("init did not ask about erin: %v", err)
	}
	st.Close()
	f.mustRun("server", "enable", "second", "--extra-users", "keep")
	f.mustRun("deploy", "main")
	if f.user("second", "erin") == nil || f.user("main", "erin") == nil {
		t.Fatal("erin was not kept")
	}
	f = prepare(t)
	if out := f.mustRun("server", "enable", "second", "--extra-users", "remove"); !strings.Contains(out, "erin") {
		t.Fatalf("the removed user is not named:\n%s", out)
	}
	if f.user("second", "erin") != nil {
		t.Fatal("erin was not removed")
	}
}

func TestDeployNamesUsersItBringsFromAnotherServer(t *testing.T) {
	f := newFleet(t)
	st := f.open()
	// Version 1.23.0 removed alice from main while second was down.
	if err := st.DeleteUser(context.Background(), f.servers["main"], "alice"); err != nil {
		t.Fatal(err)
	}
	check, differ := f.app(st).checkUserLists()
	st.Close()
	if !differ || !strings.Contains(strings.Join(check.Details, "\n"), "alice: only on second") {
		t.Fatalf("doctor does not name alice: %+v", check)
	}
	if out := f.mustRun("deploy", "main"); !strings.Contains(out, "users added to main") || !strings.Contains(out, "alice") {
		t.Fatalf("the deploy does not name alice:\n%s", out)
	}
}

func TestUserChangeKeepsOneWorkspaceArchive(t *testing.T) {
	f := newFleet(t)
	f.mustRun("user", "disable", "--username", "bob")
	archives, err := filepath.Glob(filepath.Join(f.dir, "backups", "*.tgz"))
	if err != nil || len(archives) != 1 {
		t.Fatalf("one change made %d workspace archives: %v", len(archives), err)
	}
}

func TestDifferentIDsAreNotPrinted(t *testing.T) {
	f := newFleet(t)
	st := f.open()
	u, err := st.GetUser(context.Background(), f.servers["second"], "alice")
	if err != nil {
		t.Fatal(err)
	}
	u.UUID = "44444444-4444-4444-4444-444444444444"
	if err := st.UpdateUser(context.Background(), u); err != nil {
		t.Fatal(err)
	}
	st.Close()
	_, err = f.run("user", "disable", "--username", "bob")
	if err == nil || !strings.Contains(err.Error(), "alice") || strings.Contains(err.Error(), "44444444") || strings.Contains(err.Error(), aliceUUID) {
		t.Fatalf("unexpected conflict text: %v", err)
	}
}

// An older XrayKeeper Desk adds a user again without recording that the server still has the old one.
func TestRemovalPutsBackANewUserWithTheSameNameAndEmail(t *testing.T) {
	f := newFleet(t)
	f.mode("second", "down")
	if _, err := f.run("user", "rm", "--username", "alice"); err == nil {
		t.Fatal("the change did not report the server that is down")
	}
	const newUUID = "44444444-4444-4444-4444-444444444444"
	st := f.open()
	if err := st.AddUser(context.Background(), &model.User{ServerID: f.servers["second"], Username: "alice", UUID: newUUID, Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := st.AddUser(context.Background(), &model.User{ServerID: f.servers["main"], Username: "alice", UUID: newUUID, Email: "alice@global", Enabled: true, QuotaEnabled: true}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	f.mode("second", "")
	f.mu.Lock()
	f.xray["second"]["alice@global"] = newUUID
	f.mu.Unlock()
	f.mustRun("user", "disable", "--username", "bob")
	if got := f.xray["second"]["alice@global"]; got != newUUID {
		t.Fatalf("the new alice is not served, got %q", got)
	}
}

func TestOldJobDoesNotUndoALaterChange(t *testing.T) {
	f := newFleet(t)
	f.mustRun("user", "disable", "--username", "alice")
	f.mode("second", "down")
	if _, err := f.run("user", "enable", "--username", "alice"); err == nil {
		t.Fatal("the change did not report the server that is down")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	service := operations.New(ctx, f.dir, &deskControl{dataDir: f.dir, template: f.app(nil)})
	defer service.Close()
	jobs, err := service.List()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(jobs, func(j operations.Job) bool { return j.State != "succeeded" })
	if i < 0 {
		t.Fatal("no unfinished job")
	}
	f.mode("second", "")
	f.mustRun("user", "disable", "--username", "alice")
	if _, err := service.Resume(jobs[i].ID); err == nil {
		for {
			job, err := service.Job(jobs[i].ID)
			if err != nil {
				t.Fatal(err)
			}
			if job.State == "succeeded" {
				t.Fatal("the old job finished")
			}
			if job.State != "queued" && job.State != "running" {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	for server := range f.servers {
		if f.user(server, "alice").Enabled || slices.Contains(f.serves(server), "alice") {
			t.Fatalf("alice has access again on %s", server)
		}
	}
}

func TestStoppedCommandSaysThatTheChangeIsSaved(t *testing.T) {
	f := newFleet(t)
	var once sync.Once
	f.onChange = func() {
		once.Do(func() {
			self, err := os.FindProcess(os.Getpid())
			if err == nil {
				err = self.Signal(os.Interrupt)
			}
			if err != nil {
				t.Error(err)
			}
			time.Sleep(300 * time.Millisecond) // the signal arrives while the server is changed
		})
	}
	_, err := f.run("user", "rm", "--username", "alice")
	if err == nil || !strings.Contains(err.Error(), "is saved and waits on") || !strings.Contains(err.Error(), "xraykeeper deploy second") {
		t.Fatalf("unexpected result: %v", err)
	}
	f.mustRun("user", "rm", "--username", "alice")
	for server := range f.servers {
		wantNames(t, "served by "+server, f.serves(server), "bob")
	}
}

func TestClearedLimitIsVerified(t *testing.T) {
	f := newFleet(t)
	f.mustRun("user", "quota-set", "--username", "bob", "--monthly-bytes", "4096")
	f.keepsLimits = true
	if _, err := f.run("user", "quota-set", "--username", "bob", "--monthly-bytes", "0"); err == nil {
		t.Fatal("a server that keeps the old limit was reported as done")
	}
	f.keepsLimits = false
	f.mustRun("user", "quota-set", "--username", "bob", "--monthly-bytes", "0")
}

// The process can stop after the change is saved and before the job records that.
func TestJobInterruptedAfterTheSaveDoesNotUndoALaterChange(t *testing.T) {
	f := newFleet(t)
	f.mustRun("user", "disable", "--username", "alice")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	d := &deskControl{dataDir: f.dir, template: f.app(nil)}
	plan, err := d.Prepare(ctx, operations.Request{Action: "user.enable", Values: map[string]string{"username": "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	plan.ID = "plan-1"
	if plan.Revision, err = d.Revision(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.BeforeApply(ctx, plan); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1100 * time.Millisecond) // records keep the time of a change in seconds
	f.mustRun("user", "disable", "--username", "alice")

	d = &deskControl{dataDir: f.dir, template: f.app(nil)}
	if err := d.CanResume(ctx, plan); err == nil {
		err = d.BeforeApply(ctx, plan)
		if !errors.Is(err, operations.ErrStale) {
			t.Fatalf("the old change was saved again: %v", err)
		}
	}
	if f.user("main", "alice").Enabled || f.user("second", "alice").Enabled {
		t.Fatal("alice has access again")
	}
}

func TestServerDisableRefusesAPoolBackend(t *testing.T) {
	f := newFleet(t)
	st := f.open()
	entry := addGlobalUsersTestServer(t, st, "entry")
	entry.Role, entry.Enabled = model.ServerRoleProxy, false
	if err := st.UpdateServer(context.Background(), entry); err != nil {
		t.Fatal(err)
	}
	if err := st.AddProxyBackend(context.Background(), &model.ProxyBackend{ProxyServerID: entry.ID, BackendServerID: f.servers["second"], Enabled: true}); err != nil {
		t.Fatal(err)
	}
	st.Close()
	if _, err := f.run("server", "disable", "second"); err == nil || !strings.Contains(err.Error(), "entry") {
		t.Fatalf("disabled a pool backend: %v", err)
	}
}

func TestRestoreOfAnOldBackupTakesRemovedUsersAwayAgain(t *testing.T) {
	f := newFleet(t)
	f.mustRun("user", "rm", "--username", "alice")
	// The backup of the server still has alice, in its configuration and its policies.
	old := newFleet(t)
	f.mu.Lock()
	f.live["second"], f.xray["second"] = old.live["second"], old.xray["second"]
	service := f.live["second"]["bob@global"]
	service.Username, service.Email, service.UUID = "pool", proxyServiceEmail(), "33333333-3333-3333-3333-333333333333"
	f.live["second"][service.Email], f.xray["second"][service.Email] = service, service.UUID
	f.mu.Unlock()

	app := f.app(f.open())
	defer app.store.Close()
	app.operationTarget = f.servers["second"]
	if text := app.compareRestoredUsers(); !strings.Contains(text, "alice") || strings.Contains(text, "bob") {
		t.Fatalf("unexpected report %q", text)
	}
	if got := f.serves("second"); reflect.DeepEqual(got, []string{"alice", "bob"}) || len(got) != 2 {
		t.Fatalf("second serves %v", got)
	}
	wantNames(t, "waiting on second", f.waiting("second"), "alice")
}

func TestCleanupAndInitTakeTheServerBackIntoUse(t *testing.T) {
	f := newFleet(t)
	st := f.open()
	srv, err := st.GetServerByName(context.Background(), "second")
	if err != nil {
		t.Fatal(err)
	}
	app := f.app(st)
	if err := app.finalizeCleanupLocalState(srv, false); err != nil {
		t.Fatal(err)
	}
	st.Close()
	f.mustRun("user", "rm", "--username", "alice")
	st = f.open()
	defer st.Close()
	app = f.app(st)
	// Nothing answers for the agent before the installation.
	app.remoteHTTPHook = func(srv model.Server, method, url string, payload any) ([]byte, error) {
		if strings.Contains(url, "/quota/status") {
			return nil, errors.New("connection refused")
		}
		return f.agent(srv, method, url, payload)
	}
	if srv, err = st.GetServerByName(context.Background(), "second"); err != nil || srv.Enabled {
		t.Fatalf("cleanup left the server in use: %v", err)
	}
	if err := app.initOrDeployServer(*srv, true); err != nil {
		t.Fatal(err)
	}
	if srv, err = st.GetServerByName(context.Background(), "second"); err != nil || !srv.Enabled {
		t.Fatalf("init left the server out of use: %v", err)
	}
	if _, err := st.GetUser(context.Background(), srv.ID, "alice"); !isNotFoundErr(err) {
		t.Fatalf("a removed user came back: %v", err)
	}
}
