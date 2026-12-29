# CLAUDE.md

Guidance for Claude (and humans) working in this repository.

> **Name:** **Arilbox** (an aril is the sealed seed pocket inside a pomegranate, like a container;
> box = container). The LXC backend package is called **`arilxc`** (aril + LXC).
> Product name in UI and docs: `Arilbox`. In code, paths and binaries: `arilbox` (lowercase).

## Precedence

**This file comes first.** Then `SPEC.md`, then the project skills in `.claude/skills/`. Installed
plugins (e.g. `ecc`: its commands, skills, agents and hooks) are general advice only: where they
conflict with this file, follow this file and say so briefly. Known conflicts:

- **Tests:** no `t.Parallel()` in integration tests; no `tt := tt` (unnecessary since Go 1.22);
  unexported helpers may be tested directly. Coverage targets do not justify mocking liblxc,
  netlink or ZFS; that code is covered by the `lxc_integration` tests.
- **Dependencies, tools and patterns:** only the stack in "Tech stack" below. A plugin suggesting a
  library, framework, linter or service is not a reason to add it.
- **Commands and processes:** the security rules below apply to everything a plugin proposes; no
  `sudo`, `apt`, network or ZFS changes outside the rules here.
- **Commits, pushes, PRs:** only when the user asks, in the style under "Commit style".
- **Hooks:** a plugin hook that blocks or nags (e.g. fact-forcing gates, cost warnings) is
  answered briefly; it never changes the task or these rules.

## What this project is

A self-hosted, Proxmox-like server management platform written in **Go**.

- **Containers:** system containers via **LXC**, called through the official **go-lxc** bindings.
  This is the core of v1.
- **Virtual machines (later):** **Cloud Hypervisor** on KVM. **No QEMU anywhere.**
- **Host OS:** **Debian 13** for development and v1.
- **Not used:** QEMU (as a hypervisor), Incus/LXD, libvirt, Docker daemon on the host.

The full specification is in [`SPEC.md`](./SPEC.md). Read it before making architectural changes.
If code and spec disagree, raise it — do not silently diverge. Update `SPEC.md` in the same change
when a design decision changes.

## Repository layout

```
arilbox/
├── go.mod                      # single Go module
├── CLAUDE.md
├── SPEC.md
├── cmd/
│   └── arilboxd/               # main binary `arilboxd` (systemd service)
├── internal/
│   ├── core/                   # shared types, errors, validators (names, sizes), config
│   ├── execx/                  # the ONLY place external programs are run
│   ├── hostinfo/               # static host facts from /proc and /etc
│   ├── tlsx/                   # self-signed cert generation, TLS server config
│   ├── arilxc/                 # ContainerBackend interface, types, Mock (pure Go)
│   │   └── lxcgo/              # LxcGo implementation via go-lxc (the only cgo code)
│   ├── vm/                     # VmBackend interface (stub in v1; Cloud Hypervisor later)
│   ├── storage/                # ZFS / dir storage pools, datasets, snapshots
│   ├── netx/                   # bridge + per-container network config
│   ├── containers/             # container service: validation, metadata, container jobs
│   ├── jobs/                   # job runner, steps, compensation, events
│   ├── catalog/                # app manifests (parse, validate, install jobs)
│   ├── auth/                   # users, argon2id, sessions, setup token, login rate limiter
│   ├── audit/                  # audit log writer
│   ├── api/                    # HTTP handlers, session checks, jobs, SSE, console, UI serving
│   └── db/                     # SQLite access + embedded migrations
├── web/                        # frontend (Svelte + Vite + TypeScript); embed.go embeds web/dist
├── catalog/                    # built-in app manifests (TOML)
├── packaging/                  # systemd unit, Debian packaging, LXC templates, dev config
├── scripts/                    # dev-setup and helper scripts
└── tests/                      # integration tests (build tag lxc_integration; need root + LXC)
```

## Current status

- **Milestone:** M6 (v1.x) — TOTP 2FA, API tokens, scheduled backups, metrics graphs (see `SPEC.md` §19). v1.0.0 is released (tag `v1.0.0`).
- Work milestone by milestone. Do not start features from a later milestone unless asked.
- When a milestone's acceptance criteria pass, update this line.

## Commands

```bash
# Build & check
go build ./...
go vet ./...
test -z "$(gofmt -l .)"            # formatting: must print nothing
staticcheck ./...
govulncheck ./...

# Unit + API tests (no root, no LXC needed — use the Mock backend)
go test -race ./...

# Integration tests (Debian 13 host with LXC installed, run as root, serially). GOCACHE keeps
# root-owned files out of your own Go build cache.
sudo -E env "PATH=$PATH" GOCACHE=/root/.cache/go-build go test -tags lxc_integration -p 1 -count=1 ./...
scripts/integration-test.sh               # the same for ./tests/, as one short command (asks for sudo)

# Frontend (Node 20.19+; Debian 13's nodejs/npm work)
cd web && npm ci                          # install exactly the locked dependencies
cd web && npm run check && npm test       # svelte-check (types, a11y) + Vitest
cd web && npm run build                   # outputs web/dist; rebuild arilboxd to embed it
cd web && npm run dev                     # dev server on :5173, proxies /api to arilboxd

# Run the daemon locally (dev config)
sudo -E env "PATH=$PATH" go run ./cmd/arilboxd --config packaging/dev-config.toml
```

