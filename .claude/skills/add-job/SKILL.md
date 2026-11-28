---
name: add-job
description: Use when adding or changing a long-running Arilbox operation in Go (create, delete, start, stop, snapshot, restore, app install/update/uninstall). Defines jobs as named steps with rollback, progress events, context cancellation and failure-path tests.
---

# Adding a job

Anything that can take more than about a second, or that changes several things on the host,
is a **job** (`SPEC.md` §8). The HTTP handler validates and returns `202 {"job_id": "…"}`
immediately; the job runner (`internal/jobs`) does the work and reports progress.

## Model

```go
type Spec struct {
    Kind   Kind          // e.g. KindContainerCreate, KindAppInstall
    Target string        // usually a container name; one active job per target
    Steps  []Step
}

type Step interface {
    // ID is a stable machine id, e.g. "create_rootfs". Never changes once shipped.
    ID() string
    // Label is the English text shown in the UI, e.g. "Creating root filesystem".
    Label() string
    Run(ctx context.Context, jc *Ctx) error
    // Compensate undoes this step's effect. Return nil if there is nothing to undo.
    Compensate(ctx context.Context, jc *Ctx) error
}
```

`jobs.Ctx` gives access to the backends (`arilxc.ContainerBackend`, storage, net), a logger that
records lines against the current step, and typed shared state between steps (e.g. a created
dataset path).

## Runner behaviour (already provided — don't re-implement)

- Persists the job (`queued → running → succeeded | failed | cancelled`) and each step's start,
  end and log lines in SQLite.
- Emits SSE events on `/api/v1/jobs/{id}/events`: `step_started`, `log`, `step_finished`,
  `job_finished`.
- **One active job per target**: a second request for the same target gets `409 target_busy`
  at the HTTP layer, before a job is created.
- Runs each job in its own goroutine with a `context.Context` cancelled on daemon shutdown or
  job cancel.
- On a step error: runs `Compensate` for the **already completed** steps in **reverse order**,
  using a fresh context with its own timeout (so rollback still happens after cancellation),
  then marks the job `failed` with the failing step id and a stable error code.
- On daemon restart: `running` jobs are marked `failed` with reason `daemon_restarted`.

## Writing steps well

1. **Validate before the job exists.** Name format, conflicts and capacity (RAM, disk, GPU) are
   checked in the HTTP handler and return 400/409. Steps assume valid input.
2. **Small and single-purpose.** One step = one host change (create dataset, write config,
   start container, run health check). This keeps compensation simple.
3. **Idempotent where possible.** `Run` checks whether its effect already exists;
   `Compensate` tolerates partial state (dataset already gone = success, not an error).
4. **Respect `ctx`.** Pass it to every backend call; check `ctx.Err()` between long waits.
   go-lxc calls block: wrap waits (e.g. "wait for IP") in loops that select on `ctx.Done()`.
5. **Compensation must not panic or hang.** Log and continue if an undo fails; the job error
   records "rollback incomplete" so the user can see leftovers.
6. **Never compensate data the job didn't create.** Pre-existing volumes are kept
   (`SPEC.md` §11.3).
7. **Use `run-command-safely`** for external programs and **`lxc-config`** for container config.

## Example: container create

| Step id | Run | Compensate |
|---|---|---|
| `create_dataset` | create `tank/arilbox/containers/<name>` | destroy it |
| `create_rootfs` | go-lxc `Create` with the download template | go-lxc `Destroy` |
| `apply_config` | `RenderConfig` + apply via go-lxc (`lxc-config`) | (removed with the container) |
| `create_volumes` | create + mount each requested volume | destroy volumes this job created |
| `start` (if requested) | go-lxc `Start`, wait for IP with `ctx` deadline | go-lxc `Stop` |

## Tests (required)

Using the `Mock` backend and `execx.Recorder`:

- [ ] Happy path: steps run in order, job `succeeded`, events emitted in order.
- [ ] **Failure at each step** (table-driven): inject an error at step *n*; assert steps
      *n-1 … 1* were compensated in reverse and nothing else was touched.
- [ ] Compensation failure is recorded and doesn't stop the other compensations.
- [ ] Context cancelled mid-job → job `cancelled`, completed steps compensated.
- [ ] Second job on the same target → `409 target_busy`.
- [ ] `go test -race` passes (the runner is concurrent).
- [ ] Integration (`lxc_integration`, `arilbox-test-*` names only): a real run leaves no
      leftovers after success-then-delete and after a forced failure.

## Checklist before finishing

- [ ] Step ids are stable `snake_case` and listed in the job's doc comment.
- [ ] The HTTP handler returns 202 only after validation passes.
- [ ] `SPEC.md` updated if a new job kind or step changes documented behaviour.
