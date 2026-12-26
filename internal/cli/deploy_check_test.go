package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/version"
)

// installed makes the fixture answer that XrayKeeper is installed on every server.
func (f *updateFixture) installed() *updateFixture {
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if cmd == deploy.PresenceCommand() {
			return string(deploy.PresencePresent) + "\n", true
		}
		if strings.Contains(cmd, "/proc/net/tcp") {
			return preflightOutput(), true
		}
		if next != nil {
			return next(host, cmd)
		}
		return "", false
	}
	return f
}

// failOnce makes the next command with this text fail.
func (f *updateFixture) failOnce(t *testing.T, text string) {
	t.Helper()
	for name, content := range map[string]string{f.fail: text, f.fail + ".once": "1"} {
		if err := os.WriteFile(name, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeployThatBreaksAWorkingServerIsRolledBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		spoil func(*testing.T, *updateFixture) string
	}{
		{"a check fails after the switch", func(_ *testing.T, f *updateFixture) string {
			f.broken[f.main.Host] = true
			return "Compose stack state: xray is not running"
		}},
		{"the services do not start", func(t *testing.T, f *updateFixture) string {
			f.failOnce(t, upCommand)
			return "exit status 1"
		}},
		{"the agent refuses the users", func(_ *testing.T, f *updateFixture) string {
			f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
				if srv.ID == f.main.ID && strings.Contains(url, "/users/sync") {
					return nil, errors.New("agent is down")
				}
				return f.remoteHTTP(srv, method, url, body)
			}
			return "agent is down"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdateFixture(t).installed()
			changed := f.server(t, f.main.ID)
			deployedAt := *changed.LastDeployAt
			changed.RealityTarget = "www.example.org:443"
			if err := f.app.store.UpdateServer(f.app.ctx, &changed); err != nil {
				t.Fatal(err)
			}
			reason := tc.spoil(t, f)
			out, err := f.run(t, "deploy", "main")
			if err == nil || !strings.Contains(err.Error(), "failed and was rolled back") || !strings.Contains(err.Error(), reason) || strings.Contains(out, "deploy complete") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if n := f.commands(t, f.main, "sudo tar -xzf"); n != 1 {
				t.Fatalf("the backup was restored %d times, want 1", n)
			}
			// A full disk must not stop the return, so it makes no copy of the broken state.
			if f.commands(t, f.main, "the present state could not be saved") != 0 {
				t.Fatal("the return saves the broken state first")
			}
			// The record tells the truth: the server runs the old settings, the new ones wait.
			after := f.server(t, f.main.ID)
			if after.RealityTarget != changed.RealityTarget || !after.LastDeployAt.Equal(deployedAt) {
				t.Fatalf("record after the return: target %s, deployed %s", after.RealityTarget, after.LastDeployAt)
			}
			if deploy, core := f.state(t, f.main.ID); deploy != model.DeployPending || core != "1.20.0" {
				t.Fatalf("after the return: deploy state %s, XrayKeeper %s", deploy, core)
			}
		})
	}
}

func TestDeployThatWorksIsNotRolledBack(t *testing.T) {
	f := newUpdateFixture(t).installed()
	out, err := f.run(t, "deploy", "main")
	if err != nil || !strings.Contains(out, "main: checking after the deploy") || strings.Count(out, "deploy complete") != 1 {
		t.Fatalf("%v\n%s", err, out)
	}
	if deploy, core := f.state(t, f.main.ID); deploy != model.DeployCurrent || core != version.Current() || f.commands(t, f.main, "sudo tar -xzf") != 0 {
		t.Fatalf("deploy state %s, XrayKeeper %s", deploy, core)
	}
}

func TestDeployThatStopsBeforeTheSwitchChangesNothing(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.failOnce(t, "config --images")
	_, err := f.run(t, "deploy", "main")
	if err == nil || strings.Contains(err.Error(), "rolled back") || f.commands(t, f.main, upCommand) != 0 || f.commands(t, f.main, "sudo tar -xzf") != 0 {
		t.Fatalf("err = %v", err)
	}
}

