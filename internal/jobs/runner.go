package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Options configures a Runner.
type Options struct {
	Logger            *slog.Logger
	Workers           int           // max concurrently running jobs (default 4)
	CompensateTimeout time.Duration // per compensation step (default 2m)
	Now               func() time.Time
}

// Runner executes jobs. Create it with NewRunner, call Start with the daemon's
// context, and Wait after that context is cancelled.
type Runner struct {
	store             Store
	log               *slog.Logger
	sem               chan struct{}
	compensateTimeout time.Duration
	now               func() time.Time

	mu      sync.Mutex
	base    context.Context
	closing bool
	active  map[string]*run // target -> run
	byID    map[string]*run
	wg      sync.WaitGroup
}

// run is the in-memory state of an active job.
type run struct {
	emitMu sync.Mutex // serializes emit so seq order == persist order == delivery order
	mu     sync.Mutex
	job    Job
	steps  []Step
	cancel context.CancelFunc
	seq    int64
	subs   map[chan Event]struct{}
}

// NewRunner returns a Runner persisting to store.
func NewRunner(store Store, opts Options) *Runner {
	if opts.Logger == nil {
		opts.Logger = slog.New(slog.DiscardHandler)
	}
	if opts.Workers <= 0 {
		opts.Workers = 4
	}
	if opts.CompensateTimeout <= 0 {
		opts.CompensateTimeout = 2 * time.Minute
	}
	if opts.Now == nil {
		opts.Now = func() time.Time { return time.Now().UTC() }
	}
	return &Runner{
		store:             store,
		log:               opts.Logger,
		sem:               make(chan struct{}, opts.Workers),
		compensateTimeout: opts.CompensateTimeout,
		now:               opts.Now,
		active:            make(map[string]*run),
		byID:              make(map[string]*run),
	}
}

// Recover marks jobs left queued or running by a previous daemon as failed
// with daemon_restarted (SPEC §8). Call it before Start.
func (r *Runner) Recover(ctx context.Context) (int, error) {
	return r.store.FailUnfinished(ctx, CodeDaemonRestarted, "The daemon restarted while this job was running", r.now())
}

// Start makes the runner accept jobs. Jobs run under ctx: cancelling it
// cancels every job (completed steps are still compensated).
func (r *Runner) Start(ctx context.Context) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.base = ctx
	context.AfterFunc(ctx, func() {
		r.mu.Lock()
		r.closing = true
		r.mu.Unlock()
	})
}

// Wait blocks until every job goroutine has finished. Call it after the
// Start context is cancelled.
func (r *Runner) Wait() { r.wg.Wait() }

// Busy reports whether target has an active (queued or running) job.
func (r *Runner) Busy(target string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.active[target]
	return ok
}

// Submit persists a new job and starts it. It fails with ErrTargetBusy if the
// target already has an active job.
func (r *Runner) Submit(ctx context.Context, spec Spec) (string, error) {
	if err := validateSpec(spec); err != nil {
		return "", err
	}
	id, err := uuid.NewV7()
	if err != nil {
		return "", fmt.Errorf("job id: %w", err)
	}
	job := Job{
		ID:        id.String(),
		Kind:      spec.Kind,
		Target:    spec.Target,
		Status:    StatusQueued,
		CreatedAt: r.now(),
		Steps:     make([]StepState, len(spec.Steps)),
	}
	for i, s := range spec.Steps {
		job.Steps[i] = StepState{ID: s.ID(), Label: s.Label(), Status: StepPending, Log: []string{}}
	}

	r.mu.Lock()
	switch {
	case r.base == nil:
		r.mu.Unlock()
		return "", ErrNotStarted
	case r.closing:
		r.mu.Unlock()
		return "", ErrShuttingDown
	}
	if _, busy := r.active[spec.Target]; busy {
		r.mu.Unlock()
		return "", fmt.Errorf("%w: %s", ErrTargetBusy, spec.Target)
	}
	jobCtx, cancel := context.WithCancel(r.base)
	ru := &run{job: job, steps: spec.Steps, cancel: cancel, subs: make(map[chan Event]struct{})}
	r.active[spec.Target] = ru
	r.byID[job.ID] = ru
	r.mu.Unlock()

	if err := r.store.CreateJob(ctx, job); err != nil {
		r.release(ru)
		cancel()
		return "", err
	}
	r.wg.Go(func() {
		defer cancel()
		defer r.release(ru)
		r.execute(jobCtx, ru)
	})
	return job.ID, nil
}