`sudo` resets `PATH`, so pass it through with `env "PATH=$PATH"` or `go` will not be found.

## Development environment

Development and testing happen on a **Debian 13 (trixie) amd64** machine (a VM, or a USB/NVMe
install on the GPU machine), reached from VS Code over Remote-SSH. Never develop or run
integration tests on a production server.

### Host requirements

- APT sources must include `main contrib non-free non-free-firmware`; ZFS lives in `contrib`,
  NVIDIA in `non-free`.
- Packages:
  ```bash
  sudo apt install -y build-essential pkg-config git curl ca-certificates linux-headers-amd64 \
    lxc lxc-templates lxc-dev uidmap dnsmasq-base nftables iproute2 apparmor \
    zfs-dkms zfsutils-linux nodejs npm
  ```
  `lxc-dev` + `pkg-config` + `build-essential` are required to build `internal/arilxc/lxcgo`
  (cgo).
- **Go:** install the current stable release from go.dev into `/usr/local/go` (Debian's packaged
  Go may lag). Minimum is the version in `go.mod`. Add `/usr/local/go/bin` and `$HOME/go/bin`
  to `PATH`.
- Tools:
  ```bash
  go install honnef.co/go/tools/cmd/staticcheck@latest
  go install golang.org/x/vuln/cmd/govulncheck@latest
  ```
- Unprivileged containers: root owns subordinate IDs `100000-165535` and `/etc/lxc/default.conf`
  contains the matching `lxc.idmap` lines.
- Sanity checks: `lxc-checkconfig` shows nothing missing; `stat -fc %T /sys/fs/cgroup` prints
  `cgroup2fs`.

### Storage for development

- The dev ZFS dataset is **`tank/arilbox`** (pool `tank`, file-backed or on a spare disk).
  `packaging/dev-config.toml` must point at it:
  ```toml
  [[storage]]
  name = "local-zfs"
  type = "zfs"
  dataset = "tank/arilbox"
  ```
- Production defaults (`rpool/arilbox`, `/etc/arilbox/...`) stay in `SPEC.md` §16; do not
  hard-code dev paths in code.
- On the dual-boot GPU machine, other disks belong to Proxmox: never import, mount or modify
  pools or volume groups that are not `tank`.

### GPU

- GPU code paths must degrade cleanly when `capabilities.nvidia = false`; unit tests must not
  require a GPU.
- The GPU dev machine (RTX 3090, NVIDIA driver 550, nvidia-container-toolkit) is verified: the
  LXC NVIDIA hook from `SPEC.md` §10 works in unprivileged containers as specified.

### KVM

- Not needed for v1. For future Cloud Hypervisor work, `/dev/kvm` must exist.

## Test safety rules

- Integration tests create containers, datasets and snapshots **only** with the prefix
  `arilbox-test-` (e.g. `arilbox-test-create-01`) and only under `tank/arilbox/test/`.
- Tests must clean up everything they create, including on failure (`t.Cleanup`).
- Names generated by `internal/testutil` use the narrower prefix `arilbox-test-it-`; automatic
  leftover cleanup removes only those. Other `arilbox-test-*` containers (e.g. the developer's
  `arilbox-test-1`, `arilbox-test-gpu`) are never touched.
- The test network is bridge `arilbox-test-0`, subnet `10.89.0.1/24`, nftables table
  `ip arilbox_test`; tests delete them afterwards.
- Never stop, modify or delete a container, dataset or bridge that does not carry the test
  prefix — the dev machine may also hold the developer's own containers.
- Integration tests run serially (`-p 1`) and never in parallel (`t.Parallel()` is forbidden in
  them).

## Tech stack

| Area | Choice |
|---|---|
| Language | Go (current stable; minimum in `go.mod`) |
| HTTP | standard library `net/http` (method + path patterns in `ServeMux`) — no web framework |
| TLS | `crypto/tls` + `crypto/x509` (self-signed cert generated on first start) |
| JSON | `encoding/json` (requests decoded with `DisallowUnknownFields`) |
| TOML | `github.com/BurntSushi/toml` |
| Database | SQLite via `database/sql` + `modernc.org/sqlite` (pure Go); migrations embedded with `embed` |
| LXC | `github.com/lxc/go-lxc` (cgo, only in `internal/arilxc/lxcgo`) |
| Netlink | `github.com/vishvananda/netlink` (from M2) |
| IDs | `github.com/google/uuid` (UUIDv7) |
| Logging | `log/slog` (JSON handler in production) |
| Passwords | `golang.org/x/crypto/argon2` (argon2id) |
| Tests | `testing`, `net/http/httptest`; `github.com/google/go-cmp` for diffs |
| Frontend | Svelte + Vite + TypeScript, static build embedded with `embed` |

