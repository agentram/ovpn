package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/model"
	"xraykeeper/internal/operations"
)

func TestBackupBeforeAnUpdateOutlivesUserChanges(t *testing.T) {
	f := newUpdateFixture(t)
	// The clock was ahead when this backup was made. It is not the backup of the update.
	ahead := &model.BackupRecord{ServerID: f.main.ID, Type: "server", Path: "/missing.tgz", CreatedAt: time.Now().Add(time.Hour), RemotePath: "/opt/xraykeeper-backups/main-ahead.tgz"}
	if err := f.app.store.AddBackupRecord(f.app.ctx, ahead); err != nil {
		t.Fatal(err)
	}
	if out, err := f.run(t, "update", "apply", "main"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if n := f.commands(t, f.main, "snapshot /opt/xraykeeper-backups/update.main-"); n != 1 {
		t.Fatalf("%d remote backups name the update, want 1", n)
	}
	// The step that a user change takes before it touches a server.
	d := &deskControl{dataDir: filepath.Join(f.app.dataDir, "data"), template: f.app}
	target := operations.Target{ID: fmt.Sprintf("node-%d", f.main.ID), Name: f.main.Name}
	for range 9 {
		if err := d.Backup(f.app.ctx, operations.Plan{Action: "user.disable", Mutation: true}, target); err != nil {
			t.Fatal(err)
		}
	}
	if n := f.commands(t, f.main, "snapshot /opt/xraykeeper-backups/user.main-"); n != 9 {
		t.Fatalf("%d remote backups name the user change, want 9", n)
	}
	archives, err := backup.ListLocal(filepath.Join(f.app.dataDir, "data", "backups"))
	if err != nil {
		t.Fatal(err)
	}
	count := map[backup.Reason]int{}
	for _, archive := range archives {
		count[archive.Reason]++
	}
	if count[backup.ReasonUpdate] != 1 || count[backup.ReasonUser] != 7 || len(archives) != 8 {
		t.Fatalf("kept %v", count)
	}
}

func TestBackupReasonOfEveryChange(t *testing.T) {
	want := map[string]backup.Reason{
		"update.apply": backup.ReasonUpdate, "deploy": backup.ReasonDeploy, "server.init": backup.ReasonDeploy, "server.ha-apply": backup.ReasonDeploy,
		"server.restore": backup.ReasonRestore, "server.backup": backup.ReasonManual, "restart": backup.ReasonService,
		"server.add": backup.ReasonServer, "server.cleanup": backup.ReasonServer, "server.set-country": backup.ReasonServer,
		"user.reconcile": backup.ReasonUser, createSubscription: backup.ReasonUser, disableSubscription: backup.ReasonUser,
	}
	for _, action := range commandCatalog(NewRootCmd()) {
		if !action.Mutation {
			continue
		}
		got := backupReason(action.ID)
		if userGlobalMutation(action.ID) && got != backup.ReasonUser {
			t.Errorf("%s: %q", action.ID, got)
		}
		if reason, ok := want[action.ID]; ok && got != reason {
			t.Errorf("%s: %q, want %q", action.ID, got, reason)
		}
		delete(want, action.ID)
	}
	if len(want) != 0 {
		t.Errorf("unknown actions %v", want)
	}
}

func TestServerBackupListShowsReasons(t *testing.T) {
	a := newTestAppWithServer(t, false)
	a.dataDir = t.TempDir()
	dir := filepath.Join(a.dataDir, "backups")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"xraykeeper-local-20260601T000001.tgz", "xraykeeper-user-20260602T000001.000000000.tgz"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bin := t.TempDir()
	script := `#!/bin/sh
[ ! -e '` + bin + `/down' ] || exit 255
printf 'NOW 1781524800\nARCHIVE 1781500000.1 2048 /opt/xraykeeper-backups/update.main-20260615T050640.000000001.tgz\nARCHIVE 1781400000.1 2048 /opt/xraykeeper-backups/main-20260614T012000.tgz\n'
`
	if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	list := func() (string, error) {
		stdout, _, err := captureStdoutStderr(t, func() error {
			cmd := a.serverCmd()
			cmd.SilenceErrors, cmd.SilenceUsage = true, true
			cmd.SetArgs([]string{"backup", "list", "main"})
			return cmd.Execute()
		})
		return stdout, err
	}
	out, err := list()
	if err != nil {
		t.Fatal(err)
	}
	for archive, reason := range map[string]string{
		"/opt/xraykeeper-backups/update.main-20260615T050640.000000001.tgz": "before update",
		"/opt/xraykeeper-backups/main-20260614T012000.tgz":                  "not recorded",
		filepath.Join(dir, "xraykeeper-local-20260601T000001.tgz"):          "not recorded",
		filepath.Join(dir, "xraykeeper-user-20260602T000001.000000000.tgz"): "user change",
	} {
		found := false
		for _, line := range strings.Split(out, "\n") {
			found = found || strings.Contains(line, " "+archive+" ") && strings.Contains(line, " "+reason+" ")
		}
		if !found {
			t.Errorf("no line with %s and %q:\n%s", archive, reason, out)
		}
	}
	// A server that does not answer: the backups of the workspace are still listed.
	if err := os.WriteFile(filepath.Join(bin, "down"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if out, err = list(); err == nil || !strings.Contains(out, "xraykeeper-user-") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestBackupOfAServerNamedList(t *testing.T) {
	cmd := (&App{}).serverCmd()
	for args, want := range map[string]string{"backup main": "backup", "backup list main": "list", "backup -- list": "backup"} {
		found, _, err := cmd.Find(strings.Fields(args))
		if err != nil || found.Name() != want {
			t.Errorf("%s runs %s, %v", args, fmt.Sprint(found.Name()), err)
		}
	}
}