func validateSpec(spec Spec) error {
	if spec.Kind == "" || spec.Target == "" || len(spec.Steps) == 0 {
		return fmt.Errorf("%w: kind, target and steps are required", ErrInvalidSpec)
	}
	seen := make(map[string]bool, len(spec.Steps))
	for _, s := range spec.Steps {
		if s.ID() == "" || seen[s.ID()] {
			return fmt.Errorf("%w: step ids must be unique and non-empty (%q)", ErrInvalidSpec, s.ID())
		}
		seen[s.ID()] = true
	}
	return nil
}

func (r *Runner) release(ru *run) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active[ru.job.Target] == ru {
		delete(r.active, ru.job.Target)
	}
	delete(r.byID, ru.job.ID)
}

// Cancel cancels an active job. Completed steps are compensated.
func (r *Runner) Cancel(id string) error {
	r.mu.Lock()
	ru, ok := r.byID[id]
	r.mu.Unlock()
	if !ok {
		return fmt.Errorf("%w: %s", ErrNotActive, id)
	}
	ru.cancel()
	return nil
}

// Get returns a job: the live state if active, otherwise the stored one.
func (r *Runner) Get(ctx context.Context, id string) (Job, error) {
	r.mu.Lock()
	ru, ok := r.byID[id]
	r.mu.Unlock()
	if ok {
		ru.mu.Lock()
		defer ru.mu.Unlock()
		return cloneJob(ru.job), nil
	}
	return r.store.GetJob(ctx, id)
}

// List returns the most recent jobs, newest first.
func (r *Runner) List(ctx context.Context, limit int) ([]Job, error) {
	return r.store.ListJobs(ctx, limit)
}

func cloneJob(j Job) Job {
	steps := make([]StepState, len(j.Steps))
	for i, s := range j.Steps {
		s.Log = append([]string(nil), s.Log...)
		steps[i] = s
	}
	j.Steps = steps
	return j
}

// Ctx is passed to steps. It records log lines against the current step.
type Ctx struct {
	r    *Runner
	ru   *run
	step int
}

// JobID returns the running job's id.
func (c *Ctx) JobID() string { return c.ru.job.ID }

// Target returns the running job's target.
func (c *Ctx) Target() string { return c.ru.job.Target }

// Logf records a log line for the current step (shown in the UI). Never pass
// secrets.
func (c *Ctx) Logf(format string, args ...any) {
	c.r.logLine(c.ru, c.step, fmt.Sprintf(format, args...))
}

// persistCtx returns a context for bookkeeping writes that must happen even
// after the job's context is cancelled.
func persistCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
}

// emit assigns the next seq, persists and broadcasts an event. Caller must
// not hold ru.mu.
func (r *Runner) emit(ctx context.Context, ru *run, e Event) {
	ru.emitMu.Lock()
	defer ru.emitMu.Unlock()
	ru.mu.Lock()
	ru.seq++
	e.Seq = ru.seq
	e.Time = r.now()
	ru.mu.Unlock()

	pctx, cancel := persistCtx(ctx)
	defer cancel()
	if err := r.store.AppendEvent(pctx, ru.job.ID, e); err != nil {
		r.log.Error("persist job event", slog.String("job_id", ru.job.ID), slog.String("error", err.Error()))
	}

	ru.mu.Lock()
	defer ru.mu.Unlock()
	for ch := range ru.subs {
		select {
		case ch <- e:
		default:
			// Slow subscriber: drop it; Follow replays from the store.
			delete(ru.subs, ch)
			close(ch)
		}
	}
}

func (r *Runner) save(ctx context.Context, ru *run) {
	ru.mu.Lock()
	j := cloneJob(ru.job)
	ru.mu.Unlock()
	pctx, cancel := persistCtx(ctx)
	defer cancel()
	if err := r.store.SaveJob(pctx, j); err != nil {
		r.log.Error("persist job", slog.String("job_id", j.ID), slog.String("error", err.Error()))
	}
}

