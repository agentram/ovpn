package cli

import (
	"bytes"
	"context"
	"database/sql"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xraykeeper/internal/backup"
	"xraykeeper/internal/operations"
)

// makeWorkspaceNewer leaves the database as a later release would after an incompatible change.
func makeWorkspaceNewer(t *testing.T, dir string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dir, "xraykeeper.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE workspace_meta SET value='9.8.7' WHERE key='min_release'; PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
}

func runWorkspaceCommand(t *testing.T, dir, input string, args ...string) (string, error) {
	t.Helper()
	cmd := NewRootCmd()
	cmd.SilenceErrors, cmd.SilenceUsage = true, true
	cmd.SetArgs(append([]string{"--data-dir", dir}, args...))
	cmd.SetIn(strings.NewReader(input))
	var out bytes.Buffer
	cmd.SetOut(&out)
	err := cmd.Execute()
	return out.String(), err
}

func TestNewerWorkspaceIsRefusedByCommandsAndTheWorker(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	dir := filepath.Join(a.dataDir, "data")
	if err := a.store.Close(); err != nil {
		t.Fatal(err)
	}
	archive, _, err := backup.LocalBackup(dir, filepath.Join(dir, "backups"), backup.ReasonManual)
	if err != nil {
		t.Fatal(err)
	}
	restored := filepath.Join(t.TempDir(), "restored")
	if err := backup.LocalRestore(restored, archive); err != nil {
		t.Fatal(err)
	}
	if _, err := runWorkspaceCommand(t, restored, "", "server", "list"); err != nil {
		t.Fatalf("a backup of this version does not open: %v", err)
	}

	makeWorkspaceNewer(t, dir)
	if archive, _, err = backup.LocalBackup(dir, filepath.Join(dir, "backups"), backup.ReasonManual); err != nil {
		t.Fatal(err)
	}
	restored = filepath.Join(t.TempDir(), "newer")
	if err := backup.LocalRestore(restored, archive); err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []string{dir, restored} {
		for _, args := range [][]string{{"server", "list"}, {"--dry-run", "server", "list"}, {"user", "disable", "--username", "alice"}} {
			_, err := runWorkspaceCommand(t, workspace, "", args...)
			if err == nil || !strings.Contains(err.Error(), "needs xraykeeper 9.8.7 or later") {
				t.Errorf("%v: %v", args, err)
			}
		}
		out, err := runWorkspaceCommand(t, workspace, `{"id":"a","method":"engine.hello","params":{"protocolVersion":1}}
{"id":"b","method":"workspace.summary","params":{}}
{"id":"c","method":"users.list","params":{}}
{"id":"d","method":"operations.plan","params":{"action":"user.disable","values":{"username":"alice"},"arguments":[]}}
`, "machine", "--stdio", "--protocol", "1")
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Count(out, `"code":"WORKSPACE_NEWER"`); got != 3 {
			t.Errorf("%d of 3 worker requests name the reason:\n%s", got, out)
		}
	}
}

func TestReviewedJobStopsWhenTheWorkspaceBecameNewer(t *testing.T) {
	a := newTestAppWithLinkedUser(t)
	dir := filepath.Join(a.dataDir, "data")
	service := operations.New(context.Background(), dir, &deskControl{dataDir: dir, template: a})
	defer service.Close()
	plan, err := service.Plan(a.ctx, operations.Request{Action: "user.disable", Values: map[string]string{"username": "alice"}})
	if err != nil {
		t.Fatal(err)
	}
	makeWorkspaceNewer(t, dir)
	job, err := service.Start(a.ctx, operations.Start{PlanID: plan.ID, Digest: plan.Digest, Key: operationRequestKey(), Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); job.FinishedAt == nil && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if job, err = service.Job(job.ID); err != nil {
			t.Fatal(err)
		}
	}
	if job.Code != "WORKSPACE_NEWER" || job.Steps[0].State != "queued" {
		t.Fatalf("job %+v", job)
	}
}