// A deploy is often the repair, so a problem from before neither stops it nor sends it back.
func TestDeployRepairsAServerWithAProblem(t *testing.T) {
	t.Run("a check failed before", func(t *testing.T) {
		f := newUpdateFixture(t)
		f.exec = func(_, cmd string) (string, bool) {
			return "DF=/,100,99,1,99%\nBACKUP_DIR=1\n", strings.Contains(cmd, "df -Pk")
		}
		out, err := f.installed().run(t, "deploy", "main")
		if err != nil || !strings.Contains(out, "already before the deploy: Disk and filesystem health") {
			t.Fatalf("%v\n%s", err, out)
		}
	})
	t.Run("the stack did not answer", func(t *testing.T) {
		f := newUpdateFixture(t).installed()
		f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
			if strings.Contains(url, "/health") {
				return nil, errors.New("connection refused")
			}
			return f.remoteHTTP(srv, method, url, body)
		}
		f.failOnce(t, upCommand)
		_, err := f.run(t, "deploy", "main")
		if err == nil || strings.Contains(err.Error(), "rolled back") || f.commands(t, f.main, "sudo tar -xzf") != 0 {
			t.Fatalf("a server that did not work was returned to that state: %v", err)
		}
		if !strings.Contains(err.Error(), "xraykeeper server restore main --remote-path "+deploy.RemoteBackupDir+"/") {
			t.Fatalf("the way back is not named: %v", err)
		}
	})
	t.Run("one answer was lost", func(t *testing.T) {
		f := newUpdateFixture(t).installed()
		var once sync.Once
		f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) (raw []byte, err error) {
			if srv.ID == f.main.ID && strings.Contains(url, "/health") {
				once.Do(func() { err = errors.New("timeout") })
			}
			if err != nil {
				return nil, err
			}
			return f.remoteHTTP(srv, method, url, body)
		}
		f.failOnce(t, upCommand)
		if _, err := f.run(t, "deploy", "main"); err == nil || !strings.Contains(err.Error(), "rolled back") || f.commands(t, f.main, "sudo tar -xzf") != 1 {
			t.Fatalf("a working server was not returned to its backup: %v", err)
		}
	})
}

// services makes a server report these service states before and after its deploy.
func (f *updateFixture) services(t *testing.T, srv *model.Server, before, after string) *updateFixture {
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host != srv.Host || !strings.Contains(cmd, "ps --all --format json") {
			if next != nil {
				return next(host, cmd)
			}
			return "", false
		}
		states := before
		if f.commands(t, srv, upCommand) > 0 {
			states = after
		}
		var list []string
		for _, item := range strings.Fields(states) {
			service, state, _ := strings.Cut(item, "=")
			list = append(list, fmt.Sprintf(`{"Service":%q,"State":%q}`, service, state))
		}
		return "[" + strings.Join(list, ",") + "]", true
	}
	return f
}

// One check covers several services, and doctor asks for what the settings saved here want.
func TestProblemFromBeforeDoesNotHideAnother(t *testing.T) {
	const works = "xray=running xraykeeper-agent=running haproxy=running"
	for _, tc := range []struct {
		name          string
		before, after string
		newProfile    bool
		failure       string // "" for a deploy that is fine
		remains       string
	}{
		{name: "another service stops", before: "xray=running xraykeeper-agent=restarting haproxy=running", after: "xray=running xraykeeper-agent=running haproxy=exited",
			failure: "haproxy is not running (exited)"},
		{name: "the same problem stays", before: "xray=running xraykeeper-agent=restarting haproxy=running", after: "xray=running xraykeeper-agent=restarting haproxy=running",
			remains: "xraykeeper-agent keeps restarting"},
		{name: "a new service does not start", before: works, after: works + " xraykeeper-web=exited", newProfile: true, failure: "xraykeeper-web is not running (exited)"},
		{name: "a new service is not there", before: works, after: works, newProfile: true, failure: "xraykeeper-web is missing"},
		{name: "a new service works", before: works, after: works + " xraykeeper-web=running", newProfile: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clearSettingVariables(t)
			f := newUpdateFixture(t)
			srv := f.entry
			if tc.newProfile {
				srv = f.main
				changed := f.server(t, srv.ID)
				changed.Domain = "example.com" // the certificate of the fixture
				changed.PrimaryProfile = model.TransportProfilePlainXHTTP
				changed.EnabledProfiles = model.TransportProfilePlainXHTTP + "," + model.TransportProfileTLSSelfSNIWeb
				if err := f.app.store.UpdateServer(f.app.ctx, &changed); err != nil {
					t.Fatal(err)
				}
			}
			out, err := f.services(t, srv, tc.before, tc.after).installed().run(t, "deploy", srv.Name)
			if tc.failure == "" {
				if err != nil || strings.Contains(out, "still not solved") != (tc.remains != "") || !strings.Contains(out, tc.remains) {
					t.Fatalf("%v\n%s", err, out)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), tc.failure) || f.commands(t, srv, "sudo tar -xzf") != 1 {
				t.Fatalf("err = %v\n%s", err, out)
			}
		})
	}
}