func (r *Runner) logLine(ru *run, step int, line string) {
	ru.mu.Lock()
	s := &ru.job.Steps[step]
	if len(s.Log) < maxStepLogLines {
		s.Log = append(s.Log, line)
	} else if len(s.Log) == maxStepLogLines {
		s.Log = append(s.Log, "… further lines omitted (see job events)")
	}
	stepID := s.ID
	ru.mu.Unlock()
	r.emit(context.Background(), ru, Event{Type: EventLog, Step: stepID, Message: line})
}

func (r *Runner) setStep(ctx context.Context, ru *run, i int, st StepStatus) {
	now := r.now()
	ru.mu.Lock()
	s := &ru.job.Steps[i]
	s.Status = st
	switch st {
	case StepRunning:
		s.StartedAt = &now
	default:
		s.FinishedAt = &now
	}
	id := s.ID
	ru.mu.Unlock()
	r.save(ctx, ru)
	typ := EventStepFinished
	if st == StepRunning {
		typ = EventStepStarted
	}
	r.emit(ctx, ru, Event{Type: typ, Step: id, Status: string(st)})
}

// execute runs a job to completion. It runs in the job's own goroutine.
func (r *Runner) execute(ctx context.Context, ru *run) {
	log := r.log.With(slog.String("job_id", ru.job.ID), slog.String("kind", string(ru.job.Kind)),
		slog.String("target", ru.job.Target))

	// Wait for a worker slot.
	select {
	case r.sem <- struct{}{}:
		defer func() { <-r.sem }()
	case <-ctx.Done():
		r.finish(ctx, ru, StatusCancelled, r.cancelCode(), "", "The job was cancelled before it started")
		return
	}

	now := r.now()
	ru.mu.Lock()
	ru.job.Status = StatusRunning
	ru.job.StartedAt = &now
	ru.mu.Unlock()
	r.save(ctx, ru)
	log.Info("job started")

	var (
		failErr  error
		failStep = -1
		done     = 0
	)
	for i, step := range ru.steps {
		if ctx.Err() != nil {
			failErr = ctx.Err()
			break
		}
		r.setStep(ctx, ru, i, StepRunning)
		err := runStep(ctx, step, &Ctx{r: r, ru: ru, step: i})
		if err != nil {
			r.logLine(ru, i, "Error: "+err.Error())
			r.setStep(ctx, ru, i, StepFailed)
			failErr, failStep = err, i
			log.Warn("job step failed", slog.String("step", step.ID()), slog.String("error", err.Error()))
			break
		}
		r.setStep(ctx, ru, i, StepSucceeded)
		done = i + 1
	}

	if failErr == nil {
		r.finish(ctx, ru, StatusSucceeded, "", "", "")
		log.Info("job succeeded")
		return
	}

	rollbackOK := r.compensate(ctx, ru, done)

	status, code, msg := StatusFailed, CodeStepFailed, ""
	stepID := ""
	if failStep >= 0 {
		stepID = ru.steps[failStep].ID()
		msg = ru.steps[failStep].Label() + " failed"
	}
	var coded CodedError
	switch {
	case ctx.Err() != nil && (failStep < 0 || errors.Is(failErr, context.Canceled) || errors.Is(failErr, ctx.Err())):
		status, code, msg = StatusCancelled, r.cancelCode(), "The job was cancelled"
	case errors.As(failErr, &coded):
		code, msg = coded.JobErrorCode(), coded.JobErrorMessage()
	}
	if !rollbackOK {
		code = CodeRollbackIncomplete
		msg += "; rollback incomplete, leftovers may remain (see job log)"
	}
	r.finish(ctx, ru, status, code, stepID, msg)
	log.Info("job finished", slog.String("status", string(status)), slog.String("code", code))
}

// runStep runs one step, converting a panic into an error so a buggy step
// can't take down the daemon or skip compensation.
func runStep(ctx context.Context, s Step, jc *Ctx) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("step %s panicked: %v", s.ID(), v)
		}
	}()
	return s.Run(ctx, jc)
}

func compensateStep(ctx context.Context, s Step, jc *Ctx) (err error) {
	defer func() {
		if v := recover(); v != nil {
			err = fmt.Errorf("compensation of %s panicked: %v", s.ID(), v)
		}
	}()
	return s.Compensate(ctx, jc)
}

