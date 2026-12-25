package operations

import (
	"context"
	"fmt"
	"testing"

	"xraykeeper/internal/progress"
)

type progressBackend struct {
	*testBackend
	events int
	scoped *int
}

type scopeKey struct{}

func (b *progressBackend) BeginJob(ctx context.Context) (context.Context, func()) {
	*b.scoped++
	return context.WithValue(ctx, scopeKey{}, true), func() { *b.scoped-- }
}

func (b *progressBackend) Apply(ctx context.Context, p Plan, target Target, recovering bool) (Result, error) {
	if ctx.Value(scopeKey{}) != true {
		return Result{}, fmt.Errorf("apply ran outside the job scope")
	}
	for i := 0; i < b.events; i++ {
		_ = progress.Step(ctx, target.Name, fmt.Sprintf("step-%d", i), func() error { return nil })
	}
	progress.Retry(ctx, target.Name, "sync", 1, fmt.Errorf("agent at 192.0.2.10 not ready"))
	return b.testBackend.Apply(ctx, p, target, recovering)
}

func TestJobKeepsBoundedProgressWithinItsScope(t *testing.T) {
	scoped := 0
	b := &progressBackend{testBackend: &testBackend{revision: "first", calls: map[string]int{}}, events: 3, scoped: &scoped}
	var forwarded []progress.Event
	parent := progress.With(context.Background(), func(e progress.Event) { forwarded = append(forwarded, e) })
	s := New(parent, t.TempDir(), b)
	defer s.Close()
	_, start := prepareStart(t, s)
	job, err := s.Start(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	done := finished(t, s, job.ID)
	if done.State != "succeeded" {
		t.Fatalf("job %s (%s)", done.State, done.Code)
	}
	if scoped != 0 {
		t.Fatalf("job scope not released: %d", scoped)
	}
	// Two targets, each with three steps (started and succeeded) and one retry.
	if len(done.Progress) != 14 {
		t.Fatalf("progress events: %d, want 14: %+v", len(done.Progress), done.Progress)
	}
	first, retry := done.Progress[0], done.Progress[6]
	if first.Server != "First" || first.Step != "step-0" || first.State != progress.Started || first.At.IsZero() {
		t.Fatalf("unexpected first event %+v", first)
	}
	if retry.State != progress.Retrying || retry.Attempt != 1 || retry.Message != "agent at [address] not ready" {
		t.Fatalf("unexpected retry event %+v", retry)
	}
	if len(forwarded) != len(done.Progress) {
		t.Fatalf("events not forwarded to the caller: %d", len(forwarded))
	}

	// A long job keeps only the latest events.
	b.events = maxProgress
	_, start = prepareStart(t, s)
	job, err = s.Start(context.Background(), start)
	if err != nil {
		t.Fatal(err)
	}
	done = finished(t, s, job.ID)
	if len(done.Progress) != maxProgress {
		t.Fatalf("progress not bounded: %d", len(done.Progress))
	}
	if last := done.Progress[len(done.Progress)-1]; last.Server != "Second" || last.State != progress.Retrying {
		t.Fatalf("latest event dropped: %+v", last)
	}
}

func TestJobListCarriesProgressOnlyForRecentJobs(t *testing.T) {
	scoped := 0
	b := &progressBackend{testBackend: &testBackend{revision: "first", calls: map[string]int{}}, events: 1, scoped: &scoped}
	s := New(context.Background(), t.TempDir(), b)
	defer s.Close()
	for i := 0; i < progressJobs+2; i++ {
		_, start := prepareStart(t, s)
		job, err := s.Start(context.Background(), start)
		if err != nil {
			t.Fatal(err)
		}
		finished(t, s, job.ID)
	}
	jobs, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	for i, job := range jobs {
		if (i < progressJobs) != (len(job.Progress) > 0) {
			t.Fatalf("job %d of %d: %d progress events", i, len(jobs), len(job.Progress))
		}
	}
	if full, err := s.Job(jobs[len(jobs)-1].ID); err != nil || len(full.Progress) == 0 {
		t.Fatalf("a single job read keeps its progress: %v", err)
	}
}
