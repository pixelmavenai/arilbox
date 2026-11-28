---
name: run-command-safely
description: Use whenever Arilbox Go code needs to run an external program (zfs, zpool, ip, nft, nvidia-smi, dnsmasq, lxc-* tools). Defines the only allowed way to spawn processes — internal/execx, no shell, validated arguments, context timeouts and typed errors.
---

# Running external commands safely

Arilbox runs as root and passes user-supplied names to system tools. A single shell injection
or unvalidated argument is a host compromise. Every process spawn goes through
`internal/execx`; nothing else may call `exec.Command` or `exec.CommandContext`.

Container operations normally use go-lxc (`internal/arilxc/lxcgo`), not the `lxc-*` CLI. Use
the CLI tools only where go-lxc has no equivalent, and then through `execx`.

## The rules

1. **No shell, ever.** Never `sh -c`, `bash -c`, or a string that is later split. Build an
   argument slice with one element per argument.
2. **Allow-listed programs only.** Programs are a typed constant set, resolved to absolute paths
   once at daemon start with `exec.LookPath` (fail start-up if a required one is missing):
   `Zfs, Zpool, IP, Nft, NvidiaSmi, Dnsmasq, LxcCgroup`. Adding a program means adding a constant
   and saying why in the commit message.
3. **Only validated values become arguments.** User input reaches a command only as a validated
   type from `internal/core` (`ContainerName`, `SnapshotName`, `DatasetPath`, `VolumeName`,
   `BridgeName`, …). A raw `string` from a request never goes into `Args`.
4. **End options before positional values** with `--` where the tool supports it. Validators also
   reject values starting with `-`.
5. **Clean environment.** Set `cmd.Env` explicitly to
   `[]string{"PATH=/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C"}` (stable, parseable output). Add
   other variables explicitly per call if needed. Never inherit the daemon's environment.
6. **Always a deadline.** Use `exec.CommandContext` with a `context.WithTimeout`. Default 30 s;
   long operations (`zfs destroy -r`, image downloads) pass an explicit longer timeout. Set
   `cmd.WaitDelay` so a stuck child's pipes can't hang the daemon. On timeout return
   `ErrTimeout`.
7. **Bounded output.** Capture stdout/stderr into buffers capped at 1 MiB each (a limited writer).
   Never read unbounded output into memory.
8. **Typed errors.** Non-zero exit → `*execx.Error{Program, ExitCode, StderrTail}` where
   `StderrTail` is at most the last 2 KiB. Callers wrap it (`%w`) in their own errors; the API
   never returns raw stderr to the client, only a stable error `code` (details go to logs).
9. **Logging.** Log at debug with `slog`: program and the validated identifiers. Never log
   secrets. If an argument could hold a secret, pass it on stdin instead of argv (argv is visible
   in `ps`).

## Shape of the package (`internal/execx`)

```go
type Program int

const (
    Zfs Program = iota
    Zpool
    IP
    Nft
    NvidiaSmi
    Dnsmasq
    LxcCgroup
)

type Spec struct {
    Program Program
    Args    []string
    Timeout time.Duration
    Stdin   []byte
}

type Output struct {
    Stdout []byte
    Stderr []byte
}

// Runner is the interface the rest of the code depends on.
type Runner interface {
    Run(ctx context.Context, spec Spec) (Output, error)
}
```

- `Real` implements `Runner` with `exec.CommandContext` following the rules above.
- `Recorder` (tests) records every `Spec` and returns scripted outputs or errors.

## Write builders as pure functions

Split "what to run" from "running it", so argument building is unit-tested without root:

```go
func ZfsCreateSpec(ds core.DatasetPath, quota core.Bytes) execx.Spec {
    return execx.Spec{
        Program: execx.Zfs,
        Args:    []string{"create", "-o", "refquota=" + quota.String(), "--", ds.String()},
        Timeout: 30 * time.Second,
    }
}
```

## Checklist before finishing

- [ ] No `exec.Command`/`exec.CommandContext` outside `internal/execx`
      (`grep -rn "exec.Command" --include=*.go internal cmd`).
- [ ] Every argument from user input is a validated `core` type.
- [ ] A timeout is set and appropriate for the operation.
- [ ] Builder function has a table-driven test asserting the exact `Args` slice.
- [ ] A test shows hostile values (`"-rf"`, `"a;rm -rf /"`, `"../x"`, `"a\nb"`) are rejected by
      validation before any `Spec` is built.
- [ ] Error path maps to a stable error code; stderr is not exposed to API clients.