// compensate undoes the first n (completed) steps in reverse order, each with
// a fresh context. It continues past failures and reports whether all
// compensations succeeded.
func (r *Runner) compensate(ctx context.Context, ru *run, n int) bool {
	ok := true
	for i := n - 1; i >= 0; i-- {
		step := ru.steps[i]
		jc := &Ctx{r: r, ru: ru, step: i}
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), r.compensateTimeout)
		jc.Logf("Rolling back")
		err := compensateStep(cctx, step, jc)
		cancel()
		if err != nil {
			ok = false
			jc.Logf("Rollback failed: %v", err)
			r.setStep(ctx, ru, i, StepCompensationFailed)
			r.log.Error("job compensation failed", slog.String("job_id", ru.job.ID),
				slog.String("step", step.ID()), slog.String("error", err.Error()))
			continue
		}
		r.setStep(ctx, ru, i, StepCompensated)
	}
	return ok
}

func (r *Runner) cancelCode() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.base != nil && r.base.Err() != nil {
		return CodeDaemonShutdown
	}
	return CodeCancelled
}

// finish records the final status, emits job_finished and closes subscribers.
// The target is freed first: anyone who sees the final status (Get, events)
// must be able to submit the next job for it at once. The job stays in byID
// until release, so Get and Follow keep working meanwhile.
func (r *Runner) finish(ctx context.Context, ru *run, st Status, code, step, msg string) {
	r.mu.Lock()
	if r.active[ru.job.Target] == ru {
		delete(r.active, ru.job.Target)
	}
	r.mu.Unlock()

	now := r.now()
	ru.mu.Lock()
	ru.job.Status = st
	ru.job.ErrorCode, ru.job.ErrorStep, ru.job.Error = code, step, msg
	ru.job.FinishedAt = &now
	ru.mu.Unlock()
	r.save(ctx, ru)
	r.emit(ctx, ru, Event{Type: EventJobFinished, Status: string(st), Code: code, Message: msg})

	ru.mu.Lock()
	for ch := range ru.subs {
		delete(ru.subs, ch)
		close(ch)
	}
	ru.mu.Unlock()
}

// subscribe registers a live event channel for an active job. ok is false if
// the job is not active (use the store).
func (r *Runner) subscribe(id string) (ch chan Event, unsubscribe func(), ok bool) {
	r.mu.Lock()
	ru, active := r.byID[id]
	r.mu.Unlock()
	if !active {
		return nil, func() {}, false
	}
	ch = make(chan Event, 256)
	ru.mu.Lock()
	ru.subs[ch] = struct{}{}
	ru.mu.Unlock()
	return ch, func() {
		ru.mu.Lock()
		defer ru.mu.Unlock()
		if _, still := ru.subs[ch]; still {
			delete(ru.subs, ch)
			close(ch)
		}
	}, true
}

// Follow calls fn for every event of job id with seq > afterSeq, first from
// the store and then live, until job_finished has been delivered, ctx ends or
// fn returns an error. It returns ErrNotFound for unknown jobs.
func (r *Runner) Follow(ctx context.Context, id string, afterSeq int64, fn func(Event) error) error {
	if _, err := r.Get(ctx, id); err != nil {
		return err
	}
	last := afterSeq
	deliver := func(e Event) (finished bool, err error) {
		if e.Seq <= last {
			return false, nil
		}
		if err := fn(e); err != nil {
			return false, err
		}
		last = e.Seq
		return e.Type == EventJobFinished, nil
	}
	for {
		// Subscribe before reading the store so nothing falls in between.
		ch, unsubscribe, live := r.subscribe(id)
		stored, err := r.store.Events(ctx, id, last)
		if err != nil {
			unsubscribe()
			return err
		}
		for _, e := range stored {
			if fin, err := deliver(e); err != nil || fin {
				unsubscribe()
				return err
			}
		}
		if !live {
			// Not active and job_finished not stored: a job failed by Recover
			// always has one, so this means the stream is complete as stored.
			return nil
		}
		for open := true; open; {
			select {
			case <-ctx.Done():
				unsubscribe()
				return ctx.Err()
			case e, ok := <-ch:
				if !ok {
					open = false // finished or dropped as slow: replay from store
					break
				}
				if fin, err := deliver(e); err != nil || fin {
					unsubscribe()
					return err
				}
			}
		}
		unsubscribe()
	}
}
