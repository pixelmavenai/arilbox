---
name: lxc-backend
description: Use when writing or changing internal/arilxc/lxcgo, the go-lxc implementation of ContainerBackend (create, start, stop, destroy, wait for IP, snapshots, exec, limits). Covers safe go-lxc usage, blocking calls and contexts, unprivileged creation, error mapping and logging.
---

# Working on the go-lxc backend

`internal/arilxc/lxcgo` is the only code that talks to liblxc, through the official go-lxc
bindings (`github.com/lxc/go-lxc`). It implements the `ContainerBackend` interface from
`internal/arilxc` (`SPEC.md` §5.1). Everything above it (jobs, API) only sees the interface.

**Look up exact go-lxc signatures** on pkg.go.dev for the version pinned in `go.mod` before
using a function. Do not guess names or parameters; if go-lxc lacks something the spec needs,
stop and say so.

Related skills: `lxc-config` (what goes in the config), `run-command-safely` (if a CLI tool is
unavoidable), `add-job` (these calls run inside job steps), `integration-test` (how to test it).

## Rules

### 1. One container handle per operation, always released

```go
c, err := lxc.NewContainer(name.String(), b.lxcPath)
if err != nil {
    return fmt.Errorf("open container %s: %w", name, err)
}
defer c.Release()
```

- Never cache `*lxc.Container` across requests or jobs.
- `b.lxcPath` comes from config (default `lxc.DefaultConfigPath()`), never from user input.
- Check `c.Defined()` before acting; map "not defined" to `arilxc.ErrNotFound`.

### 2. go-lxc calls block and can't be cancelled

liblxc calls run to completion; a `context.Context` cannot interrupt them. So:

- Check `ctx.Err()` **before** starting each call.
- Prefer calls that take their own timeout (graceful shutdown, waiting for a state, waiting for
  IP addresses) and derive that timeout from the context deadline.
- **Never** run a go-lxc call in a goroutine just to "abandon" it on `ctx.Done()`: it keeps
  running and changing the host while the job thinks it stopped.
- Loops that wait (e.g. for an IP) select on `ctx.Done()` between short polls.

### 3. One operation per container at a time

The job runner already allows only one active job per container (`SPEC.md` §8). Don't add
parallel go-lxc calls on the same container inside a step (no `errgroup` over one container).
Different containers may be handled concurrently.

### 4. Unprivileged from the first byte

- The ID mapping (`lxc.idmap` items from `lxc-config`) must be set **before** the root
  filesystem is created, so the template unpacks files with shifted ownership. A container
  created without the mapping and "fixed" later is broken: destroy and recreate it.
- Never call anything that requires a privileged container.
- The integration test must confirm `/proc/self/uid_map` inside shows `0 100000 65536`.

### 5. Create with the download template

- Template: `download`, with distro / release / arch from the validated `CreateSpec` (only values
  from the allowed list in `SPEC.md` §5.5).
- Backing store: ZFS dataset under the configured pool (`SPEC.md` §6.2), or `dir` for dir pools.
  Confirm the go-lxc option names for backend and ZFS root in the docs.
- Creating needs network access the first time; failures there map to a clear
  `ErrTemplateDownload` error, not a generic one.

### 6. Starting and waiting for network

- After start, wait for `RUNNING`, then for an IPv4 address with a deadline (default 60 s,
  shorter if the context deadline is sooner).
- Timing out waiting for an IP is **not** a crash: return `ErrNoNetwork` so the job can report
  "started, but no IP yet", and let the caller decide whether to roll back.
- (DHCP on a fresh bridge can take several seconds; never assume an IP within 5 s.)

### 7. Stopping

- `Stop(ctx, name, timeout)`: try a graceful shutdown with the timeout first; if it doesn't stop
  in time, force-stop and record that it was forced in the job log.
- Stopping an already-stopped container is success (idempotent).

### 8. Errors

Map go-lxc errors (use `errors.Is` with its sentinel errors where they exist) to the
`internal/arilxc` errors the API understands, for example:

| Situation | Arilbox error | HTTP (via api) |
|---|---|---|
| Container doesn't exist | `ErrNotFound` | 404 |
| Name already defined | `ErrExists` | 409 |
| Must be stopped / running for this operation | `ErrWrongState` | 409 |
| Template download failed | `ErrTemplateDownload` | 500 with clear code |
| Anything else | wrapped with context (`%w`) | 500 |

Always wrap with the container name and operation: `fmt.Errorf("start %s: %w", name, err)`.

### 9. Logs for debugging

- Give each container a log file: `/var/log/arilbox/lxc/<name>.log`, at info level (debug only
  when the config enables it).
- When a start or create fails, read the last ~40 lines of that log into the job's step log, so
  the user sees why without opening a shell.
- Never log secrets or full environment values.

### 10. Snapshots and exec

- Snapshot names in Arilbox are user-visible and validated (`SnapshotName`). If go-lxc's
  snapshot API uses its own automatic names, keep a mapping (Arilbox name ↔ LXC snapshot) in the
  database, or use storage-level ZFS snapshots as `SPEC.md` §6.2 describes. Follow the spec; if
  it's ambiguous, stop and ask.
- `Exec` runs a fixed argument list inside the container (no shell string), with a timeout and
  bounded output, like `run-command-safely`.

## Checklist before finishing

- [ ] Every go-lxc handle is released (`defer c.Release()`).
- [ ] No goroutine wraps a blocking go-lxc call to escape a context.
- [ ] ID mapping applied before rootfs creation; integration test checks `uid_map`.
- [ ] Waits have deadlines and return typed errors.
- [ ] Errors mapped to `internal/arilxc` errors and wrapped with name + operation.
- [ ] Unit tests use the `Mock`; real behaviour covered by `lxc_integration` tests.
- [ ] `go vet`, `staticcheck` and `go test -race ./...` are clean.
