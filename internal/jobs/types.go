// Package jobs runs long operations (create, start, stop, delete, …) as
// asynchronous jobs made of named steps with compensation (SPEC §8). Jobs and
// their progress events are persisted; one job may be active per target.
package jobs

import (
	"context"
	"errors"
	"time"
)

// Kind names what a job does, e.g. "container.create".
type Kind string

// Status is a job's lifecycle state.
type Status string

// Job statuses.
const (
	StatusQueued    Status = "queued"
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
	StatusCancelled Status = "cancelled"
)

// Finished reports whether s is a terminal status.
func (s Status) Finished() bool {
	return s == StatusSucceeded || s == StatusFailed || s == StatusCancelled
}

// StepStatus is a step's lifecycle state.
type StepStatus string

// Step statuses.
const (
	StepPending            StepStatus = "pending"
	StepRunning            StepStatus = "running"
	StepSucceeded          StepStatus = "succeeded"
	StepFailed             StepStatus = "failed"
	StepCompensated        StepStatus = "compensated"
	StepCompensationFailed StepStatus = "compensation_failed"
)

// Stable job error codes (the UI translates by code).
const (
	CodeStepFailed         = "step_failed"
	CodeCancelled          = "cancelled"
	CodeDaemonShutdown     = "daemon_shutdown"
	CodeDaemonRestarted    = "daemon_restarted"
	CodeRollbackIncomplete = "rollback_incomplete"
)

// maxStepLogLines caps the log lines kept per step in the job record. All
// lines are still available as events.
const maxStepLogLines = 500

// StepState is the persisted state of one step.
type StepState struct {
	ID         string     `json:"id"`
	Label      string     `json:"label"`
	Status     StepStatus `json:"status"`
	StartedAt  *time.Time `json:"started_at,omitempty"`
	FinishedAt *time.Time `json:"finished_at,omitempty"`
	Log        []string   `json:"log"`
}

// Job is the persisted state of a job.
type Job struct {
	ID         string
	Kind       Kind
	Target     string
	Status     Status
	Steps      []StepState
	ErrorCode  string
	ErrorStep  string
	Error      string // English, safe to show; details are in step logs
	CreatedAt  time.Time
	StartedAt  *time.Time
	FinishedAt *time.Time
}

// EventType names a progress event.
type EventType string

// Event types sent over SSE (SPEC §7.5).
const (
	EventStepStarted  EventType = "step_started"
	EventLog          EventType = "log"
	EventStepFinished EventType = "step_finished"
	EventJobFinished  EventType = "job_finished"
)

// Event is one progress event of a job. Seq starts at 1 and increases by one.
type Event struct {
	Seq     int64     `json:"seq"`
	Type    EventType `json:"type"`
	Time    time.Time `json:"time"`
	Step    string    `json:"step,omitempty"`
	Status  string    `json:"status,omitempty"`
	Message string    `json:"message,omitempty"`
	Code    string    `json:"code,omitempty"`
}

// Step is one unit of work in a job.
type Step interface {
	// ID is a stable snake_case machine id, e.g. "create_rootfs".
	ID() string
	// Label is the English text shown in the UI.
	Label() string
	// Run performs the step. It must respect ctx.
	Run(ctx context.Context, jc *Ctx) error
	// Compensate undoes a completed Run. It gets a fresh context with its own
	// timeout and must tolerate partial state; nil means nothing to undo.
	Compensate(ctx context.Context, jc *Ctx) error
}

// StepFunc adapts functions to Step. A nil CompensateFn means nothing to undo.
type StepFunc struct {
	StepID       string
	StepLabel    string
	RunFn        func(ctx context.Context, jc *Ctx) error
	CompensateFn func(ctx context.Context, jc *Ctx) error
}

// ID implements Step.
func (s StepFunc) ID() string { return s.StepID }

// Label implements Step.
func (s StepFunc) Label() string { return s.StepLabel }

// Run implements Step.
func (s StepFunc) Run(ctx context.Context, jc *Ctx) error { return s.RunFn(ctx, jc) }

// Compensate implements Step.
func (s StepFunc) Compensate(ctx context.Context, jc *Ctx) error {
	if s.CompensateFn == nil {
		return nil
	}
	return s.CompensateFn(ctx, jc)
}

// Spec describes a job to submit.
type Spec struct {
	Kind   Kind
	Target string // usually a container name; one active job per target
	Steps  []Step
}

// CodedError lets a step error choose the job's error code and a safe message.
type CodedError interface {
	error
	JobErrorCode() string
	JobErrorMessage() string
}

// Errors returned by the runner and stores.
var (
	ErrNotFound     = errors.New("job not found")
	ErrTargetBusy   = errors.New("another job is active for this target")
	ErrShuttingDown = errors.New("job runner is shutting down")
	ErrNotStarted   = errors.New("job runner not started")
	ErrInvalidSpec  = errors.New("invalid job spec")
	ErrNotActive    = errors.New("job is not active")
)
