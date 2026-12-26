package operations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

type testBackend struct {
	mu       sync.Mutex
	revision string
	calls    map[string]int
	fail     string
	block    chan struct{}
	entered  chan struct{}
}

func (b *testBackend) Catalog() []Action { return []Action{{ID: "user.add", Mutation: true}} }
func (b *testBackend) Prepare(_ context.Context, r Request) (Plan, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return Plan{Action: r.Action, Title: "Add user", Mutation: true, Revision: b.revision, Targets: []Target{{ID: "one", Name: "First"}, {ID: "two", Name: "Second"}}, Snapshot: json.RawMessage(`{"secret":"private-fixture-value"}`)}, nil
}
func (b *testBackend) Revision(context.Context) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.revision, nil
}
func (b *testBackend) Backup(context.Context, Plan, Target) error { return nil }
func (b *testBackend) Apply(ctx context.Context, _ Plan, target Target, recovering bool) (Result, error) {
	if b.entered != nil {
		select {
		case b.entered <- struct{}{}:
		default:
		}
	}
	if b.block != nil {
		select {
		case <-b.block:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fail == target.ID {
		return Result{}, errors.New("remote fixture failure containing private-fixture-value")
	}
	if !recovering || b.calls[target.ID] == 0 {
		b.calls[target.ID]++
	}
	return Result{Content: "private-fixture-value"}, nil
}
func fixtureService(t *testing.T) (*Service, *testBackend) {
	t.Helper()
	b := &testBackend{revision: "first", calls: map[string]int{}}
	s := New(context.Background(), t.TempDir(), b)
	t.Cleanup(s.Close)
	return s, b
}
func prepareStart(t *testing.T, s *Service) (Plan, Start) {
	t.Helper()
	p, e := s.Plan(context.Background(), Request{Action: "user.add", Values: map[string]string{"password": "private-fixture-value"}})
	if e != nil {
		t.Fatal(e)
	}
	return p, Start{PlanID: p.ID, Digest: p.Digest, Key: token(), Confirmed: true}
}
func finished(t *testing.T, s *Service, id string) Job {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		rows, e := s.List()
		if e != nil {
			t.Fatal(e)
		}
		for _, r := range rows {
			if r.ID == id && r.State != "queued" && r.State != "running" {
				// The journal turns terminal before the worker leaves the running set.
				s.mu.Lock()
				_, live := s.running[id]
				s.mu.Unlock()
				if !live {
					return r
				}
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("operation did not terminate")
	return Job{}
}

func TestRepeatedSubmissionKeepsOneOperationAndPrivateJournal(t *testing.T) {
	s, b := fixtureService(t)
	p, r := prepareStart(t, s)
	first, e := s.Start(context.Background(), r)
	if e != nil {
		t.Fatal(e)
	}
	second, e := s.Start(context.Background(), r)
	if e != nil || first.ID != second.ID {
		t.Fatal("duplicate submission was not idempotent", e)
	}
	if j := finished(t, s, first.ID); j.State != "succeeded" {
		t.Fatal(j)
	}
	b.mu.Lock()
	if b.calls["one"] != 1 || b.calls["two"] != 1 {
		t.Fatal("a duplicate write occurred")
	}
	b.mu.Unlock()
	root, e := os.OpenRoot(directory(s.workspace))
	if e != nil {
		t.Fatal(e)
	}
	defer root.Close()
	raw, e := root.ReadFile("journal.db")
	if e != nil || strings.Contains(string(raw), "private-fixture-value") {
		t.Fatal("plaintext intent in the journal", e)
	}
	info, e := os.Stat(filepath.Join(directory(s.workspace), "journal.db"))
	if e != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("journal permissions", e)
	}
	encoded, _ := json.Marshal(p)
	if strings.Contains(string(encoded), "password") || strings.Contains(string(encoded), "private-fixture-value") {
		t.Fatal("private intent in plan projection")
	}
}
func TestChangedSnapshotAndMissingConfirmationDoNotWrite(t *testing.T) {
	s, b := fixtureService(t)
	_, r := prepareStart(t, s)
	r.Confirmed = false
	if _, e := s.Start(context.Background(), r); !errors.Is(e, ErrInvalid) {
		t.Fatal(e)
	}
	r.Confirmed = true
	b.mu.Lock()
	b.revision = "changed"
	b.mu.Unlock()
	job, e := s.Start(context.Background(), r)
	if e != nil {
		t.Fatal(e)
	}
	if j := finished(t, s, job.ID); j.Code != "STALE_PLAN" {
		t.Fatal(j)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.calls) != 0 {
		t.Fatal("a stale plan wrote state")
	}
}
func TestPartialApplyResumesOnlyUnfinishedTargets(t *testing.T) {
	s, b := fixtureService(t)
	b.fail = "two"
	_, r := prepareStart(t, s)
	j, e := s.Start(context.Background(), r)
	if e != nil {
		t.Fatal(e)
	}
	first := finished(t, s, j.ID)
	if first.State != "partial" || first.Steps[1].State != "recovery_required" {
		t.Fatal(first)
	}
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	if _, e = s.Resume(j.ID); e != nil {
		t.Fatal(e)
	}
	// Resume must make the durable state running before it returns.
	end := finished(t, s, j.ID)
	if end.State != "succeeded" {
		t.Fatal(end)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls["one"] != 1 || b.calls["two"] != 1 {
		t.Fatal("resumed a completed node", b.calls)
	}
}
func TestWriterLockBlocksAnotherEntryPoint(t *testing.T) {
	s, b := fixtureService(t)
	b.block = make(chan struct{})
	b.entered = make(chan struct{}, 1)
	_, r := prepareStart(t, s)
	job, e := s.Start(context.Background(), r)
	if e != nil {
		t.Fatal(e)
	}
	select {
	case <-b.entered:
	case <-time.After(time.Second):
		t.Fatal("writer did not enter")
	}
	other := New(context.Background(), s.workspace, b)
	defer other.Close()
	if row, err := s.Job(job.ID); err != nil || !row.Cancellable {
		t.Fatal("owner cannot cancel its running job", err)
	}
	if row, err := other.Job(job.ID); err != nil || row.Cancellable || row.State != "running" {
		t.Fatal("external worker was offered control of the job", row, err)
	}
	if e := WithWriter(s.workspace, func() error { t.Fatal("parallel writer entered"); return nil }); !errors.Is(e, ErrBusy) {
		t.Fatal(e)
	}
	close(b.block)
	if j := finished(t, s, job.ID); j.State != "succeeded" {
		t.Fatal(j)
	}
}
func TestRestartKeepsResultAndDoesNotRepeatWrites(t *testing.T) {
	s, b := fixtureService(t)
	_, r := prepareStart(t, s)
	j, e := s.Start(context.Background(), r)
	if e != nil {
		t.Fatal(e)
	}
	finished(t, s, j.ID)
	s.Close()
	next := New(context.Background(), s.workspace, b)
	defer next.Close()
	rows, e := next.List()
	if e != nil || len(rows) != 1 || rows[0].State != "succeeded" {
		t.Fatal(rows, e)
	}
	if _, e = next.Resume(j.ID); e != nil {
		t.Fatal(e)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.calls["one"] != 1 || b.calls["two"] != 1 {
		t.Fatal("restart repeated a write")
	}
	if _, e = next.Result(j.ID); e == nil {
		t.Fatal("private delivery result survived restart")
	}
}

type chainBackend struct {
	*testBackend
	failBackup bool
}

func (b chainBackend) Prepare(ctx context.Context, r Request) (Plan, error) {
	p, e := b.testBackend.Prepare(ctx, r)
	p.StopOnFailure = true
	return p, e
}
func (b chainBackend) Backup(context.Context, Plan, Target) error {
	if b.failBackup {
		return errors.New("backup fixture failure")
	}
	return nil
}
func TestDependentApplyNeverTouchesProxyAfterBackendOrBackupFailure(t *testing.T) {
	for _, backup := range []bool{false, true} {
		t.Run(fmt.Sprint(backup), func(t *testing.T) {
			backend := &testBackend{revision: "first", calls: map[string]int{}, fail: "one"}
			s := New(context.Background(), t.TempDir(), chainBackend{testBackend: backend, failBackup: backup})
			defer s.Close()
			_, start := prepareStart(t, s)
			job, err := s.Start(context.Background(), start)
			if err != nil {
				t.Fatal(err)
			}
			result := finished(t, s, job.ID)
			if result.Steps[1].State != "blocked" || result.Steps[1].Code != "DEPENDENCY_FAILED" || backend.calls["two"] != 0 {
				t.Fatal("proxy applied after a failed prerequisite")
			}
		})
	}
}

func TestJournalIndexesRecentActivityAndKeepsRecoverableJobs(t *testing.T) {
	s, _ := fixtureService(t)
	j, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	tOld := now.Add(-24 * time.Hour)
	save := func(value record) string {
		value.Plan.ID = token()
		if value.Job != nil {
			value.Job.ID = value.Plan.ID
			value.Key = token()
		}
		if err := j.save(value); err != nil {
			t.Fatal(err)
		}
		return value.Plan.ID
	}
	expired := save(record{Plan: Plan{CreatedAt: tOld}})
	unused := save(record{Plan: Plan{CreatedAt: now}})
	recovery := save(record{Plan: Plan{CreatedAt: tOld}, Job: &Job{StartedAt: tOld, FinishedAt: &tOld, State: "partial"}})
	oldDone := save(record{Plan: Plan{CreatedAt: tOld}, Job: &Job{StartedAt: tOld, FinishedAt: &tOld, State: "succeeded"}})
	for n := range terminalRetention + 5 {
		at := now.Add(-time.Duration(n) * time.Second)
		save(record{Plan: Plan{CreatedAt: at}, Job: &Job{StartedAt: at, FinishedAt: &at, State: "succeeded"}})
	}
	// An unreadable unused plan must not be decrypted on every activity poll.
	if _, err := j.db.Exec("UPDATE records SET payload = ? WHERE id = ?", []byte("fixture"), unused); err != nil {
		t.Fatal(err)
	}
	if jobs, err := s.List(); err != nil || len(jobs) != activityLimit {
		t.Fatal("activity did not use the bounded job index", len(jobs), err)
	}
	if err := s.pruneJournal(j); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{expired, oldDone} {
		if _, err := j.read(id); err == nil {
			t.Fatal("expired journal entry was retained")
		}
	}
	if job, err := s.Job(recovery); err != nil || job.State != "partial" {
		t.Fatal("pruning lost a recoverable operation", err)
	}
}

func TestJournalMigrationPreservesAnInterruptedEncryptedJob(t *testing.T) {
	dir := t.TempDir()
	root, err := privateRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	box, err := envelope(root)
	if err != nil {
		t.Fatal(err)
	}
	id := token()
	at := time.Now().UTC()
	value := record{Version: 1, Plan: Plan{ID: id, CreatedAt: at}, Key: token(),
		Job: &Job{ID: id, StartedAt: at, State: "running"}, Snapshot: json.RawMessage(`{"value":"private-fixture-value"}`)}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, box.NonceSize())
	if err := root.WriteFile(id+".json.enc", box.Seal(nonce, nonce, raw, []byte(id)), 0o600); err != nil {
		t.Fatal(err)
	}
	s := New(context.Background(), dir, &testBackend{})
	defer s.Close()
	job, err := s.Job(id)
	if err != nil || job.State != "recovery_required" || job.Cancellable {
		t.Fatal("migration lost interrupted state", job, err)
	}
	if _, err := root.Stat(id + ".json.enc"); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("legacy file remained after a committed migration", err)
	}
}

type diagnosticResultBackend struct {
	testBackend
	mutation bool
	result   Result
}

func (b *diagnosticResultBackend) Prepare(_ context.Context, r Request) (Plan, error) {
	return Plan{Action: r.Action, Mutation: b.mutation, Targets: []Target{{ID: "one", Name: "First"}}}, nil
}

func (b *diagnosticResultBackend) Apply(context.Context, Plan, Target, bool) (Result, error) {
	return b.result, errors.New("diagnostic detected a failure")
}

func TestFailedReadOnlyDiagnosticsRetainOnlyText(t *testing.T) {
	for _, tc := range []struct {
		action   string
		mutation bool
		retain   bool
	}{
		{action: "doctor", retain: true},
		{action: "user.probe", retain: true},
		{action: "server.test", retain: true},
		{action: "doctor", mutation: true},
		{action: "server.logs"},
	} {
		t.Run(fmt.Sprintf("%s/write=%t", tc.action, tc.mutation), func(t *testing.T) {
			backend := &diagnosticResultBackend{
				mutation: tc.mutation,
				result: Result{
					Text:      "sanitized diagnostic fixture",
					Data:      json.RawMessage(`{"value":"fixture data"}`),
					Content:   "fixture content",
					QRData:    "fixture image",
					MediaType: "text/plain",
				},
			}
			workspace := t.TempDir()
			s := New(context.Background(), workspace, backend)
			defer s.Close()
			plan, err := s.Plan(context.Background(), Request{Action: tc.action})
			if err != nil {
				t.Fatal(err)
			}
			job, err := s.Start(context.Background(), Start{PlanID: plan.ID, Digest: plan.Digest, Key: token(), Confirmed: true})
			if err != nil {
				t.Fatal(err)
			}
			end := finished(t, s, job.ID)
			if end.State != "failed" || end.Code != "APPLY_UNVERIFIED" ||
				end.Steps[0].State != "recovery_required" || s.Failure(job.ID) == nil {
				t.Fatalf("diagnostic changed failure handling: %+v", end)
			}
			out, err := s.Result(job.ID)
			if !tc.retain {
				if !errors.Is(err, ErrUnavailable) {
					t.Fatal("unexpected result from failed operation", err)
				}
				return
			}
			if err != nil || out.Text != backend.result.Text || len(out.Data) != 0 ||
				out.Content != "" || out.QRData != "" || out.MediaType != "" {
				t.Fatal("expected only sanitized diagnostic text in the result", err)
			}
			reopened := New(context.Background(), workspace, backend)
			defer reopened.Close()
			if _, err := reopened.Job(job.ID); err != nil {
				t.Fatal(err)
			}
			if _, err := reopened.Result(job.ID); !errors.Is(err, ErrUnavailable) {
				t.Fatal("diagnostic result survived the worker session", err)
			}
			backend.result = Result{}
			if _, err := s.Resume(job.ID); err != nil {
				t.Fatal(err)
			}
			if end := finished(t, s, job.ID); end.State != "failed" {
				t.Fatalf("unexpected retry state: %+v", end)
			}
			if _, err := s.Result(job.ID); !errors.Is(err, ErrUnavailable) {
				t.Fatal("retry retained output from the previous attempt", err)
			}
		})
	}
}

func TestSafeCodeKeepsTheReasonOfARefusedInstallation(t *testing.T) {
	for _, want := range []error{ErrServerNotReady, ErrSSHAccessFailed} {
		if got := safeCode(fmt.Errorf("private detail: %w", want)); got != want.Error() {
			t.Fatalf("code %q, want %q", got, want)
		}
	}
	if ErrSSHAccessFailed.Error() != "SSH_ACCESS_FAILED" || ErrServerNotReady.Error() != "SERVER_NOT_READY" {
		t.Fatal("a code of the worker protocol changed")
	}
}

type warningBackend struct{ *testBackend }

func (b warningBackend) Apply(ctx context.Context, p Plan, target Target, recovering bool) (Result, error) {
	_, err := b.testBackend.Apply(ctx, p, target, recovering)
	if err != nil {
		return Result{Text: "steps", Warnings: "First returned to its backup\nThird was left out"}, err
	}
	return Result{Text: target.Name + " is done\nThird was left out"}, nil
}

// Warnings of a failed step reach the operator, also when a later step succeeds. Its steps do not.
func TestWarningsOfAFailedStepAreKept(t *testing.T) {
	_, b := fixtureService(t)
	s := New(context.Background(), t.TempDir(), warningBackend{b})
	defer s.Close()
	b.fail = "one"
	_, r := prepareStart(t, s)
	j, err := s.Start(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, j.ID); end.State != "partial" {
		t.Fatal(end)
	}
	if out, err := s.Result(j.ID); err != nil || out.Text != "First returned to its backup\nThird was left out\nSecond is done" {
		t.Fatalf("%q, %v", out.Text, err)
	}
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	if _, err := s.Resume(j.ID); err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, j.ID); end.State != "succeeded" {
		t.Fatal(end)
	}
	if out, err := s.Result(j.ID); err != nil || out.Text != "First is done\nThird was left out" {
		t.Fatalf("an old warning stayed: %q, %v", out.Text, err)
	}
}
