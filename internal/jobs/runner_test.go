package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/pixelmavenai/arilbox/internal/db"
)

func newStore(t *testing.T) (*SQLStore, *sql.DB) {
	t.Helper()
	conn, err := db.OpenMemory(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return NewSQLStore(conn), conn
}

func newRunner(t *testing.T) (*Runner, *SQLStore, context.CancelFunc) {
	t.Helper()
	store, _ := newStore(t)
	r := NewRunner(store, Options{Workers: 2, CompensateTimeout: 5 * time.Second})
	ctx, cancel := context.WithCancel(context.Background())
	r.Start(ctx)
	t.Cleanup(func() {
		cancel()
		r.Wait()
	})
	return r, store, cancel
}

// trace records step runs and compensations in order.
type trace struct {
	mu  sync.Mutex
	ops []string
}

func (tr *trace) add(op string) {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	tr.ops = append(tr.ops, op)
}

func (tr *trace) get() []string {
	tr.mu.Lock()
	defer tr.mu.Unlock()
	return slices.Clone(tr.ops)
}

type stepOpts struct {
	runErr  error
	compErr error
	block   chan struct{} // Run waits for this or ctx
	panics  bool
}

func tstep(tr *trace, id string, o stepOpts) Step {
	return StepFunc{
		StepID:    id,
		StepLabel: "Label " + id,
		RunFn: func(ctx context.Context, jc *Ctx) error {
			tr.add("run:" + id)
			jc.Logf("running %s", id)
			if o.panics {
				panic("boom in " + id)
			}
			if o.block != nil {
				select {
				case <-o.block:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return o.runErr
		},
		CompensateFn: func(ctx context.Context, jc *Ctx) error {
			if ctx.Err() != nil {
				return fmt.Errorf("compensation got dead context: %w", ctx.Err())
			}
			tr.add("undo:" + id)
			return o.compErr
		},
	}
}

func waitDone(t *testing.T, r *Runner, id string) (Job, []Event) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var events []Event
	if err := r.Follow(ctx, id, 0, func(e Event) error {
		events = append(events, e)
		return nil
	}); err != nil {
		t.Fatalf("Follow: %v", err)
	}
	j, err := r.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return j, events
}

func stepStatuses(j Job) []StepStatus {
	var out []StepStatus
	for _, s := range j.Steps {
		out = append(out, s.Status)
	}
	return out
}

func TestHappyPath(t *testing.T) {
	r, store, _ := newRunner(t)
	tr := &trace{}
	id, err := r.Submit(context.Background(), Spec{
		Kind: "test.ok", Target: "web",
		Steps: []Step{tstep(tr, "a", stepOpts{}), tstep(tr, "b", stepOpts{})},
	})
	if err != nil {
		t.Fatal(err)
	}
	j, events := waitDone(t, r, id)
	if j.Status != StatusSucceeded || j.ErrorCode != "" || j.StartedAt == nil || j.FinishedAt == nil {
		t.Fatalf("job = %+v", j)
	}
	if diff := cmp.Diff([]string{"run:a", "run:b"}, tr.get()); diff != "" {
		t.Errorf("ops (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff([]StepStatus{StepSucceeded, StepSucceeded}, stepStatuses(j)); diff != "" {
		t.Errorf("steps (-want +got):\n%s", diff)
	}
	if got := j.Steps[0].Log; len(got) != 1 || got[0] != "running a" {
		t.Errorf("step log = %q", got)
	}

	var types []string
	for i, e := range events {
		if e.Seq != int64(i+1) {
			t.Errorf("event %d has seq %d", i, e.Seq)
		}
		types = append(types, string(e.Type)+":"+e.Step)
	}
	want := []string{"step_started:a", "log:a", "step_finished:a", "step_started:b", "log:b", "step_finished:b", "job_finished:"}
	if diff := cmp.Diff(want, types); diff != "" {
		t.Errorf("events (-want +got):\n%s", diff)
	}

	stored, err := store.GetJob(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(j, stored); diff != "" {
		t.Errorf("stored job differs from live (-live +stored):\n%s", diff)
	}
	if r.Busy("web") {
		t.Error("target still busy after job finished")
	}
}

func TestFailureAtEachStep(t *testing.T) {
	ids := []string{"s1", "s2", "s3"}
	for fail := range ids {
		t.Run(ids[fail], func(t *testing.T) {
			r, _, _ := newRunner(t)
			tr := &trace{}
			var steps []Step
			for i, id := range ids {
				o := stepOpts{}
				if i == fail {
					o.runErr = errors.New("injected")
				}
				steps = append(steps, tstep(tr, id, o))
			}
			jid, err := r.Submit(context.Background(), Spec{Kind: "test.fail", Target: "t", Steps: steps})
			if err != nil {
				t.Fatal(err)
			}
			j, _ := waitDone(t, r, jid)

			var want []string
			for i := 0; i <= fail; i++ {
				want = append(want, "run:"+ids[i])
			}
			for i := fail - 1; i >= 0; i-- {
				want = append(want, "undo:"+ids[i])
			}
			if diff := cmp.Diff(want, tr.get()); diff != "" {
				t.Errorf("ops (-want +got):\n%s", diff)
			}
			if j.Status != StatusFailed || j.ErrorCode != CodeStepFailed || j.ErrorStep != ids[fail] {
				t.Errorf("job status=%s code=%s step=%s", j.Status, j.ErrorCode, j.ErrorStep)
			}
			if j.Error != "Label "+ids[fail]+" failed" {
				t.Errorf("job error = %q", j.Error)
			}
			for i, s := range j.Steps {
				var want StepStatus
				switch {
				case i < fail:
					want = StepCompensated
				case i == fail:
					want = StepFailed
				default:
					want = StepPending
				}
				if s.Status != want {
					t.Errorf("step %s status = %s, want %s", s.ID, s.Status, want)
				}
			}
			if last := j.Steps[fail].Log; len(last) == 0 || last[len(last)-1] != "Error: injected" {
				t.Errorf("failed step log = %q", last)
			}
		})
	}
}

func TestCompensationFailureContinues(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{
		tstep(tr, "a", stepOpts{}),
		tstep(tr, "b", stepOpts{compErr: errors.New("cannot undo b")}),
		tstep(tr, "c", stepOpts{runErr: errors.New("c broke")}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := waitDone(t, r, jid)
	if diff := cmp.Diff([]string{"run:a", "run:b", "run:c", "undo:b", "undo:a"}, tr.get()); diff != "" {
		t.Errorf("ops (-want +got):\n%s", diff)
	}
	if j.ErrorCode != CodeRollbackIncomplete || j.Status != StatusFailed {
		t.Errorf("status=%s code=%s", j.Status, j.ErrorCode)
	}
	if diff := cmp.Diff([]StepStatus{StepCompensated, StepCompensationFailed, StepFailed}, stepStatuses(j)); diff != "" {
		t.Errorf("steps (-want +got):\n%s", diff)
	}
}

func TestCancelMidJob(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	block := make(chan struct{})
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{
		tstep(tr, "a", stepOpts{}),
		tstep(tr, "b", stepOpts{block: block}),
		tstep(tr, "c", stepOpts{}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return slices.Contains(tr.get(), "run:b") })
	if err := r.Cancel(jid); err != nil {
		t.Fatal(err)
	}
	j, _ := waitDone(t, r, jid)
	if j.Status != StatusCancelled || j.ErrorCode != CodeCancelled {
		t.Errorf("status=%s code=%s", j.Status, j.ErrorCode)
	}
	if diff := cmp.Diff([]string{"run:a", "run:b", "undo:a"}, tr.get()); diff != "" {
		t.Errorf("ops (-want +got):\n%s", diff)
	}
	if err := r.Cancel(jid); !errors.Is(err, ErrNotActive) {
		t.Errorf("second Cancel error = %v, want ErrNotActive", err)
	}
}

func TestShutdownCancelsWithDaemonShutdown(t *testing.T) {
	r, _, cancel := newRunner(t)
	tr := &trace{}
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{
		tstep(tr, "a", stepOpts{}),
		tstep(tr, "b", stepOpts{block: make(chan struct{})}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return slices.Contains(tr.get(), "run:b") })
	cancel()
	r.Wait()
	j, err := r.Get(context.Background(), jid)
	if err != nil {
		t.Fatal(err)
	}
	if j.Status != StatusCancelled || j.ErrorCode != CodeDaemonShutdown {
		t.Errorf("status=%s code=%s", j.Status, j.ErrorCode)
	}
	if !slices.Contains(tr.get(), "undo:a") {
		t.Error("completed step not compensated on shutdown")
	}
	if _, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "x", Steps: []Step{tstep(tr, "z", stepOpts{})}}); !errors.Is(err, ErrShuttingDown) {
		t.Errorf("Submit after shutdown error = %v, want ErrShuttingDown", err)
	}
}

func TestTargetBusy(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	block := make(chan struct{})
	first, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "web", Steps: []Step{tstep(tr, "a", stepOpts{block: block})}})
	if err != nil {
		t.Fatal(err)
	}
	if !r.Busy("web") {
		t.Error("Busy(web) = false while job active")
	}
	_, err = r.Submit(context.Background(), Spec{Kind: "k", Target: "web", Steps: []Step{tstep(tr, "b", stepOpts{})}})
	if !errors.Is(err, ErrTargetBusy) {
		t.Fatalf("second Submit error = %v, want ErrTargetBusy", err)
	}
	other, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "db", Steps: []Step{tstep(tr, "c", stepOpts{})}})
	if err != nil {
		t.Fatalf("other target Submit: %v", err)
	}
	if j, _ := waitDone(t, r, other); j.Status != StatusSucceeded {
		t.Errorf("other target job = %s", j.Status)
	}
	close(block)
	if j, _ := waitDone(t, r, first); j.Status != StatusSucceeded {
		t.Errorf("first job = %s", j.Status)
	}
	if _, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "web", Steps: []Step{tstep(tr, "d", stepOpts{})}}); err != nil {
		t.Errorf("Submit after first finished: %v", err)
	}
}

