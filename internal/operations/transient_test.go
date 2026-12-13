package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

const fixtureToken = "fixture-bot-token-value"

type transientBackend struct {
	*testBackend
	seenMu sync.Mutex
	seen   []string
}

func (b *transientBackend) TransientValues() map[string][]string {
	return map[string][]string{"server.monitor.telegram-setup": {"token"}}
}

func (b *transientBackend) Apply(ctx context.Context, p Plan, target Target, recovering bool) (Result, error) {
	b.seenMu.Lock()
	b.seen = append(b.seen, p.Request.Values["token"])
	b.seenMu.Unlock()
	return b.testBackend.Apply(ctx, p, target, recovering)
}

func newTransientService(t *testing.T, workspace string) (*Service, *transientBackend) {
	t.Helper()
	b := &transientBackend{testBackend: &testBackend{revision: "first", calls: map[string]int{}}}
	s := New(context.Background(), workspace, b)
	t.Cleanup(s.Close)
	return s, b
}

func telegramRequest() Request {
	return Request{Action: "server.monitor.telegram-setup", Arguments: []string{"node"}, Values: map[string]string{"token": fixtureToken, "notify-chat-ids": "100"}}
}

// storedRecords decrypts every journal row.
func storedRecords(t *testing.T, s *Service) []record {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	j, err := s.open()
	if err != nil {
		t.Fatal(err)
	}
	rows, err := j.db.Query("SELECT id, payload FROM records")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []record
	for rows.Next() {
		var id string
		var raw []byte
		if err := rows.Scan(&id, &raw); err != nil {
			t.Fatal(err)
		}
		r, err := j.decode(id, raw)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

func assertNoToken(t *testing.T, records []record) {
	t.Helper()
	if len(records) == 0 {
		t.Fatal("journal is empty")
	}
	for _, r := range records {
		if _, ok := r.Request.Values["token"]; ok {
			t.Fatal("the journal kept a transient value")
		}
		if len(r.Redacted) != 1 || r.Redacted[0] != "token" {
			t.Fatalf("redacted names = %v", r.Redacted)
		}
		if r.Request.Values["notify-chat-ids"] != "100" {
			t.Fatal("redaction dropped an ordinary value")
		}
	}
}

func TestTransientValuesReachTheJobButNeverTheJournal(t *testing.T) {
	s, b := newTransientService(t, t.TempDir())
	plan, err := s.Plan(context.Background(), telegramRequest())
	if err != nil {
		t.Fatal(err)
	}
	assertNoToken(t, storedRecords(t, s))
	job, err := s.Start(context.Background(), Start{PlanID: plan.ID, Digest: plan.Digest, Key: token(), Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, job.ID); end.State != "succeeded" {
		t.Fatal(end)
	}
	b.seenMu.Lock()
	seen := append([]string(nil), b.seen...)
	b.seenMu.Unlock()
	if len(seen) != 2 || seen[0] != fixtureToken || seen[1] != fixtureToken {
		t.Fatal("the job did not receive the reviewed value", len(seen))
	}
	assertNoToken(t, storedRecords(t, s))
	if len(s.pending) != 0 {
		t.Fatal("a started plan kept its transient values in memory")
	}
}

func TestPlanWithTransientValuesStartsOnlyInItsOwnProcess(t *testing.T) {
	workspace := t.TempDir()
	s, _ := newTransientService(t, workspace)
	plan, err := s.Plan(context.Background(), telegramRequest())
	if err != nil {
		t.Fatal(err)
	}
	other, b := newTransientService(t, workspace)
	if _, err := other.Start(context.Background(), Start{PlanID: plan.ID, Digest: plan.Digest, Key: token(), Confirmed: true}); !errors.Is(err, ErrStale) {
		t.Fatal("a plan started without its transient values", err)
	}
	if len(b.seen) != 0 {
		t.Fatal("a request without its transient values was applied")
	}
}

func TestResumeRefusesARequestWithoutItsTransientValues(t *testing.T) {
	s, b := newTransientService(t, t.TempDir())
	b.fail = "two"
	plan, err := s.Plan(context.Background(), telegramRequest())
	if err != nil {
		t.Fatal(err)
	}
	job, err := s.Start(context.Background(), Start{PlanID: plan.ID, Digest: plan.Digest, Key: token(), Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, job.ID); end.State != "partial" {
		t.Fatal(end)
	}
	b.mu.Lock()
	b.fail = ""
	b.mu.Unlock()
	if _, err := s.Resume(job.ID); err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, job.ID); end.State != "failed" || end.Code != "STALE_PLAN" {
		t.Fatal("resume replayed a request without its transient values", end)
	}
	b.seenMu.Lock()
	defer b.seenMu.Unlock()
	if len(b.seen) != 2 {
		t.Fatal("resume applied the request again", len(b.seen))
	}
}

func TestOpeningTheJournalRemovesStoredTransientValues(t *testing.T) {
	workspace := t.TempDir()
	// An earlier version stored the whole request. A long value puts the payload
	// on overflow pages, which SQLite frees without overwriting by default.
	request := telegramRequest()
	request.Values["owner-user-id"] = strings.Repeat("7", 9000)
	old := New(context.Background(), workspace, &testBackend{revision: "first", calls: map[string]int{}})
	plan, err := old.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	job, err := old.Start(context.Background(), Start{PlanID: plan.ID, Digest: plan.Digest, Key: token(), Confirmed: true})
	if err != nil {
		t.Fatal(err)
	}
	finished(t, old, job.ID)
	unused, err := old.Plan(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	var payloads [][]byte
	for _, id := range []string{plan.ID, unused.ID} {
		var raw []byte
		if err := old.journal.db.QueryRow("SELECT payload FROM records WHERE id = ?", id).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		r, err := old.journal.decode(id, raw)
		if err != nil || r.Request.Values["token"] != fixtureToken {
			t.Fatal("fixture did not store the value", err)
		}
		payloads = append(payloads, raw)
	}
	old.Close()

	s, _ := newTransientService(t, workspace)
	records := storedRecords(t, s)
	if len(records) != 2 {
		t.Fatal("cleanup lost a record", len(records))
	}
	assertNoToken(t, records)
	if job, err := s.Job(job.ID); err != nil || job.State != "succeeded" {
		t.Fatal("cleanup changed the job", job, err)
	}
	file, err := os.ReadFile(filepath.Join(directory(workspace), "journal.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range payloads {
		// No part of the sealed old payload may survive in free space either.
		for at := 0; at+32 <= len(raw); at += 32 {
			if bytes.Contains(file, raw[at:at+32]) {
				t.Fatal("part of the old payload is still in the database file")
			}
		}
	}
}

func TestUnstartedTransientValuesExpireWithThePlan(t *testing.T) {
	s, _ := newTransientService(t, t.TempDir())
	plan, err := s.Plan(context.Background(), telegramRequest())
	if err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	pending := s.pending[plan.ID]
	pending.created = pending.created.Add(-2 * planLifetime)
	s.pending[plan.ID] = pending
	// The row itself stays: another process may prune it instead.
	err = s.pruneJournal(s.journal)
	_, kept := s.pending[plan.ID]
	s.mu.Unlock()
	if err != nil || kept {
		t.Fatal("an expired plan kept its transient values in memory", err)
	}
}

// snapshotBackend replaces the fixture secret in snapshots, like the Desk backend
// replaces server private keys.
type snapshotBackend struct{ *testBackend }

func (snapshotBackend) RedactSnapshot(raw json.RawMessage) (json.RawMessage, bool) {
	if !bytes.Contains(raw, []byte("private-fixture-value")) {
		return raw, false
	}
	return bytes.ReplaceAll(raw, []byte("private-fixture-value"), []byte("fingerprint")), true
}

func TestJournalStoresRedactedSnapshotsAndCleansOldOnes(t *testing.T) {
	workspace := t.TempDir()
	oldBackend := &testBackend{revision: "first", calls: map[string]int{}, fail: "two"}
	old := New(context.Background(), workspace, oldBackend)
	if _, err := old.Plan(context.Background(), Request{Action: "user.add"}); err != nil {
		t.Fatal(err)
	}
	// An interrupted job that a Desk worker with an older Core may still resume.
	_, start := prepareStart(t, old)
	job, err := old.Start(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	if end := finished(t, old, job.ID); end.State != "partial" {
		t.Fatal(end)
	}
	if records := storedRecords(t, old); len(records) != 2 || !bytes.Contains(records[0].Snapshot, []byte("private-fixture-value")) {
		t.Fatal("fixture did not store the snapshot secret")
	}
	old.Close()
	s := New(context.Background(), workspace, snapshotBackend{&testBackend{revision: "first", calls: map[string]int{}}})
	t.Cleanup(s.Close)
	if _, err := s.Plan(context.Background(), Request{Action: "user.add"}); err != nil {
		t.Fatal(err)
	}
	records := storedRecords(t, s)
	if len(records) != 3 {
		t.Fatal("cleanup lost a record", len(records))
	}
	for _, r := range records {
		raw := bytes.Contains(r.Snapshot, []byte("private-fixture-value"))
		if r.Plan.ID == job.ID {
			if !raw {
				t.Fatal("cleanup changed the snapshot of a resumable job")
			}
			continue
		}
		if raw || !bytes.Contains(r.Snapshot, []byte("fingerprint")) {
			t.Fatal("the journal kept a snapshot secret")
		}
	}
	// Once this version saves the job again, its snapshot is redacted too.
	if _, err := s.Resume(job.ID); err != nil {
		t.Fatal(err)
	}
	if end := finished(t, s, job.ID); end.State != "succeeded" {
		t.Fatal(end)
	}
	for _, r := range storedRecords(t, s) {
		if bytes.Contains(r.Snapshot, []byte("private-fixture-value")) {
			t.Fatal("a resumed job kept a snapshot secret")
		}
	}
}