Do not add new dependencies casually. Prefer the standard library and the modules above.
Justify any new dependency in the commit message, and run `govulncheck` after adding one.

## Architecture rules

1. **Backends sit behind interfaces.** All container operations go through `ContainerBackend`
   (`internal/arilxc`), all VM operations through `VmBackend` (`internal/vm`). API code never
   runs external programs or calls go-lxc directly.
2. **Long operations are jobs.** Create, delete, snapshot, restore, install and update return a
   job ID immediately; progress is reported through the jobs API. Never block an HTTP request
   on a multi-second operation.
3. **`context.Context` everywhere.** Every function that does I/O, runs a command or waits takes
   `ctx` as its first parameter and respects cancellation and deadlines.
4. **No stray goroutines.** Every goroutine is owned by something with a lifetime (a job, the
   server, a request) and stops when its context is cancelled. Use `errgroup` or `sync.WaitGroup`;
   never fire-and-forget.
5. **Data volumes live outside container root filesystems** (separate ZFS datasets / directories)
   so updates, reinstalls and backups are safe.
6. **The daemon is the only writer** to LXC config, storage and the database. The UI and any
   future CLI talk to the daemon over the REST API.
7. **Containers are unprivileged by default.** Privileged containers are not supported in v1.
8. **Containers must never require KVM.** The future VM feature detects `/dev/kvm` at runtime
   and disables itself cleanly if absent.

## Security rules (non-negotiable)

- **Never pass user input through a shell.** External programs run only through
  `internal/execx`, with `exec.CommandContext` and separate arguments. No `sh -c`, no string-built
  commands.
- **Validate every identifier** with the shared validators in `internal/core`
  (container name regex: `^[a-z][a-z0-9-]{0,62}$`). Reject, don't sanitize.
- **No path traversal:** clean, resolve and check all paths stay inside their configured root.
- **No `panic` in non-test code** except for genuine programmer-error invariants, with a comment.
  The HTTP server has a recover middleware that logs and returns 500.
- **cgo only in `internal/arilxc/lxcgo`.** No `unsafe` package anywhere.
- Secrets (session keys, password hashes, API tokens, `secret` app settings) never appear in logs
  or API responses. Log them only as redacted `slog` values.
- App catalog manifests must pin images by digest (`@sha256:`); reject `:latest`.
- Exposed ports default to `internal`. Nothing is published to LAN or internet without an explicit
  user action.
- Run `go test -race` for all unit tests and `govulncheck` before each milestone is closed.

## Coding conventions

- `gofmt`, `go vet` and `staticcheck` must be clean.
- Exported identifiers get doc comments.
- Errors: wrap with `fmt.Errorf("...: %w", err)`; check with `errors.Is` / `errors.As`. Each
  package defines its sentinel or typed errors; `internal/api` maps them to HTTP status codes and
  stable error `code` strings (see `SPEC.md` §7).
- Keep interfaces small and defined where they are used.
- API JSON uses `snake_case` field tags. Timestamps are RFC 3339 UTC.
- No `init()` with side effects; no package-level mutable state.
- Tests: table-driven, next to the code (`*_test.go`); API tests use the `Mock` backend;
  real LXC only in `lxc_integration` tests.

## UI text and languages

v1 ships **English only**. Multilingual support (Arabic, Urdu, RTL) is **optional / future**,
but keep the UI ready for it:

- All user-visible strings go through the i18n helper (`t('key')`) with English in
  `web/src/i18n/en.json`. No hard-coded strings in components.
- Use CSS logical properties (`margin-inline-start`, not `margin-left`) so RTL can be added later.
- App catalog manifests may include `name.ar`, `name.ur`, etc.; v1 displays `en` and ignores others.

## What not to do

- Do not introduce QEMU (as a hypervisor), libvirt, Incus or LXD.
- Do not run the Docker daemon on the host. Apps that need containers-in-containers run
  Podman inside an unprivileged LXC container.
- Do not make the API listen on plain HTTP outside development mode.
- Do not change the REST API shape without updating `SPEC.md` (section 7).
- Do not commit generated files (`web/dist`, `web/node_modules/`, built binaries), SQLite
  databases or local configs.
- Do not run `apt`, change system networking, or create/destroy ZFS pools as part of normal
  work. If the environment is missing something, say what and stop.

## Commit style

Conventional commits: `feat(lxc): add snapshot support`, `fix(api): ...`, `docs(spec): ...`.
Keep commits focused; one logical change each.
