package cli

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/store/local"
	"xraykeeper/internal/util"
)

// reinstalled makes a server of the fixture empty: its agent answers only after a new install.
func (f *updateFixture) reinstalled(t *testing.T, srv *model.Server) {
	t.Helper()
	f.detected(srv, func() (string, error) { return "absent\n", nil })
	next := f.app.remoteHTTPHook
	f.app.remoteHTTPHook = func(target model.Server, method, url string, payload any) ([]byte, error) {
		if target.ID == srv.ID && f.commands(t, srv, "up -d --force-recreate") == 0 {
			return nil, errors.New("connection refused")
		}
		return next(target, method, url, payload)
	}
}

// detected sets what the check for an existing install answers on a server.
func (f *updateFixture) detected(srv *model.Server, answer func() (string, error)) {
	next := f.app.remoteExecHook
	f.app.remoteExecHook = func(cfg ssh.Config, timeout time.Duration, cmd string) (ssh.Result, error) {
		if cfg.Host == srv.Host && cmd == deploy.PresenceCommand() {
			out, err := answer()
			return ssh.Result{Stdout: out}, err
		}
		if cfg.Host == srv.Host && strings.Contains(cmd, "/proc/net/tcp") {
			return ssh.Result{Stdout: preflightOutput()}, nil
		}
		return next(cfg, timeout, cmd)
	}
}

func TestInitInstallsAgainOnAReinstalledServer(t *testing.T) {
	f := newUpdateFixture(t)
	for _, srv := range []*model.Server{f.main, f.first, f.entry} {
		t.Run(srv.Name, func(t *testing.T) {
			f.reinstalled(t, srv)
			before := f.server(t, srv.ID)
			if err := f.app.materializeCanonicalUsersOnServer(before); err != nil {
				t.Fatal(err)
			}
			users, err := f.app.store.ListUsers(f.app.ctx, srv.ID)
			if err != nil {
				t.Fatal(err)
			}

			out, err := f.run(t, "deploy", srv.Name)
			if err == nil || !strings.Contains(err.Error(), "xraykeeper server init "+srv.Name) {
				t.Fatalf("deploy to an empty server: %v\n%s", err, out)
			}
			if f.commands(t, srv, "/opt/xraykeeper/.incoming") != 0 || f.server(t, srv.ID).LastDeployAt == nil {
				t.Fatal("a refused deploy changed something")
			}

			out, err = f.run(t, "server", "init", srv.Name)
			if err != nil {
				t.Fatalf("init: %v\n%s", err, out)
			}
			for _, want := range []string{"nothing of XrayKeeper is on " + srv.Name, "traffic counters of this server are lost", "deploy complete"} {
				if !strings.Contains(out, want) {
					t.Errorf("output has no %q:\n%s", want, out)
				}
			}
			after := f.server(t, srv.ID)
			if after.LastDeployAt == nil || after.RealityPrivateKey != before.RealityPrivateKey || after.RealityPublicKey != before.RealityPublicKey ||
				after.RealityShortIDs != before.RealityShortIDs || after.ProxyServiceUUID != before.ProxyServiceUUID || after.Host != before.Host {
				t.Fatal("the reinstall changed the identity of the server or did not record the deploy")
			}
			kept, err := f.app.store.ListUsers(f.app.ctx, srv.ID)
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(users, kept) {
				t.Fatalf("users changed: %+v, want %+v", kept, users)
			}
		})
	}
}

func TestInitRefusesAServerThatIsNotProvenEmpty(t *testing.T) {
	const refusal = "fetch remote quota status before rendering config"
	for _, tc := range []struct {
		name, out string
		err       error
		want      string
	}{
		{name: "agent stopped", out: "present", want: refusal},
		{name: "traces of an install", out: "partial", want: refusal},
		{name: "Docker does not answer", out: "unknown", want: refusal},
		{name: "no answer", out: "", want: refusal},
		{name: "SSH error", err: errors.New("connection timed out"), want: "check whether XrayKeeper is installed"},
		{name: "SSH error after output", out: "absent", err: errors.New("connection lost"), want: "check whether XrayKeeper is installed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdateFixture(t)
			f.detected(f.main, func() (string, error) { return tc.out, tc.err })
			f.app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
				return nil, errors.New("connection refused")
			}
			_, _, err := captureStdoutStderr(t, func() error { return f.app.initOrDeployServer(f.server(t, f.main.ID), true) })
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("init: %v, want %q", err, tc.want)
			}
			if f.commands(t, f.main, "/opt/xraykeeper/.incoming") != 0 {
				t.Fatal("a bundle was uploaded")
			}
			if f.server(t, f.main.ID).LastDeployAt == nil {
				t.Fatal("the deploy record was dropped")
			}
		})
	}
}