// The return breaks too: the operator must see both reasons and the backup.
func TestFailedReturnNamesTheBackup(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.broken[f.main.Host] = true
	if err := os.WriteFile(f.fail, []byte("sudo tar -xzf"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := f.run(t, "deploy", "main")
	if err == nil {
		t.Fatal("a failed return reported success")
	}
	for _, want := range []string{"the deploy of main failed", "xray is not running", "the return to the backup failed too", "xraykeeper server restore main --remote-path " + deploy.RemoteBackupDir + "/"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("no %q in: %v", want, err)
		}
	}
	if strings.Contains(err.Error(), "works as before") {
		t.Errorf("the error calls the server fine: %v", err)
	}
}

// restoredUsers makes the backup of main bring back alice and two people without access now.
func (f *updateFixture) restoredUsers(t *testing.T, refuse string) (calls func() []string) {
	t.Helper()
	users, err := f.app.store.ListUsers(f.app.ctx, f.main.ID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(users, func(u model.User) bool { return u.Username == "alice" })
	alice, gone, off := users[i], goneUser, offUser
	off.ServerID = f.main.ID
	if err := f.app.store.AddUser(f.app.ctx, &off); err != nil {
		t.Fatal(err)
	}
	off.Enabled = false
	if err := f.app.store.UpdateUser(f.app.ctx, &off); err != nil {
		t.Fatal(err)
	}
	client := func(u model.User) string {
		return fmt.Sprintf(`{"id":%q,"email":%q,"flow":"xtls-rprx-vision"}`, u.UUID, u.Email)
	}
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && cmd == serverConfigCommand() {
			return fmt.Sprintf(`{"policy":{"levels":{"0":{"handshake":4}}},"inbounds":[{"tag":"api"},{"tag":"vless-reality","settings":{"decryption":"none","clients":[%s,%s,%s]}}]}`, client(alice), client(gone), client(off)) + "\n" + serverConfigEnd + "\n", true
		}
		if next != nil {
			return next(host, cmd)
		}
		return "", false
	}
	var list []string
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if srv.ID == f.main.ID && f.commands(t, f.main, "sudo tar -xzf") > 0 {
			raw, err := json.Marshal(body)
			if err != nil {
				return nil, err
			}
			switch {
			case strings.Contains(url, "/users/status"):
				var status model.UserStatusResponse
				for _, u := range []model.User{alice, gone, off} {
					status.Users = append(status.Users, model.UserAccessStatus{Username: u.Username, Email: u.Email, UUID: u.UUID, Enabled: true, EffectiveEnabled: true, HasRuntimeIdentity: true})
				}
				return json.Marshal(status)
			case strings.Contains(url, "/sync"), strings.Contains(url, "/runtime/user/"):
				if refuse != "" && strings.Contains(url, "/runtime/user/") && strings.Contains(string(raw), refuse) {
					return nil, errors.New("agent refuses the change")
				}
				f.mu.Lock()
				list = append(list, url[strings.LastIndex(url, "/api")+1:]+" "+string(raw))
				f.mu.Unlock()
			}
		}
		return f.remoteHTTP(srv, method, url, body)
	}
	return func() []string { f.mu.Lock(); defer f.mu.Unlock(); return list }
}

var (
	goneUser = model.User{Username: "gone", UUID: "44444444-4444-4444-8444-444444444444", Email: "gone@example.com", Enabled: true}
	offUser  = model.User{Username: "off", UUID: "55555555-5555-4555-8555-555555555555", Email: "off@example.com", Enabled: true}
)

