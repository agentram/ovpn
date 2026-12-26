package operations

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"xraykeeper/internal/observation"
	"xraykeeper/internal/progress"
)

type Service struct {
	OnFinish  func(Plan)
	workspace string
	backend   Backend
	parent    context.Context
	mu        sync.Mutex
	running   map[string]context.CancelFunc
	failures  map[string]error
	// targetFailures holds the error of each failed target, by plan and target ID.
	targetFailures map[string]map[string]error
	results        map[string]Result
	wg             sync.WaitGroup
	journal        *journal
	// pending keeps transient request values of unstarted plans in memory only.
	pending map[string]pendingValues
}

type pendingValues struct {
	values  map[string]string
	created time.Time
}

func New(ctx context.Context, workspace string, backend Backend) *Service {
	return &Service{workspace: workspace, backend: backend, parent: ctx, running: map[string]context.CancelFunc{}, results: map[string]Result{}, failures: map[string]error{}, targetFailures: map[string]map[string]error{}, pending: map[string]pendingValues{}}
}
func token() string {
	var v [16]byte
	if _, err := rand.Read(v[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(v[:])
}
func validID(s string) bool {
	v, e := hex.DecodeString(s)
	return e == nil && len(v) == 16 && s == hex.EncodeToString(v)
}
func (s *Service) Catalog() []Action { return s.backend.Catalog() }

// open is called with mu held.
func (s *Service) open() (*journal, error) {
	if s.journal == nil {
		var transient map[string][]string
		if source, ok := s.backend.(Transient); ok {
			transient = source.TransientValues()
		}
		var snapshot func(json.RawMessage) (json.RawMessage, bool)
		if source, ok := s.backend.(SnapshotRedactor); ok {
			snapshot = source.RedactSnapshot
		}
		j, err := openJournal(s.workspace, transient, snapshot)
		if err != nil {
			return nil, ErrUnavailable
		}
		s.journal = j
	}
	return s.journal, nil
}

func (s *Service) Plan(ctx context.Context, request Request) (Plan, error) {
	unlock, err := observation.Lock(filepath.Join(directory(s.workspace), "metadata"))
	if err != nil {
		return Plan{}, ErrBusy
	}
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	p, err := s.backend.Prepare(ctx, request)
	if err != nil {
		return Plan{}, err
	}
	p.ID, p.CreatedAt = token(), time.Now().UTC()
	if p.Request.Action == "" {
		p.Request = request
	}
	raw, err := json.Marshal(struct {
		Request  Request
		Revision string
		Targets  []Target
	}{p.Request, p.Revision, p.Targets})
	if err != nil {
		return Plan{}, err
	}
	digest := sha256.Sum256(raw)
	p.Digest = hex.EncodeToString(digest[:])
	journal, err := s.open()
	if err != nil {
		return Plan{}, ErrUnavailable
	}
	if err := s.pruneJournal(journal); err != nil {
		return Plan{}, err
	}
	r := record{Plan: p, Request: p.Request, Revision: p.Revision, Snapshot: p.Snapshot}
	if journal.save(r) != nil {
		return Plan{}, ErrUnavailable
	}
	if _, values := redact(p.Request, journal.transient[p.Request.Action]); len(values) > 0 {
		s.pending[p.ID] = pendingValues{values: values, created: p.CreatedAt}
	}
	return p, nil
}

func (s *Service) pruneJournal(journal *journal) error {
	now := time.Now()
	// Another process may prune the row, so expire the values here as well.
	for id, pending := range s.pending {
		if now.Sub(pending.created) > planLifetime {
			delete(s.pending, id)
		}
	}
	removed, err := journal.prune(now)
	if err != nil {
		return ErrUnavailable
	}
	for _, id := range removed {
		delete(s.failures, id)
		delete(s.targetFailures, id)
		delete(s.results, id)
		delete(s.pending, id)
	}
	return nil
}

func (s *Service) Start(ctx context.Context, request Start) (Job, error) {
	unlock, err := observation.Lock(filepath.Join(directory(s.workspace), "metadata"))
	if err != nil {
		return Job{}, ErrBusy
	}
	defer unlock()
	if !validID(request.PlanID) || !validID(request.Key) || !request.Confirmed {
		return Job{}, ErrInvalid
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	journal, err := s.open()
	if err != nil {
		return Job{}, ErrUnavailable
	}
	r, err := journal.read(request.PlanID)
	if err != nil {
		return Job{}, err
	}
	if r.Plan.Digest != request.Digest {
		return Job{}, ErrStale
	}
	if r.Job != nil {
		if r.Key != request.Key {
			return Job{}, ErrInvalid
		}
		return s.jobState(*r.Job), nil
	}
	if time.Since(r.Plan.CreatedAt) > planLifetime {
		delete(s.pending, r.Plan.ID)
		return Job{}, ErrStale
	}
	if err := s.pruneJournal(journal); err != nil {
		return Job{}, err
	}
	var duplicate bool
	if err := journal.db.QueryRow("SELECT EXISTS(SELECT 1 FROM records WHERE request_key = ?)", request.Key).Scan(&duplicate); err != nil {
		return Job{}, ErrUnavailable
	}
	if duplicate {
		return Job{}, ErrInvalid
	}
	j := Job{ID: r.Plan.ID, PlanID: r.Plan.ID, Action: r.Plan.Action, Title: r.Plan.Title, State: "queued", StartedAt: time.Now().UTC(), Steps: []Step{}}
	for _, t := range r.Plan.Targets {
		j.Steps = append(j.Steps, Step{Target: t, State: "queued"})
	}
	if len(r.Redacted) > 0 {
		// Only the process that reviewed the plan holds its transient values.
		pending, ok := s.pending[r.Plan.ID]
		if !ok {
			return Job{}, ErrStale
		}
		r.Request.Values = maps.Clone(r.Request.Values)
		if r.Request.Values == nil {
			r.Request.Values = map[string]string{}
		}
		maps.Copy(r.Request.Values, pending.values)
		r.Plan.Request = r.Request
	}
	r.Job, r.Key = &j, request.Key
	if err := s.launch(r, false); err != nil {
		return Job{}, err
	}
	delete(s.pending, r.Plan.ID)
	return s.jobState(j), nil
}

func (s *Service) launch(r record, recovering bool) error {
	owner, err := observation.Lock(filepath.Join(directory(s.workspace), "job-"+r.Plan.ID))
	if err != nil {
		return ErrBusy
	}
	journal, err := s.open()
	if err != nil {
		owner()
		return ErrUnavailable
	}
	err = journal.save(r)
	if err != nil {
		owner()
		return ErrUnavailable
	}
	if recovering && (preservesFailedDiagnostic(r.Plan) || s.results[r.Plan.ID].Warnings != "") {
		delete(s.results, r.Plan.ID)
	}
	if r.Job != nil {
		copy := *r.Job
		copy.Steps = append([]Step(nil), r.Job.Steps...)
		copy.Progress = append([]Progress(nil), r.Job.Progress...)
		r.Job = &copy
	}
	ctx, cancel := context.WithCancel(s.parent)
	s.running[r.Plan.ID] = cancel
	s.wg.Add(1)
	go func() {
		defer s.wg.Done()
		defer owner()
		defer cancel()
		s.execute(ctx, journal, r, recovering)
		s.mu.Lock()
		delete(s.running, r.Plan.ID)
		s.mu.Unlock()
	}()
	return nil
}

func (s *Service) execute(ctx context.Context, journal *journal, r record, recovering bool) {
	defer func() {
		if s.OnFinish != nil && r.Plan.Mutation {
			s.OnFinish(r.Plan)
		}
	}()
	if scope, ok := s.backend.(JobScope); ok {
		var end func()
		ctx, end = scope.BeginJob(ctx)
		defer end()
	}
	// Step events are kept on the job, so a client that polls it can show live progress.
	ctx = progress.With(ctx, func(e progress.Event) {
		s.mu.Lock()
		defer s.mu.Unlock()
		r.Job.Progress = append(r.Job.Progress, e)
		if extra := len(r.Job.Progress) - maxProgress; extra > 0 {
			r.Job.Progress = append([]Progress(nil), r.Job.Progress[extra:]...)
		}
		_ = journal.save(r)
	})
	run := func() error {
		// Progress events save the record from backend goroutines, so the job changes
		// here are made under the same lock as the save.
		update := func(change func()) error {
			s.mu.Lock()
			defer s.mu.Unlock()
			if change != nil {
				change()
			}
			return journal.save(r)
		}
		persist := func() error { return update(nil) }
		// The journal never kept the transient values, so the request cannot be replayed.
		if recovering && len(r.Redacted) > 0 {
			return ErrStale
		}
		if recovering {
			if guard, ok := s.backend.(ResumeGuard); ok {
				if e := guard.CanResume(ctx, r.Plan); e != nil {
					return e
				}
			}
			if guard, ok := s.backend.(StateGuard); ok && r.Saved != "" {
				state, e := guard.SavedState(ctx, r.Plan)
				if e != nil {
					return e
				}
				if state != r.Saved {
					return ErrStale
				}
			}
		}
		if !recovering {
			revision, err := s.backend.Revision(ctx)
			if err != nil {
				return err
			}
			if revision != r.Plan.Revision {
				return ErrStale
			}
		}
		if guard, ok := s.backend.(ApplyGuard); ok {
			if err := guard.BeforeApply(ctx, r.Plan); err != nil {
				s.mu.Lock()
				s.failures[r.Plan.ID] = err
				s.mu.Unlock()
				return err
			}
		}
		saved := ""
		if guard, ok := s.backend.(StateGuard); ok {
			state, err := guard.SavedState(ctx, r.Plan)
			if err != nil {
				return err
			}
			saved = state
		}
		if err := update(func() { r.Job.State, r.Saved = "running", saved }); err != nil {
			return err
		}
		for i := range r.Job.Steps {
			step := &r.Job.Steps[i]
			if step.State == "succeeded" {
				continue
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			// fail ends a step that has changed nothing yet.
			fail := func(code string, err error) error {
				var coded interface{ Code() string }
				if errors.As(err, &coded) {
					// For example a refused login: the server is not busy then.
					code = coded.Code()
				}
				return update(func() {
					step.State, step.Code = "failed", code
					s.failTarget(r.Plan.ID, step.Target.ID, err)
					if ctx.Err() == nil {
						s.failures[r.Plan.ID] = err
					}
				})
			}
			executeStep := func() error {
				stepCtx := ctx
				if locker, ok := s.backend.(TargetLocker); ok && r.Plan.Mutation {
					lease, release, e := locker.Lock(ctx, r.Plan, step.Target)
					if e != nil {
						return fail("SERVER_BUSY", e)
					}
					defer release()
					stepCtx = lease
				}
				if err := update(func() { step.State, step.Code = "backing_up", "" }); err != nil {
					return err
				}
				if err := s.backend.Backup(stepCtx, r.Plan, step.Target); err != nil {
					return fail("BACKUP_FAILED", err)
				}
				if err := update(func() { step.State = "applying" }); err != nil {
					return err
				}
				result, err := s.backend.Apply(stepCtx, r.Plan, step.Target, recovering)
				s.mu.Lock()
				if err != nil {
					step.State, step.Code = "recovery_required", safeCode(err)
					s.failures[r.Plan.ID] = err
					s.failTarget(r.Plan.ID, step.Target.ID, err)
					// The backend sanitizes Text. Never retain delivery content or
					// arbitrary data from an unsuccessful diagnostic.
					if preservesFailedDiagnostic(r.Plan) && result.Text != "" {
						s.results[r.Plan.ID] = Result{Text: result.Text}
					} else if result.Warnings != "" {
						s.keepResult(r.Plan.ID, Result{Text: result.Warnings, Warnings: result.Warnings})
					}
				} else {
					step.State = "succeeded"
					result.Warnings = ""
					s.keepResult(r.Plan.ID, result)
				}
				s.mu.Unlock()
				if err := persist(); err != nil {
					return err
				}
				return nil
			}
			if err := executeStep(); err != nil {
				return err
			}

			if r.Plan.StopOnFailure && step.State != "succeeded" {
				blocked := func() {
					for j := i + 1; j < len(r.Job.Steps); j++ {
						r.Job.Steps[j].State, r.Job.Steps[j].Code = "blocked", "DEPENDENCY_FAILED"
					}
				}
				if err := update(blocked); err != nil {
					return err
				}
				break
			}
		}
		return nil
	}
	var err error
	if r.Plan.Mutation {
		err = WithWriter(s.workspace, run)
	} else {
		err = run()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	// Reload when another process owns the journal and preserve its durable state.
	if errors.Is(err, ErrBusy) {
		r.Job.State, r.Job.Code = "blocked", "WORKSPACE_BUSY"
	} else if errors.Is(err, ErrStale) {
		r.Job.State, r.Job.Code = "failed", "STALE_PLAN"
	} else if err != nil {
		r.Job.State, r.Job.Code = "recovery_required", safeCode(err)
	} else {
		successes := 0
		for _, step := range r.Job.Steps {
			if step.State == "succeeded" {
				successes++
			}
		}
		r.Job.State = "succeeded"
		if successes != len(r.Job.Steps) {
			r.Job.State = "partial"
			r.Job.Code = "APPLY_UNVERIFIED"
			if successes == 0 {
				r.Job.State = "failed"
			}
		}
	}
	now := time.Now().UTC()
	r.Job.FinishedAt = &now
	_ = journal.save(r)
}

func preservesFailedDiagnostic(plan Plan) bool {
	return !plan.Mutation && (plan.Action == "doctor" || plan.Action == "user.probe" || plan.Action == "server.test" || plan.Action == "server.reality.check")
}

func safeCode(err error) string {
	switch err.Error() {
	case "NO_ENABLED_SERVERS", "IDENTITY_CONFLICT", "USER_ASSIGNMENT_CONFLICT", "SSH_HOST_UNREACHABLE", "SSH_ACCESS_FAILED", "SSH_HOST_KEY_CHANGED", "SERVER_BUSY", "BACKUP_FAILED", "TOOL_UNAVAILABLE", "TRAFFIC_CONFIRMATION_REQUIRED", "DELIVERY_UNAVAILABLE", "DELIVERY_HOST_ACTIVE":
		return err.Error()
	case "SUBSCRIPTION_LABELS_INVALID", "SUBSCRIPTION_NO_READY_PROFILES", "SUBSCRIPTION_NODE_UNAVAILABLE", "SUBSCRIPTION_USER_NOT_FOUND":
		return err.Error()
	}

	// An error with its own stable code, such as a workspace that needs a newer program.
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	for _, e := range []error{ErrBusy, ErrStale, ErrInvalid, ErrRuntimeAssetUnavailable, ErrSSHAccessFailed, ErrServerNotReady} {
		if errors.Is(err, e) {
			return e.Error()
		}
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "INTERRUPTED"
	}
	return "APPLY_UNVERIFIED"
}

// jobState projects ownership without putting worker-local state in the journal.
func (s *Service) jobState(j Job) Job {
	_, local := s.running[j.ID]
	active := j.State == "running" || j.State == "queued"
	j.Cancellable = local && active
	if local && !active {
		j.State = "running"
	} else if !local && active {
		if release, err := observation.Lock(filepath.Join(directory(s.workspace), "job-"+j.ID)); err == nil {
			release()
			j.State, j.Code = "recovery_required", "INTERRUPTED"
		}
	}
	return j
}

func (s *Service) List() ([]Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	journal, err := s.open()
	if err != nil {
		return nil, err
	}
	jobs, err := journal.activity()
	if err != nil {
		return nil, ErrUnavailable
	}
	for i, job := range jobs {
		jobs[i] = s.jobState(job)
		if i >= progressJobs {
			jobs[i].Progress = nil
		}
	}
	return jobs, nil
}

func (s *Service) Job(id string) (Job, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	journal, err := s.open()
	if err != nil {
		return Job{}, err
	}
	r, err := journal.read(id)
	if err != nil || r.Job == nil {
		return Job{}, ErrUnavailable
	}
	return s.jobState(*r.Job), nil
}

func (s *Service) Resume(id string) (Job, error) {
	unlock, err := observation.Lock(filepath.Join(directory(s.workspace), "metadata"))
	if err != nil {
		return Job{}, ErrBusy
	}
	defer unlock()
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.running[id]; ok {
		return Job{}, ErrBusy
	}
	journal, err := s.open()
	if err != nil {
		return Job{}, ErrUnavailable
	}
	r, err := journal.read(id)
	if err != nil || r.Job == nil {
		return Job{}, ErrInvalid
	}
	if r.Job.State == "succeeded" {
		return *r.Job, nil
	}
	r.Job.State = "queued"
	r.Job.FinishedAt = nil
	if r.Job.Code == "STALE_PLAN" {
		return Job{}, ErrStale
	}
	if err := s.launch(r, true); err != nil {
		return Job{}, err
	}
	return s.jobState(*r.Job), nil
}
func (s *Service) Cancel(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	cancel, ok := s.running[id]
	if !ok {
		return ErrInvalid
	}
	cancel()
	return nil
}
func (s *Service) Result(id string) (Result, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.results[id]
	if !ok {
		return Result{}, ErrUnavailable
	}
	return r, nil
}
func (s *Service) Close() {
	s.mu.Lock()
	for _, cancel := range s.running {
		cancel()
	}
	s.mu.Unlock()
	s.wg.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.journal != nil {
		_ = s.journal.db.Close()
	}
}

// Failure is private to the in-process CLI adapter; raw errors never cross the worker protocol.
func (s *Service) Failure(id string) error { s.mu.Lock(); defer s.mu.Unlock(); return s.failures[id] }

// TargetFailure returns why a target of the job failed in this process, also when it could not
// be locked or backed up.
func (s *Service) TargetFailure(id, target string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.targetFailures[id][target]
}

// keepResult is called with the lock held. A job has one result, the one of its last step; the
// warnings of failed steps stay in front of it, each once.
func (s *Service) keepResult(id string, result Result) {
	if earlier := s.results[id].Warnings; earlier != "" {
		known := strings.Split(earlier, "\n")
		add := func(text string) string {
			lines := slices.Clone(known)
			for _, line := range strings.Split(text, "\n") {
				if line == "" || !slices.Contains(known, line) {
					lines = append(lines, line)
				}
			}
			return strings.TrimSpace(strings.Join(lines, "\n"))
		}
		result.Text, result.Warnings = add(result.Text), add(result.Warnings)
	}
	s.results[id] = result
}

// failTarget is called with the lock held.
func (s *Service) failTarget(id, target string, err error) {
	if s.targetFailures[id] == nil {
		s.targetFailures[id] = map[string]error{}
	}
	s.targetFailures[id][target] = err
}
