package cli

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/deploy"
	"xraykeeper/internal/errtext"
	"xraykeeper/internal/model"
	"xraykeeper/internal/ssh"
	"xraykeeper/internal/util"
	"xraykeeper/internal/xraycfg"
)

const otherChange = "changefromanothercomputer 2026-01-02T03:04:05Z\n"

// lastChange makes the server name this change as its last one, as the server of this workspace.
func (f *updateFixture) lastChange(srv *model.Server, change *string) {
	next := f.exec
	f.exec = func(host, cmd string) (string, bool) {
		if host == srv.Host {
			switch {
			case cmd == lastChangeCommand():
				return *change, true
			case strings.Contains(cmd, deploy.RemoteChangeFile+".new"):
				*change = changeIn(cmd)
				return "", true
			case cmd == deploy.OwnerCommand():
				return util.SHA256Bytes([]byte(xraycfg.NormalizeRealityKey(srv.RealityPrivateKey))) + "\ninstalled\n", true
			}
		}
		if next != nil {
			return next(host, cmd)
		}
		return "", false
	}
}

func changeIn(cmd string) string {
	_, rest, _ := strings.Cut(cmd, `printf '%s\n' '`)
	change, _, _ := strings.Cut(rest, "'")
	return change
}

func TestOutdatedWorkspaceIsRefused(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	change := otherChange
	f.lastChange(f.main, &change)
	for _, args := range [][]string{
		{"deploy", "main"}, {"update", "apply", "main"}, {"server", "init", "main"}, {"server", "restore", "main", "--remote-path", "/opt/xraykeeper-backups/main-1.tgz"},
		{"server", "monitor", "telegram-setup", "main", "--token", "1:synthetic", "--owner-user-id", "7"},
		{"user", "add", "--username", "newcomer"},
	} {
		_, err := f.run(t, args...)
		if errtext.Code(err) != stateOutdated {
			t.Fatalf("%v: err = %v", args, err)
		}
		if text := errtext.Format(err); !strings.Contains(text, "server take-over <server>") || !strings.Contains(text, "2026-01-02 03:04 UTC") {
			t.Fatalf("%v: %s", args, text)
		}
	}
	for _, part := range []string{"/opt/xraykeeper/.incoming", "snapshot ", "docker compose"} {
		if f.commands(t, f.main, part) != 0 {
			t.Fatalf("a refused change ran %q on the server", part)
		}
	}
	// A refused user change is not saved for the other servers either.
	if _, err := f.app.store.GetUser(f.app.ctx, f.first.ID, "newcomer"); !isNotFoundErr(err) {
		t.Fatalf("the user was saved: %v", err)
	}
	if change != otherChange {
		t.Fatalf("the record of the server was replaced: %q", change)
	}
	// Other servers and operations that do not send the state go on.
	for _, args := range [][]string{{"deploy", "relay-a"}, {"server", "backup", "main"}, {"restart", "main"}} {
		if out, err := f.run(t, args...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
	}
	if out, err := f.run(t, "--dry-run", "deploy", "main"); err != nil || !strings.Contains(out, "the deploy will stop") {
		t.Fatalf("%v\n%s", err, out)
	}

	// Going on from here is an explicit choice.
	if out, err := f.run(t, "server", "take-over", "main"); err != nil || !strings.Contains(out, "--confirm main") || !strings.Contains(out, "users") {
		t.Fatalf("%v\n%s", err, out)
	}
	if _, err := f.run(t, "server", "take-over", "main", "--confirm", "relay-a"); err == nil {
		t.Fatal("the name of another server confirmed the choice")
	}
	if _, err := f.run(t, "deploy", "main"); errtext.Code(err) != stateOutdated {
		t.Fatalf("err = %v", err)
	}
	if out, err := f.run(t, "server", "take-over", "main", "--confirm", "main"); err != nil || !strings.Contains(out, "next deploy or user change replaces") {
		t.Fatalf("%v\n%s", err, out)
	}
	if change != otherChange {
		t.Fatal("take-over changed the server")
	}
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := f.run(t, "server", "take-over", "main"); err != nil || !strings.Contains(out, "already") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestOutdatedEntryStopsThePoolBeforeTheFirstServer(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	change := otherChange
	f.lastChange(f.entry, &change)
	if _, err := f.run(t, "server", "ha-apply", f.entry.Name); errtext.Code(err) != stateOutdated {
		t.Fatalf("err = %v", err)
	}
	for _, srv := range []*model.Server{f.first, f.second, f.entry} {
		if f.commands(t, srv, "/opt/xraykeeper/.incoming") != 0 {
			t.Fatalf("%s was changed", srv.Name)
		}
	}
}

func TestOwnChangesAreAccepted(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	change := ""
	f.lastChange(f.main, &change)
	// The agent of the fixture confirms no user, so the command ends with an error after the change.
	_, _ = f.run(t, "user", "add", "--username", "newcomer")
	first := change
	if first == "" {
		t.Fatal("a user change left no record on the server")
	}
	if out, err := f.run(t, "deploy", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	a := f.app
	srv := f.server(t, f.main.ID)
	// A deploy carries its record in the uploaded files.
	bundle := &deploy.Bundle{Dir: t.TempDir()}
	if err := a.markBundle(bundle); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(bundle.Dir, "last-change"))
	if err != nil || string(raw) == first {
		t.Fatalf("%q, %v", raw, err)
	}
	change = string(raw)
	if err := a.refuseOutdated(srv); err != nil {
		t.Fatal(err)
	}
	// The connection is lost while the record is written: the server may have it or not.
	next := a.remoteExecHook
	a.remoteExecHook = func(cfg ssh.Config, timeout time.Duration, cmd string) (ssh.Result, error) {
		res, err := next(cfg, timeout, cmd)
		if strings.Contains(cmd, deploy.RemoteChangeFile+".new") {
			err = errors.New("connection lost")
		}
		return res, err
	}
	before := change
	if err := a.markChange(srv); err == nil || change == before {
		t.Fatalf("err = %v, change = %q", err, change)
	}
	if err := a.refuseOutdated(srv); err != nil {
		t.Fatalf("an interrupted change locks its own workspace out: %v", err)
	}
	// A return to an earlier backup brings an earlier record back.
	change = first
	if err := a.refuseOutdated(srv); err != nil {
		t.Fatal(err)
	}
}

// A server that answers, but not with its last change, is not busy.
func TestUnreadableLastChangeHasItsOwnReason(t *testing.T) {
	clearSettingVariables(t)
	f := newUpdateFixture(t).installed()
	next := f.app.remoteExecHook
	f.app.remoteExecHook = func(cfg ssh.Config, d time.Duration, cmd string) (ssh.Result, error) {
		if cmd == lastChangeCommand() {
			return ssh.Result{}, errors.New("sudo: a password is required")
		}
		return next(cfg, d, cmd)
	}
	_, err := f.run(t, "deploy", "main")
	if text := errtext.Format(err); errtext.Code(err) != changeUnreadable || !strings.Contains(text, "xraykeeper doctor <server>") {
		t.Fatalf("err = %v\n%s", err, text)
	}
	if f.commands(t, f.main, "/opt/xraykeeper/.incoming") != 0 {
		t.Fatal("the deploy went on")
	}
}

func TestServerOfAnotherWorkspaceIsNotCalledOutdated(t *testing.T) {
	f := newUpdateFixture(t).installed()
	f.exec = func(_, cmd string) (string, bool) {
		switch cmd {
		case lastChangeCommand():
			return otherChange, true
		case deploy.OwnerCommand():
			return "somebody else\ninstalled\n", true
		}
		return "", false
	}
	if err := f.app.refuseOutdated(*f.main); errtext.Code(err) != "SERVER_IN_USE" {
		t.Fatalf("err = %v", err)
	}
}

func TestOutdatedWorkspaceDoesNotReplaceSubscriptions(t *testing.T) {
	app, srv := openUpgradeFixture(t)
	app.dryRun = false
	writeDeliveryFixture(t, app.dataDir)
	if err := app.store.SetSubscriptionDelivery(app.ctx, srv.ID, true); err != nil {
		t.Fatal(err)
	}
	change := otherChange
	app.remoteExecHook = func(_ ssh.Config, _ time.Duration, cmd string) (ssh.Result, error) {
		switch {
		case cmd == lastChangeCommand():
			return ssh.Result{Stdout: change}, nil
		case strings.Contains(cmd, deploy.RemoteChangeFile+".new"):
			change = changeIn(cmd)
		case cmd == deploy.OwnerCommand():
			return ssh.Result{Stdout: util.SHA256Bytes([]byte(xraycfg.NormalizeRealityKey(srv.RealityPrivateKey))) + "\ninstalled\n"}, nil
		}
		return ssh.Result{}, nil
	}
	copied := 0
	app.remoteFileHook = func(ssh.Config, string, string) error { copied++; return nil }
	if err := app.pushSubscriptionDelivery(); errtext.Code(err) != stateOutdated || copied != 0 || !app.deliveryPending() {
		t.Fatalf("err = %v, copied %d times", err, copied)
	}
	if err := app.disableDelivery(srv, false); errtext.Code(err) != stateOutdated {
		t.Fatalf("err = %v", err)
	}
	change = ""
	if err := app.pushSubscriptionDelivery(); err != nil || copied != 1 || change == "" {
		t.Fatalf("err = %v, copied %d times, change %q", err, copied, change)
	}
	if err := app.refuseOutdated(srv); err != nil {
		t.Fatal(err)
	}
}

// The commands run in a real shell.
func TestChangeRecordOnTheServer(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "xraykeeper")
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nshift; exec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	run := func(cmd string) string {
		t.Helper()
		c := exec.Command("sh", "-c", strings.ReplaceAll(cmd, deploy.RemoteDir, root))
		c.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := c.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		return string(out)
	}
	run(writeChangeCommand("first now"))
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("an empty host does not stay empty: %v", err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if out := run(lastChangeCommand()); out != "" {
		t.Fatalf("a server without a record names %q", out)
	}
	if err := os.WriteFile(filepath.Join(root, "docker-compose.yml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run(writeChangeCommand("first now"))
	run(writeChangeCommand("second now"))
	if out := run(lastChangeCommand()); out != "second now\n" {
		t.Fatalf("got %q", out)
	}
	if err := os.WriteFile(filepath.Join(dir, "sudo"), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", strings.ReplaceAll(lastChangeCommand(), deploy.RemoteDir, root))
	c.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := c.Output(); err == nil {
		t.Fatalf("a refused sudo looks like a server without a record: %q", out)
	}
}