// The backup has the users of its time in three places. A restart of Xray or a quota record must
// not bring removed people back.
func TestReturnToABackupTakesRemovedPeopleOut(t *testing.T) {
	f := newUpdateFixture(t).installed()
	calls := f.restoredUsers(t, "")
	f.broken[f.main.Host] = true
	out, err := f.run(t, "deploy", "main")
	if err == nil || !strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "WARNING") || !strings.Contains(out, "gone@example.com") && !strings.Contains(out, "gone") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	config := f.config()
	for _, want := range []string{"alice@example.com", `"handshake": 4`, `"decryption": "none"`} {
		if !strings.Contains(config, want) {
			t.Errorf("the configuration lost %s", want)
		}
	}
	for _, u := range []model.User{goneUser, offUser} {
		if strings.Contains(config, u.UUID) {
			t.Errorf("%s gets access again when Xray restarts:\n%s", u.Username, config)
		}
		removed := false
		for _, call := range calls() {
			removed = removed || strings.Contains(call, "/runtime/user/remove") && strings.Contains(call, u.Email)
			if strings.Contains(call, "/sync") && strings.Contains(call, goneUser.UUID) {
				t.Errorf("the agent still knows a removed user: %s", call)
			}
		}
		if !removed {
			t.Errorf("%s stays in the running Xray: %v", u.Username, calls())
		}
	}
	if len(calls()) == 0 || !strings.Contains(calls()[0], "/users/sync") {
		t.Errorf("the policies must go first: %v", calls())
	}
}

// Without the configuration nobody knows the profiles of the backup, so people leave all of them.
func TestReturnWithAnUnreadableConfigurationTakesPeopleOutOfEveryProfile(t *testing.T) {
	f := newUpdateFixture(t).installed()
	calls := f.restoredUsers(t, "")
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && cmd == serverConfigCommand() {
			return "{", true
		}
		return next(host, cmd)
	}
	f.broken[f.main.Host] = true
	if out, err := f.run(t, "deploy", "main"); err == nil || !strings.Contains(err.Error(), "WARNING: people whom you removed or disabled") {
		t.Fatalf("err = %v\n%s", err, out)
	}
	for _, u := range []model.User{goneUser, offUser} {
		for _, profile := range model.SupportedTransportProfiles() {
			if !slices.ContainsFunc(calls(), func(call string) bool {
				return strings.Contains(call, "/runtime/user/remove") && strings.Contains(call, u.Email) && strings.Contains(call, `"`+profile.InboundTag+`"`)
			}) {
				t.Errorf("%s stays in %s", u.Username, profile.InboundTag)
			}
		}
	}
	if !called(calls(), "/users/sync", goneUser.Email) {
		t.Error("the agent does not keep a removed user out after a restart of Xray")
	}
}

func TestAccessThatCannotBeTakenAwayIsReported(t *testing.T) {
	f := newUpdateFixture(t).installed()
	calls := f.restoredUsers(t, goneUser.Email)
	f.broken[f.main.Host] = true
	_, err := f.run(t, "deploy", "main")
	if err == nil || !strings.Contains(err.Error(), "WARNING: people whom you removed or disabled") || !strings.Contains(err.Error(), "gone") || !strings.Contains(err.Error(), "agent refuses the change") {
		t.Fatalf("err = %v", err)
	}
	if !slices.ContainsFunc(calls(), func(call string) bool {
		return strings.Contains(call, "/runtime/user/remove") && strings.Contains(call, offUser.Email)
	}) {
		t.Fatalf("the first failure stopped the others: %v", calls())
	}

}

// Desk does not show the text of an error, so the warning must reach it with the result.
func TestDeskLearnsThatAccessIsOpen(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.restoredUsers(t, goneUser.Email)
	f.broken[f.main.Host] = true
	result, err := f.desk(t, operations.Request{Action: "deploy", Arguments: []string{"main"}})
	if err == nil || !strings.Contains(result.Text, "WARNING: people whom you removed or disabled") {
		t.Fatalf("%v: %q", err, result.Text)
	}
}

func TestDeployOfAnEntryKeepsItsPool(t *testing.T) {
	for _, tc := range []struct {
		target   func(*updateFixture) *model.Server
		rollback bool
	}{
		{func(f *updateFixture) *model.Server { return f.entry }, true},
		// The entry follows with its own deploy when a pool server gets a new key or profile.
		{func(f *updateFixture) *model.Server { return f.first }, false},
	} {
		f := newUpdateFixture(t).installed()
		srv := tc.target(f)
		f.app.remoteHTTPHook = func(from model.Server, method, url string, body any) ([]byte, error) {
			if strings.Contains(url, "/ha/status") && f.commands(t, srv, upCommand) > 0 {
				f.mu.Lock()
				f.poolDown[f.first.ID] = true
				f.mu.Unlock()
			}
			return f.remoteHTTP(from, method, url, body)
		}
		_, err := f.run(t, "deploy", srv.Name)
		if tc.rollback && (err == nil || !strings.Contains(err.Error(), "cannot use "+f.first.Name) || !strings.Contains(err.Error(), "rolled back")) || !tc.rollback && err != nil {
			t.Fatalf("%s: err = %v", srv.Name, err)
		}
	}
}