func TestWorkerLimit(t *testing.T) {
	r, _, _ := newRunner(t) // 2 workers
	tr := &trace{}
	block := make(chan struct{})
	var ids []string
	for i := range 3 {
		id, err := r.Submit(context.Background(), Spec{Kind: "k", Target: fmt.Sprintf("t%d", i),
			Steps: []Step{tstep(tr, fmt.Sprintf("s%d", i), stepOpts{block: block})}})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	waitFor(t, func() bool { return len(tr.get()) == 2 })
	time.Sleep(50 * time.Millisecond)
	if n := len(tr.get()); n != 2 {
		t.Fatalf("%d jobs running, want 2 (worker limit)", n)
	}
	queued := 0
	for _, id := range ids {
		if j, _ := r.Get(context.Background(), id); j.Status == StatusQueued {
			queued++
		}
	}
	if queued != 1 {
		t.Errorf("%d queued jobs, want 1", queued)
	}
	close(block)
	for _, id := range ids {
		if j, _ := waitDone(t, r, id); j.Status != StatusSucceeded {
			t.Errorf("job %s = %s", id, j.Status)
		}
	}
}

func TestStepPanicIsFailure(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{
		tstep(tr, "a", stepOpts{}), tstep(tr, "b", stepOpts{panics: true}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := waitDone(t, r, jid)
	if j.Status != StatusFailed || j.ErrorStep != "b" {
		t.Errorf("status=%s step=%s", j.Status, j.ErrorStep)
	}
	if !slices.Contains(tr.get(), "undo:a") {
		t.Error("step a not compensated after panic in b")
	}
}

type codedErr struct{}

func (codedErr) Error() string           { return "no network: detail" }
func (codedErr) JobErrorCode() string    { return "no_network" }
func (codedErr) JobErrorMessage() string { return "The container got no IP address" }

func TestCodedError(t *testing.T) {
	r, _, _ := newRunner(t)
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{
		tstep(&trace{}, "a", stepOpts{runErr: fmt.Errorf("start: %w", codedErr{})}),
	}})
	if err != nil {
		t.Fatal(err)
	}
	j, _ := waitDone(t, r, jid)
	if j.ErrorCode != "no_network" || j.Error != "The container got no IP address" {
		t.Errorf("code=%q msg=%q", j.ErrorCode, j.Error)
	}
}

func TestSubmitValidation(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	tests := map[string]Spec{
		"no steps":     {Kind: "k", Target: "t"},
		"no target":    {Kind: "k", Steps: []Step{tstep(tr, "a", stepOpts{})}},
		"no kind":      {Target: "t", Steps: []Step{tstep(tr, "a", stepOpts{})}},
		"duplicate id": {Kind: "k", Target: "t", Steps: []Step{tstep(tr, "a", stepOpts{}), tstep(tr, "a", stepOpts{})}},
	}
	for name, spec := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := r.Submit(context.Background(), spec); !errors.Is(err, ErrInvalidSpec) {
				t.Errorf("error = %v, want ErrInvalidSpec", err)
			}
		})
	}
	unstarted := NewRunner(r.store, Options{})
	if _, err := unstarted.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{tstep(tr, "a", stepOpts{})}}); !errors.Is(err, ErrNotStarted) {
		t.Errorf("unstarted Submit error = %v, want ErrNotStarted", err)
	}
}

