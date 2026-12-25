// Package operations coordinates reviewed, durable management operations.
package operations

import (
	"context"
	"encoding/json"

	"errors"
	"xraykeeper/internal/operations/api"
)

var ErrBusy = errors.New("WORKSPACE_BUSY")
var ErrStale = errors.New("STALE_PLAN")
var ErrInvalid = errors.New("INVALID_PARAMS")
var ErrUnavailable = errors.New("OPERATION_UNAVAILABLE")
var ErrRuntimeAssetUnavailable = errors.New("RUNTIME_ASSET_UNAVAILABLE")
var ErrSSHAccessFailed = errors.New("SSH_ACCESS_FAILED")

// ErrServerNotReady means that a check before the installation failed and nothing was changed.
var ErrServerNotReady = errors.New("SERVER_NOT_READY")

type Field = api.Field
type Action = api.Action
type Request = api.Request
type Target = api.Target
type Plan = api.Plan
type Start = api.Start
type Step = api.Step
type Job = api.Job
type Result = api.Result
type Progress = api.Progress

// maxProgress bounds the step events kept on one job, and progressJobs the jobs that
// carry them in a list, so the list stays far below the machine message limit.
const (
	maxProgress  = 64
	progressJobs = 5
)

// Backend implements control use cases. It never parses terminal output for results.
type Backend interface {
	Catalog() []Action
	Prepare(context.Context, Request) (Plan, error)
	Revision(context.Context) (string, error)
	Backup(context.Context, Plan, Target) error
	Apply(context.Context, Plan, Target, bool) (Result, error)
}

// JobScope prepares what the steps of one job share, such as SSH connections,
// and releases it when the job ends.
type JobScope interface {
	BeginJob(context.Context) (context.Context, func())
}

// TargetLocker excludes simultaneous writers controlling the same remote node.
type TargetLocker interface {
	Lock(context.Context, Plan, Target) (context.Context, func(), error)
}

// ResumeGuard verifies that persisted intent still permits reconciliation.
type ResumeGuard interface {
	CanResume(context.Context, Plan) error
}

// ApplyGuard checks external prerequisites before any step runs under the writer lock.
type ApplyGuard interface {
	BeforeApply(context.Context, Plan) error
}

// StateGuard identifies the local state that a job saved in BeforeApply. A job continues only
// while that state is still the current one.
type StateGuard interface {
	SavedState(context.Context, Plan) (string, error)
}

// Transient lists, per action, request values that are used once and never
// written to the journal, such as credentials that recovery does not replay.
type Transient interface {
	TransientValues() map[string][]string
}

// SnapshotRedactor replaces secrets in a plan snapshot before it is written.
// It must be idempotent and report whether it changed the snapshot.
type SnapshotRedactor interface {
	RedactSnapshot(json.RawMessage) (json.RawMessage, bool)
}