// The other commands that replace the stack take the same way back.
func TestOtherDeploysAreRolledBackToo(t *testing.T) {
	for _, tc := range []struct {
		name string
		args func(*updateFixture) []string
		srv  func(*updateFixture) *model.Server
	}{
		{"init of an installed server", func(*updateFixture) []string { return []string{"server", "init", "main"} }, func(f *updateFixture) *model.Server { return f.main }},
		{"ha-apply", func(f *updateFixture) []string { return []string{"server", "ha-apply", f.entry.Name} }, func(f *updateFixture) *model.Server { return f.first }},
		{"telegram-setup", func(*updateFixture) []string {
			return []string{"server", "monitor", "telegram-setup", "main", "--token", "1:synthetic", "--owner-user-id", "1"}
		}, func(f *updateFixture) *model.Server { return f.main }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdateFixture(t).installed()
			srv := tc.srv(f)
			f.broken[srv.Host] = true
			out, err := f.run(t, tc.args(f)...)
			if err == nil || !strings.Contains(err.Error(), "the deploy of "+srv.Name+" failed and was rolled back") {
				t.Fatalf("err = %v\n%s", err, out)
			}
			if n := f.commands(t, srv, "sudo tar -xzf"); n != 1 {
				t.Fatalf("the backup was restored %d times, want 1", n)
			}
			if srv != f.main && f.commands(t, f.entry, upCommand) != 0 {
				t.Fatal("the entry was deployed after a failed pool server")
			}
		})
	}
}

// A user change that falls back to a deploy keeps waiting when that deploy breaks the server.
func TestFallbackDeployOfAUserChangeIsRolledBack(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if srv.ID == f.main.ID && strings.Contains(url, "/runtime/user/") {
			return nil, errors.New("xray refuses the user")
		}
		return f.remoteHTTP(srv, method, url, body)
	}
	f.broken[f.main.Host] = true
	out, err := f.run(t, "user", "add", "--username", "newcomer")
	if err == nil || f.commands(t, f.main, "sudo tar -xzf") != 1 {
		t.Fatalf("the server was not returned to its backup: %v", err)
	}
	if !strings.Contains(out, "main: works again as before the deploy") {
		t.Fatalf("the operator does not see the return:\n%s", out)
	}
	pending, err := f.app.store.ListPendingUserChanges(f.app.ctx, f.main.ID)
	if err != nil || len(pending) == 0 {
		t.Fatalf("the change does not wait for the next deploy: %v, %v", pending, err)
	}
}

func TestInterruptedDeployRollsBack(t *testing.T) {
	f := newUpdateFixture(t)
	var once sync.Once
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && strings.Contains(cmd, "ps --all --format json") && f.commands(t, f.main, upCommand) > 0 {
			once.Do(func() {
				f.broken[f.main.Host] = true // the signal also ends the SSH sessions
				self, err := os.FindProcess(os.Getpid())
				if err == nil {
					err = self.Signal(os.Interrupt)
				}
				if err != nil {
					t.Error(err)
				}
				time.Sleep(300 * time.Millisecond)
			})
		}
		return "", false
	}
	out, err := f.installed().run(t, "deploy", "main")
	if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(out, "Stopping.") || f.commands(t, f.main, "sudo tar -xzf") != 1 {
		t.Fatalf("err = %v\n%s", err, out)
	}
}

// The entry of the backup routes to the servers from before, so they stay counted as routed.
func TestRollbackKeepsTheRoutesOfTheEntry(t *testing.T) {
	f := newUpdateFixture(t).installed()
	a := f.app
	before, err := a.store.ProxyRoutes(a.ctx, f.entry.ID)
	if err != nil || len(before) != 2 {
		t.Fatalf("routes before: %v, %v", before, err)
	}
	if err := a.store.DeleteProxyBackend(a.ctx, f.entry.ID, f.second.ID); err != nil {
		t.Fatal(err)
	}
	f.broken[f.entry.Host] = true
	if _, err := f.run(t, "deploy", f.entry.Name); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	after, err := a.store.ProxyRoutes(a.ctx, f.entry.ID)
	if err != nil || fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("routes %v, want %v (%v)", after, before, err)
	}
}