func TestReinstallRendersTheSameUsersAndKeys(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	if err := app.store.SetServerLastDeploy(app.ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	app.dryRun = false
	users, err := app.store.ListUsers(app.ctx, srv.ID)
	if err != nil || len(users) == 0 {
		t.Fatalf("fixture users: %v", err)
	}
	all, err := app.store.GetServerByID(app.ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	app.remoteHTTPHook = quotaStatusHook()
	want := renderFixtureConfig(t, app, *all)
	app.remoteHTTPHook = quotaStatusHook(users[0].Email)
	limited := renderFixtureConfig(t, app, *all)
	if reflect.DeepEqual(want, limited) {
		t.Fatal("a user over the limit was rendered")
	}

	// After a reinstall the agent and its counters are gone, so a block saved in the local state has
	// no traffic behind it any more: everybody starts from zero.
	users[0].QuotaBlocked = true
	if err := app.store.UpdateUser(app.ctx, &users[0]); err != nil {
		t.Fatal(err)
	}
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) { return nil, errors.New("connection refused") }
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if strings.Contains(cmd, "CERT_END") {
			return ssh.Result{Stdout: "CERT_END=1\n"}, nil
		}
		return ssh.Result{Stdout: "absent"}, nil
	}
	var out strings.Builder
	app.writer = &out
	if notEmpty, err := app.prepareReinstall(all); err != nil || notEmpty {
		t.Fatalf("notEmpty=%v err=%v", notEmpty, err)
	}
	if got := renderFixtureConfig(t, app, *all); !reflect.DeepEqual(got, want) {
		t.Fatal("the reinstalled server does not get the same users and keys")
	}
}

// An install that stops halfway leaves files behind; the next init must still work.
func TestInitCanBeRepeatedAfterAFailedReinstall(t *testing.T) {
	f := newUpdateFixture(t)
	state := "absent"
	f.reinstalled(t, f.main)
	f.detected(f.main, func() (string, error) { return state, nil })
	if err := os.WriteFile(f.fail, []byte("docker compose --env-file .env -f docker-compose.yml config -q"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "server", "init", "main"); err == nil {
		t.Fatalf("init did not fail:\n%s", out)
	}
	state = "present"
	if err := os.Remove(f.fail); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "server", "init", "main"); err != nil {
		t.Fatalf("the second init: %v\n%s", err, out)
	}
	if f.server(t, f.main.ID).LastDeployAt == nil {
		t.Fatal("the deploy was not recorded")
	}
}

func TestReinstalledDeliveryHostGetsItsSubscriptionsAgain(t *testing.T) {
	clearRenderEnv(t)
	app, srv := openUpgradeFixture(t)
	fakeRemote(t, app)
	app.dryRun = false
	writeDeliveryFixture(t, app.dataDir)
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := app.store.SetServerLastDeploy(app.ctx, srv.ID); err != nil {
		t.Fatal(err)
	}
	current, err := app.store.GetServerByID(app.ctx, srv.ID)
	if err != nil {
		t.Fatal(err)
	}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd == deploy.PresenceCommand() {
			return ssh.Result{Stdout: "absent"}, nil
		}
		if cmd == deploy.OwnerCommand() {
			return ssh.Result{Stdout: "none"}, nil
		}
		if cmd == lastChangeCommand() {
			return ssh.Result{}, nil
		}
		return ssh.Result{Stdout: "CERT_END=1\n"}, nil
	}
	copied := 0
	app.remoteFileHook = func(ssh.Config, string, string) error { copied++; return nil }
	var out strings.Builder
	app.writer = &out
	if _, _, err := captureStdoutStderr(t, func() error { return app.initOrDeployServer(*current, true) }); err != nil {
		t.Fatal(err)
	}
	if copied != 1 || !strings.Contains(out.String(), "device activations made since the last sync are lost") {
		t.Fatalf("copied %d times:\n%s", copied, out.String())
	}
}

func TestChangedHostKeyIsExplained(t *testing.T) {
	f := newUpdateFixture(t)
	// The server refuses the session, so the operation cannot take its lock.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\necho 'Host key verification failed.' >&2\nexit 255\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	f.app.remoteExecHook = nil
	out, err := f.run(t, "server", "init", "main")
	if err == nil {
		t.Fatalf("init succeeded:\n%s", out)
	}
	for _, want := range []string{"xraykeeper server inspect --host " + f.main.Host, "xraykeeper server set-ssh main --trust-fingerprint", "provider's console"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error has no %q: %v", want, err)
		}
	}
}