func TestFollowResumesAfterSeqAndUnknownJob(t *testing.T) {
	r, _, _ := newRunner(t)
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{tstep(&trace{}, "a", stepOpts{})}})
	if err != nil {
		t.Fatal(err)
	}
	_, all := waitDone(t, r, jid)
	var resumed []Event
	if err := r.Follow(context.Background(), jid, 2, func(e Event) error {
		resumed = append(resumed, e)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff(all[2:], resumed); diff != "" {
		t.Errorf("resumed events (-want +got):\n%s", diff)
	}
	if err := r.Follow(context.Background(), "nope", 0, func(Event) error { return nil }); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown job error = %v, want ErrNotFound", err)
	}
}

func TestFollowLiveAndStopsOnFnError(t *testing.T) {
	r, _, _ := newRunner(t)
	block := make(chan struct{})
	jid, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "t", Steps: []Step{tstep(&trace{}, "a", stepOpts{block: block})}})
	if err != nil {
		t.Fatal(err)
	}
	stop := errors.New("client gone")
	got := make(chan error, 1)
	go func() {
		got <- r.Follow(context.Background(), jid, 0, func(e Event) error {
			if e.Type == EventLog {
				return stop
			}
			return nil
		})
	}()
	select {
	case err := <-got:
		if !errors.Is(err, stop) {
			t.Errorf("Follow error = %v, want fn error", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Follow did not return")
	}
	close(block)
	waitDone(t, r, jid)
}

func TestRecover(t *testing.T) {
	store, _ := newStore(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)
	mk := func(id string, st Status) {
		j := Job{ID: id, Kind: "k", Target: id, Status: st, CreatedAt: now,
			Steps: []StepState{{ID: "a", Status: StepRunning, Log: []string{}}}}
		if err := store.CreateJob(ctx, j); err != nil {
			t.Fatal(err)
		}
	}
	mk("j-running", StatusRunning)
	mk("j-queued", StatusQueued)
	mk("j-done", StatusSucceeded)

	r := NewRunner(store, Options{Now: func() time.Time { return now.Add(time.Hour) }})
	n, err := r.Recover(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Recover = %d, %v; want 2", n, err)
	}
	for id, want := range map[string]Status{"j-running": StatusFailed, "j-queued": StatusFailed, "j-done": StatusSucceeded} {
		j, err := store.GetJob(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Status != want {
			t.Errorf("%s status = %s, want %s", id, j.Status, want)
		}
		if want == StatusFailed {
			if j.ErrorCode != CodeDaemonRestarted || j.FinishedAt == nil || j.Steps[0].Status != StepFailed {
				t.Errorf("%s = %+v", id, j)
			}
			evs, _ := store.Events(ctx, id, 0)
			if len(evs) != 1 || evs[0].Type != EventJobFinished || evs[0].Code != CodeDaemonRestarted {
				t.Errorf("%s events = %+v", id, evs)
			}
		}
	}
	r.Start(ctx)
	var seen []EventType
	if err := r.Follow(ctx, "j-running", 0, func(e Event) error { seen = append(seen, e.Type); return nil }); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seen, []EventType{EventJobFinished}) {
		t.Errorf("Follow of recovered job = %v", seen)
	}
}

func TestListJobs(t *testing.T) {
	r, _, _ := newRunner(t)
	var ids []string
	for i := range 3 {
		id, err := r.Submit(context.Background(), Spec{Kind: "k", Target: fmt.Sprintf("t%d", i), Steps: []Step{tstep(&trace{}, "a", stepOpts{})}})
		if err != nil {
			t.Fatal(err)
		}
		waitDone(t, r, id)
		ids = append(ids, id)
	}
	list, err := r.List(context.Background(), 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 || list[0].ID != ids[2] || list[1].ID != ids[1] {
		t.Errorf("List(2) ids = %v, want newest first %v", []string{list[0].ID, list[1].ID}, []string{ids[2], ids[1]})
	}
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// A job that reports a final status must already have released its target:
// clients (UI, tests) submit the next action as soon as they see "succeeded".
func TestTargetFreeOnceFinishedIsVisible(t *testing.T) {
	r, _, _ := newRunner(t)
	tr := &trace{}
	for i := range 50 {
		id, err := r.Submit(context.Background(), Spec{Kind: "k", Target: "web", Steps: []Step{tstep(tr, "a", stepOpts{})}})
		if err != nil {
			t.Fatalf("round %d: Submit: %v", i, err)
		}
		// Poll without sleeping so the window between "status final" and
		// "target released" is hit if it exists.
		deadline := time.Now().Add(10 * time.Second)
		for {
			j, err := r.Get(context.Background(), id)
			if err == nil && j.Status.Finished() {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("round %d: job did not finish", i)
			}
			runtime.Gosched()
		}
		if r.Busy("web") {
			t.Fatalf("round %d: target still busy after the job reported a final status", i)
		}
	}
}