// deliverFromMain makes the main server deliver subscriptions.
func (f *updateFixture) deliverFromMain(t *testing.T) {
	t.Helper()
	srv := f.server(t, f.main.ID)
	srv.Domain, srv.PrimaryProfile = "vpn.example.test", model.TransportProfilePlainXHTTP
	srv.EnabledProfiles = model.TransportProfilePlainXHTTP + "," + model.TransportProfileTLSSelfSNIWeb
	if err := f.app.store.UpdateServer(f.app.ctx, &srv); err != nil {
		t.Fatal(err)
	}
	if err := f.app.store.SetSubscriptionDelivery(f.app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	writeDeliveryFixture(t, filepath.Join(f.app.dataDir, "data"))
}

// The operator asked for a user, not for sending the subscriptions of a restored workspace.
func TestFallbackDeployOfAUserChangeKeepsSubscriptionsHeld(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.deliverFromMain(t)
	if err := f.app.store.HoldDelivery(f.app.ctx); err != nil {
		t.Fatal(err)
	}
	f.app.remoteHTTPHook = func(srv model.Server, method, url string, body any) ([]byte, error) {
		if srv.ID == f.main.ID && strings.Contains(url, "/runtime/user/") {
			return nil, errors.New("xray refuses the user")
		}
		return f.remoteHTTP(srv, method, url, body)
	}
	held := func(want bool) {
		t.Helper()
		if got, err := f.app.store.DeliveryHeld(f.app.ctx); err != nil || got != want {
			t.Fatalf("held = %v, %v", got, err)
		}
	}
	out, err := f.run(t, "user", "add", "--username", "newcomer")
	if f.commands(t, f.main, upCommand) == 0 || !strings.Contains(out, "subscriptions were not copied") {
		t.Fatalf("no fallback deploy: %v\n%s", err, out)
	}
	held(true)
	// A deploy sends them. This server has no web service, so the deploy fails later.
	_, _ = f.run(t, "deploy", "main")
	held(false)
}

// A device that was activated after the backup must not need a new setup code.
func TestReturnToABackupKeepsNewActivations(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	f.deliverFromMain(t)
	claim, receipt := "dd"+testInviteHex[2:]+".claim", strings.Repeat("e", 64)
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host == f.main.Host && strings.Contains(cmd, "-name '*.claim'") {
			if f.commands(t, f.main, upCommand) > 0 && f.commands(t, f.main, "sudo tar -xzf") == 0 {
				return claim + " " + receipt + "\n", true
			}
			return "", true
		}
		return next(host, cmd)
	}
	f.failOnce(t, upCommand)
	if _, err := f.run(t, "deploy", "main"); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(f.app.dataDir, "data", "delivery", "invites", claim))
	if err != nil || string(raw) != receipt {
		t.Fatalf("the activation is lost: %q, %v", raw, err)
	}
}

func TestDeskShowsTheReturnToTheBackup(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.broken[f.main.Host] = true
	if result, err := f.desk(t, operations.Request{Action: "deploy", Arguments: []string{"main"}}); err == nil || !strings.Contains(result.Text, "main: works again as before the deploy") || strings.Contains(result.Text, "checking before") {
		t.Fatalf("%v: %q", err, result.Text)
	}
}

// A problem that comes only from the new profile must not hide that its service never works. A certificate
// that failed before the deploy must not take the deploy back.
func TestCertificateOfANewProfileIsNotAKnownProblem(t *testing.T) {
	clearSettingVariables(t)
	for tag, stays := range map[string]bool{"vless-reality": false, "hysteria2": true, "vless-tcp-tls-selfsni-web": true} {
		a := newTestAppWithNewXray(t)
		srv := profilesSavedAfterDeploy(t, a, model.TransportProfileRealityTCPVision+","+model.TransportProfileHysteria2)
		a.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
			if cmd == serverConfigCommand() {
				return ssh.Result{Stdout: `{"inbounds":[{"tag":"` + tag + `","settings":{"clients":[]}}]}` + "\n" + serverConfigEnd}, nil
			}
			return ssh.Result{Stdout: `[{"Service":"xray","State":"running"}]`}, nil
		}
		problems := map[string]string{certificateCheckName + ": no certificate": "text"}
		a.dropNewDemands(srv, problems)
		if (len(problems) == 1) != stays {
			t.Errorf("%s: %v", tag, problems)
		}
	}
}
