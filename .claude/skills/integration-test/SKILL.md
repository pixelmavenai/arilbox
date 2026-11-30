---
name: integration-test
description: Use when writing or running Arilbox tests that touch real LXC containers, ZFS datasets, bridges or the GPU (build tag lxc_integration). Enforces the test-name prefix, cleanup, serial runs and safe skipping so tests never harm the developer's machine.
---

# Writing integration tests

Integration tests prove Arilbox works on a real Debian 13 host: real containers, real ZFS, real
networking, and the GPU when present. They run as root on the developer's own machine, which may
also hold the developer's own containers and a Proxmox install on other disks. **Safety comes
first.**

## The non-negotiable rules (from CLAUDE.md)

1. **Names:** every container, dataset and snapshot a test creates starts with
   **`arilbox-test-`**. Datasets live only under **`tank/arilbox/test/`**.
2. **Never touch anything else.** No test may stop, change or delete a container, dataset,
   bridge or pool without the prefix, even "to clean up".
3. **Always clean up**, including when the test fails or panics: register cleanup with
   `t.Cleanup` immediately after creating something.
4. **Serial only:** run with `-p 1`; never call `t.Parallel()` in these tests.

## File setup

Every integration test file starts with the build tag, so normal `go test ./...` never runs it:

```go
//go:build lxc_integration

package lxcgo_test
```

Run them with:

```bash
sudo -E env "PATH=$PATH" go test -tags lxc_integration -p 1 -count=1 ./...
```

## Shared helpers (put them in `internal/testutil`, also behind the build tag)

```go
// RequireRoot skips the test when not running as root.
func RequireRoot(t *testing.T) {
    t.Helper()
    if os.Geteuid() != 0 {
        t.Skip("integration test needs root")
    }
}

// TestName returns a unique, valid container name with the required prefix.
func TestName(t *testing.T) string // e.g. "arilbox-test-create-7f3a"; ≤ 63 chars, lowercase

// MustBeTestName panics if a name lacks the prefix. Every cleanup/destroy helper calls it
// first, so a bug can never destroy a real container.
func MustBeTestName(name string)
```

Also provide:
- `RequireLXC(t)`: skip if LXC isn't usable (e.g. `lxc-checkconfig` missing).
- `RequireZFS(t)`: skip if `tank/arilbox/test` can't be created.
- `RequireGPU(t)`: skip unless `capabilities.nvidia` is true.
- `CleanLeftovers(t)`: at the start of a run, remove leftovers **with the prefix only** from
  earlier crashed runs, and log what it removed.

Skipping is fine and expected on machines without the needed hardware; failing is not.

## Pattern for a test

```go
func TestCreateStartDestroy(t *testing.T) {
    testutil.RequireRoot(t)
    testutil.RequireLXC(t)

    ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
    t.Cleanup(cancel)

    b := newBackend(t)            // real LxcGo backend with test config
    name := testutil.TestName(t)

    if err := b.Create(ctx, specFor(name)); err != nil {
        t.Fatalf("create: %v", err)
    }
    t.Cleanup(func() { testutil.DestroyContainer(t, b, name) }) // stop + destroy, prefix-checked

    if err := b.Start(ctx, name); err != nil {
        t.Fatalf("start: %v", err)
    }
    // assert: state RUNNING, has IPv4 within deadline, uid_map shows 0 100000 65536, ...
}
```

- Cleanup helpers use their **own** fresh context with a timeout, so cleanup still runs after
  the test's context expired.
- Cleanup treats "already gone" as success and logs (doesn't fail) other cleanup errors, then
  reports them at the end with `t.Errorf`.

## What to cover

| Area | Must test |
|---|---|
| Containers | create → start → has IPv4 → reaches internet → stop → destroy; unprivileged (`uid_map`) |
| Config | limits applied (`memory.max`, `cpu.max` visible in the container's cgroup) |
| Failure paths | a job failing mid-way leaves **no** leftovers (container, dataset, volume) |
| Snapshots (M4) | snapshot → change a file → restore → original content back |
| Network (M2) | container gets an address from Arilbox's bridge, not `lxcbr0` |
| GPU (M5) | `nvidia-smi` works inside a GPU container; skipped without a GPU |

## Keep them practical

- Reuse one container across subtests (`t.Run`) when the subtests don't change its state, to save
  time; create a fresh one when they do.
- The first run downloads the Debian image; later runs use the cache. Allow for that in timeouts.
- Print useful context on failure: the container's LXC log tail and the job's step log.

## Checklist before finishing

- [ ] File has `//go:build lxc_integration`.
- [ ] All names come from `TestName`; all destroys go through prefix-checked helpers.
- [ ] Every created object has a `t.Cleanup` registered right after creation.
- [ ] No `t.Parallel()`.
- [ ] Skips (not failures) when root/LXC/ZFS/GPU are missing.
- [ ] After a run, `lxc-ls -f` and `zfs list -r tank/arilbox/test` show no leftovers.