// A lost workspace or a second computer must not replace the keys and users of a running server.
func TestFirstInstallKeepsTheServerOfAnotherWorkspace(t *testing.T) {
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	token, err := app.agentToken()
	if err != nil {
		t.Fatal(err)
	}
	hash := func(v string) string { return util.SHA256Bytes([]byte(v)) }
	for answer, want := range map[string]string{
		"none": "", hash("priv") + "\n" + hash("x") + "\ninstalled": "", // nothing there, or our own interrupted install
		hash(token) + "\ninstalled":                      "", // the same without REALITY
		hash("other") + "\n" + hash("x") + "\ninstalled": "SERVER_IN_USE", "installed": "SERVER_IN_USE", "": "SERVER_IN_USE",
	} {
		commands := 0
		app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
			commands++
			if cmd != deploy.OwnerCommand() {
				t.Errorf("ran %q", cmd)
			}
			return ssh.Result{Stdout: answer + "\n"}, nil
		}
		if err := app.refuseOtherInstall(*srv); errtext.Code(err) != want || commands != 1 {
			t.Errorf("answer %q: %v after %d commands", answer, err, commands)
		}
		if want == "" {
			continue
		}
		for _, bootstrap := range []bool{true, false} {
			if err := app.initOrDeployServer(*srv, bootstrap); errtext.Code(err) != want {
				t.Errorf("answer %q, bootstrap %v: %v", answer, bootstrap, err)
			}
		}
	}
	app.remoteExecHook = func(ssh.Config, time.Duration, string) (ssh.Result, error) {
		return ssh.Result{}, errors.New("connection lost")
	}
	if err := app.refuseOtherInstall(*srv); err == nil {
		t.Error("went on without an answer")
	}
	now := time.Now()
	srv.LastDeployAt = &now
	if err := app.refuseOtherInstall(*srv); err != nil {
		t.Errorf("asked about a server of this workspace: %v", err)
	}
}

// After a refused install the server stays in the workspace, and user changes go to every server.
func TestUserChangeKeepsTheServerOfAnotherWorkspace(t *testing.T) {
	app := newTestAppWithServer(t, false)
	srv, err := app.store.GetServerByName(app.ctx, "main")
	if err != nil {
		t.Fatal(err)
	}
	if err := app.store.SaveUserChanges(app.ctx, local.UserChanges{Pending: []local.PendingUserChange{{ServerID: srv.ID, Username: "bob", UUID: "11111111-1111-4111-8111-111111111111", Email: "bob@global", Access: true}}}); err != nil {
		t.Fatal(err)
	}
	if pending, err := app.store.ListPendingUserChanges(app.ctx, srv.ID); err != nil || len(pending) != 1 {
		t.Fatalf("waiting changes: %v, %v", pending, err)
	}
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		if cmd != deploy.OwnerCommand() {
			t.Errorf("ran %q", cmd)
		}
		return ssh.Result{Stdout: "installed\n"}, nil
	}
	app.remoteHTTPHook = func(model.Server, string, string, any) ([]byte, error) {
		t.Error("called the agent of another workspace")
		return nil, nil
	}
	if err := app.applyPendingUsers(*srv); errtext.Code(err) != "SERVER_IN_USE" {
		t.Errorf("applied: %v", err)
	}
	if _, err := app.alignRestoredUsers(*srv); errtext.Code(err) != "SERVER_IN_USE" {
		t.Errorf("compared after a restore: %v", err)
	}
	restore := app.newServerRestoreCmd()
	restore.SetArgs([]string{"main", "--remote-path", "/opt/xraykeeper/backups/x.tgz"})
	restore.SilenceErrors, restore.SilenceUsage = true, true
	if err := restore.Execute(); errtext.Code(err) != "SERVER_IN_USE" {
		t.Errorf("restored: %v", err)
	}
	if err := app.store.AddUser(app.ctx, &model.User{ServerID: srv.ID, Username: "bob", UUID: "11111111-1111-4111-8111-111111111111", Email: "bob@global", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if err := app.resetUserQuotaOnServer(*srv, "bob"); errtext.Code(err) != "SERVER_IN_USE" {
		t.Errorf("reset the quota: %v", err)
	}
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(app.managedBundleDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := app.pushSubscriptionDelivery(); errtext.Code(err) != "SERVER_IN_USE" {
		t.Errorf("copied subscriptions: %v", err)
	}
	// Turning delivery off stays possible, or the server could not be removed from the workspace.
	if err := app.disableDelivery(*srv, false); err != nil {
		t.Errorf("disable: %v", err)
	}
	if on, err := app.store.SubscriptionDelivery(app.ctx, srv.ID); err != nil || on {
		t.Errorf("delivery is still on: %v", err)
	}
}
