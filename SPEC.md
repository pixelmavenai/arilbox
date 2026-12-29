# Arilbox — Specification v1

Status: **Draft** · Product: **Arilbox** · Language: **Go** · LXC backend package: `arilxc` · Target host: **Debian 13**

---

## 1. Overview

Arilbox is a self-hosted server management platform, similar in spirit to Proxmox VE, built in Go.
It manages **LXC system containers** on a single Linux host through a web UI and a REST API, with
first-class **NVIDIA GPU sharing** and a **one-click app catalog**. Virtual machines via
**Cloud Hypervisor** (no QEMU) are planned for a later version and are designed for now.

### 1.1 Goals (v1)

- Manage unprivileged LXC containers: create, start, stop, restart, delete, console.
- Resource limits (CPU, memory, disk) per container.
- Snapshots and rollback.
- Storage on ZFS (preferred) or plain directories.
- Bridged networking with DHCP.
- Share an NVIDIA GPU with selected containers without installing drivers inside them.
- One-click app catalog (Ollama, Open WebUI, ComfyUI, Nextcloud, Cloudflare Tunnel).
- Secure single-admin web UI over HTTPS.

### 1.2 Non-goals (v1)

- Virtual machines (designed, not implemented — see §13).
- Multi-node clustering, HA, live migration.
- Multi-user roles and permissions (single admin only).
- Privileged containers.
- Multilingual UI — **optional / future** (see §15). v1 is English only, i18n-ready.
- Windows guests.

### 1.3 Hard constraints

- No QEMU, libvirt, Incus or LXD.
- Containers must work on hosts **without** KVM.
- Go for all platform code. Frontend in TypeScript.
- cgo is allowed **only** for liblxc via the official `go-lxc` bindings; everything else is pure Go.

---

## 2. Glossary

| Term | Meaning |
|---|---|
| **Container** | An unprivileged LXC system container (full Linux userspace, shared host kernel). |
| **Template** | A base root filesystem used to create containers (from images.linuxcontainers.org or built locally). |
| **Volume** | A persistent data area (ZFS dataset or directory) mounted into a container, separate from its rootfs. |
| **Snapshot** | A point-in-time copy of a container's rootfs and, optionally, its volumes. |
| **App** | A catalog entry described by a manifest; installing an app creates a container configured for it. |
| **Job** | An asynchronous long-running operation with an ID, status and progress log. |
| **Storage pool** | A configured backing store: a ZFS dataset root or a directory root. |

---

## 3. System requirements

| Item | Requirement |
|---|---|
| OS | Debian 13 (amd64) |
| Kernel | Debian 13 stock kernel; cgroups v2 (unified hierarchy) |
| Packages | `lxc` (its `liblxc-common` has the download template and the NVIDIA hook), `liblxc1t64`, `dnsmasq-base`, `nftables`, `apparmor`; `zfsutils-linux` for container storage (recommended by the package) |
| CPU | Any x86_64. VT-x / AMD-V **not** required for v1 |
| RAM | 2 GB minimum for the platform; more for workloads |
| GPU (optional) | NVIDIA with host driver installed + `nvidia-container-toolkit` (provides `nvidia-container-cli`) |
| Privileges | `arilboxd` runs as root (required to manage LXC, storage and networking) |

---

## 4. Architecture

```
┌───────────────────────────────────────────────────────────┐
│ Web UI (Svelte, static files served by arilboxd)           │
├───────────────────────────────────────────────────────────┤
│ arilboxd — Go daemon (net/http, goroutines)               │
│   api · auth · jobs · catalog · storage · net · gpu       │
│   SQLite (state)  ·  /etc/arilbox/config.toml             │
├─────────────────────────────┬─────────────────────────────┤
│ ContainerBackend (v1)       │ VmBackend (future)          │
│   LxcGo → go-lxc → liblxc   │   Cloud Hypervisor REST API │
│   (Mock for tests)          │   over Unix socket          │
├─────────────────────────────┴─────────────────────────────┤
│ Kernel: namespaces · cgroups v2 · AppArmor · (KVM, VFIO)  │
│ ZFS / dirs · Linux bridge · NVIDIA LXC hook               │
├───────────────────────────────────────────────────────────┤
│ Debian 13                                                 │
└───────────────────────────────────────────────────────────┘
```

### 4.1 Packages

One Go module (`go.mod` at the repo root). Application code lives under `internal/` so it cannot
be imported by other modules.

| Package | Responsibility |
|---|---|
| `cmd/arilboxd` | Binary `arilboxd`: config, startup checks, wiring, graceful shutdown |
| `internal/core` | Shared types, IDs, validators, config loading, common errors |
| `internal/execx` | The only place external programs are run (`os/exec` wrapper) |
| `internal/hostinfo` | Static host facts read from `/proc` and `/etc` (no external programs) |
| `internal/tlsx` | Self-signed certificate generation and the TLS 1.2+ server config |
| `internal/arilxc` | `ContainerBackend` interface, types, `Mock` for tests (pure Go) |
| `internal/arilxc/lxcgo` | `LxcGo` implementation using go-lxc (the only cgo code) |
| `internal/vm` | `VmBackend` interface (stub, returns `ErrUnsupported` in v1) |
| `internal/storage` | Storage pools, datasets/directories, quotas, snapshots |
| `internal/netx` | Bridge management and per-container network config |
| `internal/containers` | Container service: request validation, metadata of managed containers, container jobs |
| `internal/jobs` | Job runner, steps, compensation, persistence, events |
| `internal/catalog` | Manifest schema, validation, signature check, install/update/uninstall jobs |
| `internal/auth` | Users, argon2id password hashes, sessions, setup token, login rate limiter |
| `internal/audit` | Audit log writer (`audit_log` table) |
| `internal/api` | HTTP handlers (`net/http`), session checks, validation, error mapping, SSE, console WebSocket, UI serving |
| `internal/db` | SQLite access and embedded migrations |
| `web` | Svelte UI sources; the Go package embeds the build output (`web/dist`) |

---

## 5. Core components

### 5.1 ContainerBackend interface

```go
type ContainerBackend interface {
    List(ctx context.Context) ([]ContainerInfo, error)
    Info(ctx context.Context, name core.ContainerName) (ContainerInfo, error)
    Create(ctx context.Context, spec CreateSpec) error
    Start(ctx context.Context, name core.ContainerName) error
    Stop(ctx context.Context, name core.ContainerName, timeout time.Duration) error
    Kill(ctx context.Context, name core.ContainerName) error
    Destroy(ctx context.Context, name core.ContainerName) error
    SetLimits(ctx context.Context, name core.ContainerName, limits Limits) error // live + saved
    SetAutostart(ctx context.Context, name core.ContainerName, autostart bool) error
    Exec(ctx context.Context, name core.ContainerName, cmd []string) (ExecOutput, error)
    Console(ctx context.Context, name core.ContainerName, size TermSize) (Console, error)
}
```

- **Snapshots, volumes and disk quotas are not part of this interface** (decided in M4): the
  root filesystem and volumes are ZFS datasets owned by `internal/storage` (§6), so snapshots
  are `zfs snapshot`/`rollback`, orchestrated by container jobs. LXC only sees a plain
  directory rootfs and bind mounts. `CreateSpec.Mounts` carries the volumes' host paths and
  mount paths into the generated config.

- **v1 implementation:** `LxcGo`, using the official **go-lxc** bindings
  (`github.com/lxc/go-lxc`, maintained by the LXC project) to call liblxc directly:
  create (download template), start, stop, destroy, cgroup and config items, attach.
- go-lxc calls are blocking cgo calls: run them from the job's goroutine, never while holding
  a lock other requests need, and respect `ctx` deadlines around them.
- Operations on one container are serialized (one active job per target, §8).
- **Package split:** the interface, types and `Mock` live in `internal/arilxc` (pure Go); the
  go-lxc implementation lives in `internal/arilxc/lxcgo` and is imported only by `cmd/arilboxd`.
  Building it needs `lxc-dev` + `pkg-config` (cgo); API and job tests use `Mock` and never touch
  liblxc.
- **Tests:** `Mock` (in-memory) for API and job tests; real LXC only in integration tests
  (build tag `lxc_integration`).

`ContainerInfo` fields: `name`, `state` (`stopped|starting|running|stopping|frozen|error`),
`ipv4[]`, `ipv6[]`, `pid`, `cpu_usage_ns`, `memory_bytes`, `created_at`, `template`, `gpu` (bool),
`app_id` (optional).

### 5.2 Container naming

- Regex: `^[a-z][a-z0-9-]{0,62}$`, must not end in `-`.
- Unique per host. Reserved names: `arilbox`, `host`, `default`.
- Snapshot names: `^[a-z0-9][a-z0-9._-]{0,62}$`.

### 5.3 Container configuration

Each container gets an LXC config at `/var/lib/lxc/<name>/config` generated by the daemon from
`CreateSpec` + `Limits`. The daemon owns this file; manual edits may be overwritten.

The config is built as an ordered list of `{key, value}` items by a pure function
(`arilxc.RenderConfig`) and applied with go-lxc (`SetConfigItem` / `ClearConfigItem`, then
`SaveConfigFile`). The same list is what golden tests compare. Every item is set explicitly
**before** the root filesystem is created (so the ID mapping applies while the template unpacks)
and nothing depends on `/etc/lxc/default.conf` (liblxc does not load it when the config is set
first).

Rendered items:

```
lxc.uts.name = <name>
lxc.idmap = u 0 100000 65536
lxc.idmap = g 0 100000 65536
lxc.apparmor.profile = generated
lxc.apparmor.allow_nesting = 0
lxc.net.0.type = veth
lxc.net.0.link = <managed bridge>
lxc.net.0.flags = up
lxc.net.0.name = eth0
lxc.net.0.hwaddr = 00:16:3e:xx:xx:xx          # random digits filled in once by LXC
lxc.cgroup2.memory.max = <bytes | max>
lxc.cgroup2.memory.swap.max = <bytes>
lxc.cgroup2.cpu.max = <cores×100000 | max> 100000
lxc.cgroup2.pids.max = <n, default 4096>
lxc.start.auto = 0                            # the daemon does autostart itself (below)
lxc.log.file = <log_dir>/lxc/<name>.log
lxc.log.level = INFO
```

The download template appends `lxc.include` lines for LXC's own distro configs (e.g.
`/usr/share/lxc/config/debian.common.conf`, `…userns.conf`), which provide capability drops and
mounts. These are kept, but only `.conf` files directly in `/usr/share/lxc/config/` are allowed;
after create the daemon re-reads the config and fails (and cleans up) if any other include
appears or if the idmap, AppArmor profile or nesting value changed. Includes are read from the
saved config file itself, since liblxc expands them on load and does not report them as items.

**Autostart** is Arilbox metadata, not LXC's: `lxc.start.auto` is always 0, so Debian's
`lxc.service` never starts our containers (at boot it would run before the daemon has created the
bridge). The daemon starts every stopped autostart container itself, as ordinary start jobs,
after the bridge, storage and job runner are ready, skipping containers whose pool is
unavailable. It does this once per host boot: it records the kernel's boot ID
(`/proc/sys/kernel/random/boot_id`) in `<data_dir>/last-boot-id`, so a daemon restart or a
package upgrade does not start containers a user has stopped.

`nesting = true` (needed for Podman inside a container) sets `lxc.apparmor.allow_nesting = 1`
and the required `lxc.mount.auto` entries.

### 5.4 Resource limits

| Limit | Mechanism | v1 |
|---|---|---|
| CPU | `cpu.max` (quota/period) — expressed to users as number of cores | ✅ |
| Memory | `memory.max` | ✅ |
| Swap | `memory.swap.max` | ✅ |
| Disk | ZFS `refquota` on the container dataset; not enforced on `dir` pools | ✅ (ZFS) |
| Process count | `pids.max` | ✅ (default 4096) |
| Network bandwidth | — | ❌ later |

Limits can be changed on running containers where the kernel allows it.

### 5.5 Templates

- Source: `lxc-create -t download` (images.linuxcontainers.org) for `debian/13`, `ubuntu/24.04`,
  `almalinux/10`, `alpine/edge`. The API names releases by version; the image server lists Debian
  and Ubuntu by codename, so `debian/13` is fetched as `trixie` and `ubuntu/24.04` as `noble`.
- Downloaded images are cached by LXC.
- Platform-built template `app-runner-debian13-v1` (Debian 13 + Podman + NVIDIA container toolkit)
  is used by the app catalog (decided in M5; replaces the earlier distrobuilder plan, which needed
  `debootstrap` on the host). The daemon builds it itself, once, the first time an app is
  installed (job step `ensure_template`, or job `template.build`):
  1. a dataset `<pool>/templates/<name>` is mounted as the rootfs of a builder container
     `arilbox-build-<name>` (names with that prefix are reserved), created from `debian/13`
     with nesting;
  2. the builder is started and provisioned with commands run inside it (no shell): `apt-get`
     installs `podman`, `curl`, `ca-certificates` and, from NVIDIA's repository,
     `nvidia-container-toolkit-base`; a unit `arilbox-cdi.service` generates
     `/run/cdi/nvidia.yaml` at boot when `/dev/nvidia0` exists; package lists, `machine-id`
     and `/etc/hostname` are cleared so every clone gets its own identity;
  3. the builder is stopped, its distro config lines (`lxc.include`, `lxc.arch`) are recorded
     in the `templates` table, the dataset is snapshotted `@sealed` and unmounted, and the
     builder definition is removed.
  App containers are `zfs clone`s of `<name>@sealed` (seconds, little space); their LXC config is
  rendered as usual plus the recorded distro lines, with nothing downloaded. A failed build
  removes the builder and the dataset; one interrupted by a restart is cleaned up by the next
  build. A changed template gets a new version suffix, so existing clones keep their origin.

---

## 6. Storage

### 6.1 Pools

Configured in `/etc/arilbox/config.toml`:

```toml
[[storage]]
name = "local-zfs"
type = "zfs"
dataset = "rpool/arilbox"       # root dataset, created if missing

[[storage]]
name = "local-dir"
type = "dir"
path = "/var/lib/arilbox/storage"
```

### 6.2 Layout (ZFS)

```
rpool/arilbox/containers                 # canmount=off parent, created at startup if missing
rpool/arilbox/containers/<name>          # container rootfs, mountpoint=/var/lib/lxc/<name>/rootfs
rpool/arilbox/volumes/<name>/<volume>    # data volumes, mounted into containers (M4)
rpool/arilbox/templates/<template>       # prepared templates, snapshot @sealed (M5, §5.5)
```

- Arilbox creates and destroys the rootfs dataset itself (`zfs create -o mountpoint=…`); LXC
  then uses its plain `dir` backend at the default rootfs path. LXC's own ZFS backend is not used
  because go-lxc's `BackendStoreSpecs` handling frees the ZFS root string before liblxc reads it.
- On delete the dataset is destroyed first, then the LXC definition (LXC never removes a mounted
  filesystem).
- The daemon never creates or imports a zpool. A pool that cannot be prepared at startup (zpool
  not imported, `zfs` not installed, dataset creation failed) does not stop the daemon: it is
  marked unavailable with a short reason (shown by `GET /storage` and the Dashboard), and
  creating, installing or restoring on it fails with `storage_unavailable` until the daemon is
  restarted with the problem fixed. With no pool configured at all (the shipped config, §16),
  create and install fail the same way.

- Snapshots use one `zfs snapshot` over the rootfs dataset and, if requested, all volume datasets
  (one atomic point in time; crash-consistent for running containers). Restore is `zfs rollback`
  of every dataset that has the snapshot; restoring a snapshot that has newer ones needs
  `discard_newer` because ZFS destroys them (`zfs rollback -r`).
- `dir` pools use LXC `dir` backing; snapshots fall back to copying (slow, documented).
  Creating containers on `dir` pools returns `not_implemented` until a later milestone.

### 6.3 Volumes

- Dataset `<pool>/volumes/<container>/<volume>` with a size (ZFS `refquota`; 0 = no limit),
  mounted on the host at `<data_dir>/volumes/<container>/<volume>` (outside `/var/lib/lxc`, so
  deleting the LXC container never reaches into it). Its root directory is owned by the
  container's root user (host uid/gid 100000).
- Bind-mounted via `lxc.mount.entry = <host path> <path> none bind,create=dir 0 0`. Volume names
  match `^[a-z][a-z0-9-]{0,31}$`; mount paths are absolute, made of `[A-Za-z0-9._-]` components,
  without `.`/`..`, not `/` and not inside `/proc`, `/sys`, `/dev` or `/run`; at most 16 volumes,
  with unique names and mount paths that do not contain each other.
- Created with the container (M4; adding volumes to an existing container comes later).
- Survive container deletion if `keep_volumes=true` is passed to delete. A container created later
  with the same name and the same volume name adopts the kept volume and its data.

---

## 7. REST API (v1)

Base path: `/api/v1`. JSON in and out. Auth via session cookie (§12). Errors use:

```json
{ "error": { "code": "container_not_found", "message": "Container 'web' does not exist" } }
```

| Status | Used for |
|---|---|
| 200 / 201 | Success (synchronous) |
| 202 | Job accepted — body `{ "job_id": "..." }` |
| 400 | Validation error |
| 401 / 403 | Not logged in / CSRF failure |
| 404 | Not found |
| 409 | Conflict (name exists, wrong state) |
| 429 | Too many failed logins (`rate_limited`, with `Retry-After` in seconds) |
| 500 | Internal error (logged with request ID) |
| 503 | Daemon shutting down (`shutting_down`) |

Requests are decoded strictly: unknown fields, trailing data and bodies over 1 MiB are rejected
with `400 invalid_request`. Every mutating request (`POST`, `PATCH`, `PUT`, `DELETE`) must send
`X-Arilbox-Request: 1` (`403 csrf_failed` otherwise), unless it carries an API token. Every
endpoint except `GET /health`, `GET|POST /setup` and `POST /auth/login` needs a valid session or
API token (`401 unauthorized` otherwise); mutating endpoints are written to the audit log (§12).

**API tokens (M6).** `Authorization: Bearer arb_<43 characters>` authenticates like the session
of the token's user. If the header is present, the cookie is ignored: a bad, expired or revoked
token is `401 unauthorized` with `WWW-Authenticate: Bearer`. Requests with a token need no CSRF
header (browsers never add an `Authorization` header by themselves). Logout, password change,
API token management and 2FA settings need a browser session (`403 session_required` with a
token), so a leaked token cannot lock the owner out or create more tokens.

Stable error codes (the UI translates by code; never rename one):

| Code | Status | Meaning |
|---|---|---|
| `invalid_request` | 400 | Malformed body, unknown field, bad query parameter or field value |
| `invalid_name` | 400 | Container, snapshot or volume name, or volume mount path, is invalid (§5.2, §6.3) |
| `invalid_limits` | 400 | A limit is out of range, or a disk quota is below the space already used |
| `invalid_template` | 400 | Template not on the §5.5 allow-list |
| `storage_not_found` | 400 | Unknown storage pool |
| `storage_unavailable` | 409 | The pool could not be prepared at startup, or no pool is configured |
| `not_implemented` | 400 | Field or option belongs to a later milestone (e.g. `dir` storage pools) |
| `gpu_unavailable` | 400 | `gpu: true` but the host has no usable NVIDIA GPU (`capabilities.nvidia = false`) |
| `weak_password` | 400 | New password shorter than 12 characters, longer than 1024 bytes or not UTF-8 |
| `wrong_password` | 400 | Password change: the current password is wrong |
| `unauthorized` | 401 | No valid session |
| `invalid_credentials` | 401 | Login: unknown user or wrong password (never says which) |
| `csrf_failed` | 403 | Missing `X-Arilbox-Request: 1` |
| `session_required` | 403 | The action needs a browser session, not an API token |
| `totp_required` | 401 | Login: the password is right; send `code` too |
| `invalid_code` | 401 | Wrong, expired or already used two-factor or recovery code |
| `totp_enabled` | 409 | 2FA is already on |
| `totp_not_enabled` | 409 | 2FA is off |
| `totp_no_setup` | 409 | Enable without a pending setup |
| `totp_unavailable` | 503 | The daemon has no secret key to seal 2FA secrets |
| `token_not_found` | 404 | No API token with that ID |
| `token_exists` | 409 | The user has an API token with that name |
| `too_many_tokens` | 409 | The user has 50 API tokens already |
| `invalid_setup_token` | 403 | First-run setup with a wrong token |
| `not_found` / `method_not_allowed` | 404 / 405 | Unknown path / method |
| `container_not_found` | 404 | No managed container with that name |
| `job_not_found` | 404 | No job with that ID |
| `snapshot_not_found` | 404 | The container has no snapshot of that name |
| `container_exists` | 409 | Name taken (managed or unmanaged LXC container, or leftover dataset) |
| `container_wrong_state` | 409 | Operation not allowed in the current state |
| `target_busy` | 409 | Another job is active for this container |
| `setup_not_needed` | 409 | First-run setup when the admin already exists |
| `snapshot_exists` | 409 | A snapshot with that name exists |
| `snapshot_not_latest` | 409 | Restore would destroy newer snapshots; send `discard_newer` |
| `rate_limited` | 429 | Too many failed logins or setup attempts from this address |
| `shutting_down` | 503 | The daemon is stopping |
| `internal_error` | 500 | Unexpected; details only in the log |

### 7.1 Auth

| Method | Path | Description |
|---|---|---|
| GET | `/setup` | `{ "needed": bool }`; no session needed |
| POST | `/setup` | `{ "token", "username", "password" }` → `201 { "user" }`, creates the admin and sets the session cookie; only while no user exists |
| POST | `/auth/login` | `{ "username", "password", "code"? }` → `{ "user" }`, sets session cookie. With 2FA on, a correct password without `code` is `401 totp_required` (no session); `code` is a current TOTP code or an unused recovery code |
| POST | `/auth/logout` | Ends session, clears the cookie → `204` |
| GET | `/auth/me` | `{ "user": { "username", "created_at" } }` |
| POST | `/auth/password` | Change password `{ "current", "new" }` → `204`; ends all other sessions (API tokens stay valid) |
| GET | `/auth/tokens` | `{ "tokens": [ { "id", "name", "created_at", "expires_at", "last_used_at", "expired" } ] }`; `expires_at` and `last_used_at` may be `null`. Session only |
| POST | `/auth/tokens` | `{ "name", "expires_at"? }` → `201 { "token", "secret" }`. The name is 1–64 characters without control characters and unique per user; `expires_at` (RFC 3339, future) or `null` for never. `secret` is shown only here. Session only |
| DELETE | `/auth/tokens/{id}` | Revoke → `204`. Session only |
| GET | `/auth/totp` | `{ "enabled", "recovery_codes_left" }`. Session only |
| POST | `/auth/totp/setup` | New pending secret → `{ "secret", "uri" }` (base32 and `otpauth://totp/Arilbox:<user>@<host>?…`); replaces an earlier pending one; `409 totp_enabled` if on. Session only |
| POST | `/auth/totp/enable` | `{ "code" }` from the pending secret → `{ "recovery_codes": [10] }` (shown once); ends the user's other sessions. Session only |
| POST | `/auth/totp/disable` | `{ "password", "code" }` (TOTP or recovery code) → `204`; deletes the recovery codes. Session only |
| POST | `/auth/totp/recovery-codes` | `{ "code" }` (a TOTP code, not a recovery code) → `{ "recovery_codes" }`; the old ones stop working. Session only |

### 7.2 Host

| Method | Path | Description |
|---|---|---|
| GET | `/health` | Liveness: `{ "status": "ok" }`. No auth, even after M3 |
| GET | `/host` | Hostname, OS, kernel, uptime, CPU/RAM totals, platform version |
| GET | `/host/stats` | `{ "cpu_percent", "memory_total_bytes", "memory_available_bytes", "load": [1m, 5m, 15m] }`; CPU sampled over 250 ms |
| GET | `/storage` | `{ "pools": [ { "name", "type", "available", "error"?, "used_bytes", "available_bytes" } ] }`; an unavailable pool has `available: false`, the reason in `error` and zero bytes |
| GET | `/host/gpus` | `{ "gpus": [ { "index", "name", "uuid", "memory_total_bytes", "memory_used_bytes", "utilization_percent", "driver_version" } ] }` via `nvidia-smi --query-gpu … --format=csv`; empty when there is no NVIDIA GPU |
| GET | `/host/capabilities` | `{ "zfs": bool, "nvidia": bool, "kvm": bool, "cgroup_v2": bool }` |
| GET | `/host/metrics?range=1h\|6h\|24h` | History for graphs (M6, §17): `{ "range", "step_seconds", "points": [ { "t", "cpu_percent", "memory_used_bytes", "memory_total_bytes", "load1", "gpu_percent", "gpu_memory_used_bytes", "gpu_memory_total_bytes" } ] }`; oldest first; each point is the mean over `step_seconds`; GPU fields are `null` without a GPU; missing minutes are left out (a gap); default range `1h`; another range is `400 invalid_request` |

`GET /host` response:

```json
{
  "hostname": "devbox",
  "os": "Debian GNU/Linux 13 (trixie)",
  "kernel": "6.12.48+deb13-amd64",
  "uptime_s": 3725,
  "cpu_cores": 16,
  "memory_total_bytes": 68719476736,
  "platform_version": "v0.1.0"
}
```

Every response carries an `X-Request-Id` header (generated by the server; client values are
ignored). Unknown paths return `404 not_found` and wrong methods `405 method_not_allowed`
(with `Allow`), both in the standard error body.

### 7.3 Containers

| Method | Path | Description |
|---|---|---|
| GET | `/containers` | `{ "containers": [ … ] }`, each as in `GET /containers/{name}` |
| POST | `/containers` | Create → 202 job |
| GET | `/containers/{name}` | Details + config + limits |
| PATCH | `/containers/{name}` | `{ "limits"?, "autostart"?, "description"? }` → 202 job; omitted fields stay, `limits` is replaced as a whole (cgroup limits apply live to a running container; `disk_gb` sets the rootfs `refquota`) |
| DELETE | `/containers/{name}?force=bool&keep_volumes=bool` | Delete → 202 job (must be stopped, or `force=true`) |
| POST | `/containers/{name}/start` | → 202 job (must be stopped) |
| POST | `/containers/{name}/stop` | Optional `{ "timeout_s": 30 }` (0–600, default 30; then forced) → 202 job |
| POST | `/containers/{name}/restart` | → 202 job (must be running) |
| GET | `/containers/{name}/console?cols=80&rows=24` | WebSocket: interactive root login shell (see below) |
| GET | `/containers/{name}/metrics?range=1h\|6h\|24h` | Like `/host/metrics` (M6): `points: [ { "t", "cpu_cores", "memory_bytes" } ]`; `cpu_cores` is CPU time per second (1.0 = one core busy); only minutes when the container ran |
| GET | `/containers/{name}/log?lines=200` | `{ "lines": [ … ] }`: tail of the container's LXC log (1–1000 lines; plain text) |
| GET | `/containers/{name}/stats` | CPU, memory, network counters |

Create request:

```json
{
  "name": "ai",
  "template": { "distro": "debian", "release": "13" },
  "storage": "local-zfs",
  "limits": { "cores": 4, "memory_mb": 8192, "swap_mb": 0, "disk_gb": 50 },
  "network": { "bridge": "arilbox0", "mode": "dhcp" },
  "gpu": true,
  "gpus": [0],
  "nesting": true,
  "autostart": true,
  "volumes": [ { "name": "data", "size_gb": 100, "mount": "/srv/data" } ],
  "description": "optional, up to 1024 characters"
}
```

- Only `name` is required. `template` defaults to `[defaults].template`, `storage` to
  `[defaults].storage`, `network.bridge` to the managed bridge (no other bridge yet), `mode` to
  `dhcp`. `limits` default to 0 = unlimited (`pids_max` 0 = 4096); `limits.pids_max` is accepted too.
- `gpu: true` adds the NVIDIA hook (§10); `gpus` lists the GPU indices to expose (0–63, each
  once; empty or omitted = all) and is only allowed with `gpu: true`. Without a usable GPU the
  request fails with `400 gpu_unavailable`. `nesting: true` allows nested containers (Podman
  inside, §5.3).
- `dir` storage pools return `400 not_implemented` (later). `disk_gb` sets a ZFS `refquota` on the rootfs; `volumes` follow
  §6.3 (`size_gb` 0 = no limit).
- Validation and conflict checks run before the job is created.

Console (`GET /containers/{name}/console`):

- A login shell as root inside the container (the `lxc-attach` way, not the container's tty, so
  no root password is needed): `bash -l` if present, else `sh -l`, with the pty as its
  controlling terminal (Ctrl-C, job control): liblxc's attach normally provides that, otherwise
  the shell is started through `setsid -c`. Environment: `PATH`,
  `TERM=xterm-256color`, `HOME=/root`, `LANG=C.UTF-8` only. The pty is allocated in the
  container's own devpts (`/proc/<init>/root/dev/pts/ptmx`, opened with `RESOLVE_IN_ROOT` and
  checked to be a devpts ptmx): AppArmor revokes a host pty passed into the container.
- Needs a session; the container must be managed and running (`404` / `409` as JSON before the
  upgrade). The handshake's `Origin` must match `Host` (`403` otherwise), because a WebSocket
  cannot carry the CSRF header. Each session is audited as `container.console`.
- Frames: binary in both directions carries terminal bytes; the client sends text frames
  `{"type":"resize","cols":N,"rows":N}` (1–1000; malformed ones are ignored). Client frames are
  at most 64 KiB.
- The session ends when the shell exits (normal close frame), the client disconnects (the pty is
  hung up: the shell gets SIGHUP, and is killed after 3 s if still running) or the daemon stops.

Container object (`GET /containers/{name}` and list entries):

```json
{
  "name": "ai", "state": "running", "ipv4": ["10.88.0.23"], "ipv6": [], "pid": 12345,
  "cpu_usage_ns": 123456789, "memory_bytes": 104857600, "created_at": "2026-11-30T10:00:00Z",
  "template": "debian/13", "gpu": false, "gpus": [], "storage": "local-zfs",
  "limits": { "cores": 4, "memory_mb": 8192, "swap_mb": 0, "disk_gb": 0, "pids_max": 0 },
  "bridge": "arilbox0", "nesting": false, "autostart": true, "description": "",
  "volumes": [ { "name": "data", "size_gb": 100, "mount": "/srv/data", "used_bytes": 1048576 } ],
  "disk_used_bytes": 734003200
}
```

`disk_used_bytes` (rootfs usage) is only in `GET /containers/{name}`, not in the list.

Only containers Arilbox created (recorded in its database) are listed or can be acted on. Other
LXC containers on the host are invisible, but their names cannot be reused. A recorded container
missing from LXC is shown with `state: "error"` and can be deleted.

### 7.4 Snapshots

| Method | Path | Description |
|---|---|---|
| GET | `/containers/{name}/snapshots` | `{ "snapshots": [ { "name", "created_at", "used_bytes", "volumes": [names] } ] }`, oldest first |
| POST | `/containers/{name}/snapshots` | `{ "name", "include_volumes": bool }` → 202 job; works on running containers |
| POST | `/containers/{name}/snapshots/{snap}/restore` | `{ "discard_newer": bool }` (optional) → 202 job: stop if running → roll back → start again if it was running |
| DELETE | `/containers/{name}/snapshots/{snap}` | → 202 job (rootfs and volume snapshots) |

Snapshot names follow §5.2. Restoring a snapshot that has newer ones without
`"discard_newer": true` is `409 snapshot_not_latest` (the message names the snapshots that would
be destroyed); no job is created.

### 7.5 Jobs

| Method | Path | Description |
|---|---|---|
| GET | `/jobs?limit=50` | `{ "jobs": [ … ] }`, newest first (`limit` 1–200) |
| GET | `/jobs/{id}` | Status: `queued|running|succeeded|failed|cancelled`, steps, error |
| GET | `/jobs/{id}/events` | Server-Sent Events stream of step/progress/log lines |

Job object:

```json
{
  "id": "0193…", "kind": "container.create", "target": "ai", "status": "failed",
  "steps": [ { "id": "create_rootfs", "label": "Downloading template and creating container",
               "status": "failed", "started_at": "…", "finished_at": "…", "log": ["…"] } ],
  "error": { "code": "template_download_failed", "message": "…", "step": "create_rootfs" },
  "created_at": "…", "started_at": "…", "finished_at": "…"
}
```

`error` is `null` unless the job failed or was cancelled. Step statuses: `pending`, `running`,
`succeeded`, `failed`, `compensated`, `compensation_failed`. Job error codes: `step_failed`,
`cancelled`, `daemon_shutdown`, `daemon_restarted`, `rollback_incomplete`, or a step-specific
code such as `template_download_failed`.

Event stream: each event is

```
id: 7
event: log
data: {"seq":7,"type":"log","time":"…","step":"create_rootfs","message":"…"}
```

Types: `step_started`, `log`, `step_finished` (with `status`), `job_finished` (with `status`,
`code`, `message`). `seq` starts at 1 per job. Clients resume with `Last-Event-ID` (or
`?after=<seq>`); stored events are replayed first. The stream ends after `job_finished`. Comment
lines (`: heartbeat`) are sent every 15 s.

### 7.6 Catalog & apps

| Method | Path | Description |
|---|---|---|
| GET | `/catalog` | `{ "apps": [ { "id", "version", "category", "name", "description", "third_party", "gpu", "resources": { "cores", "memory_mb", "disk_gb" }, "has_icon" } ] }` |
| GET | `/catalog/{app_id}` | The summary plus `services`, `images`, `volumes` (`name`, `size_gb`, `backup`), `ports` (`name`, `internal`, `expose`) and the settings form schema `settings` (`key`, `label`, `help`, `type`, `options`, `default`, `required`, `generate`) |
| GET | `/catalog/{app_id}/icon` | The app's SVG icon, served with `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; sandbox` |
| POST | `/apps` | Install `{ "app_id", "name", "settings": {...} }` → 202 job (`name` is the container name) |
| GET | `/apps` | `{ "apps": [ { "name", "app_id", "app_name", "version", "available_version", "update_available", "state", "health", "url", "ipv4", "settings", "installed_at", "updated_at" } ] }`; `health` is `healthy`, `unhealthy`, `stopped` or `unknown` (checked live, ≤3 s per app); `settings` never includes secrets |
| POST | `/apps/{name}/update` | → 202 job (snapshot → update → health check → auto-rollback); `409 app_up_to_date` if the catalog has no newer version; the app must be running |
| DELETE | `/apps/{name}?keep_data=bool` | Uninstall → 202 job (the container is removed even if running; `keep_data` keeps the volumes for a reinstall with the same name) |

Errors: `app_not_found` (404, not in the catalog), `app_not_installed` (404), `invalid_settings`
(400; messages name the setting, never its value), `insufficient_resources` (400: the app needs
more memory than the host has or more disk than the pool has free), `gpu_unavailable` (400:
`gpu = "required"` without a GPU), `app_up_to_date` (409). Job error codes: `template_build_failed`,
`image_pull_failed`, `app_start_failed`, `app_unhealthy`.

---

## 8. Jobs

- Stored in SQLite: `id` (UUIDv7), `kind`, `target`, `status`, `steps` (JSON), `error_code`,
  `error_step`, `error`, `created_at`, `started_at`, `finished_at`. Every progress event is stored
  in `job_events` (`job_id`, `seq`, `type`, JSON `data`, `time`) so event streams can be replayed
  and resumed (§7.5).
- A single in-process job runner (one goroutine per running job, bounded worker pool) executes
  jobs; **one active job per target** (container name) to prevent conflicting operations;
  different targets run concurrently. Every job gets a `context.Context` that is cancelled on
  shutdown or job cancel.
- Each job is a list of named steps; each step records start/end and log lines.
- On daemon restart, `queued` and `running` jobs are marked `failed` with code `daemon_restarted`.
  On graceful shutdown running jobs are cancelled (code `daemon_shutdown`) and compensated.
- Failed or cancelled multi-step jobs compensate their completed steps in reverse order, each with
  a fresh context and timeout (e.g. delete a half-created container). A failed compensation is
  logged, the others still run, and the job error code becomes `rollback_incomplete`.
- Container jobs (M2): `container.create` (`create_dataset` → `create_rootfs` → `record`),
  `container.start` (`start`), `container.stop` (`stop`), `container.restart` (`stop` → `start`),
  `container.delete` (`kill` if forced → `destroy` → `forget`; not compensated). A container that
  starts but gets no IPv4 address within 60 s is a warning in the job log, not a failure.
- Template and app jobs (M5): `template.build` (`ensure_template`, target `template/<name>`),
  `app.install` (§11.3), `app.update` (§11.4), `app.uninstall` (the delete steps, then
  `forget_app`). Compensations get up to 5 minutes each.

---

## 9. Networking

- v1 uses one managed Linux bridge, default `arilbox0`, created by the daemon via netlink
  (`vishvananda/netlink`) with a private subnet (default `10.88.0.1/24`, the bridge's address).
  An existing interface with that name that is not a bridge is a startup error.
- The daemon enables `net.ipv4.ip_forward`.
- DHCP + DNS for containers via `dnsmasq`, supervised by the daemon (restarted with backoff if it
  exits, stopped with the daemon): foreground, `--conf-file=/dev/null`, `--bind-interfaces` on
  the bridge only, range = every host address after the gateway, 1 h leases, lease file in
  `<data_dir>/dnsmasq/<bridge>.leases`, runs as user `dnsmasq`. The daemon creates `<data_dir>`
  with mode 0711 (traversable, not listable) and `<data_dir>/dnsmasq` owned by `dnsmasq` with mode
  0750; the SQLite database and its `-wal`/`-shm` files are kept at 0600.
- NAT for outbound traffic via one nftables table `ip arilbox` with a single masquerade rule
  (`ip saddr <subnet> ip daddr != <subnet> masquerade`), replaced atomically with `nft -f -` at
  startup. No other table is touched. If the host firewall drops forwarded traffic or DHCP/DNS on
  the bridge, the user must allow it; Arilbox does not change other firewall rules.
- Bridge, address, forwarding and the nft table stay in place when the daemon stops.
- Containers get a `veth` pair attached to the bridge.
- Optional: attach to an existing host bridge (e.g. `vmbr0`) for LAN IPs.
- **No inbound port forwarding in v1** except via the Cloudflare Tunnel app or explicit LAN bridge.

---

## 10. GPU sharing (NVIDIA)

- Detection: `nvidia-smi` present and `/dev/nvidia0` exists → `capabilities.nvidia = true`.
- Enabling GPU on a container adds:

```
lxc.hook.mount = /usr/share/lxc/hooks/nvidia
lxc.environment = NVIDIA_VISIBLE_DEVICES=all            # or the requested indices, e.g. 0,2
lxc.environment = NVIDIA_DRIVER_CAPABILITIES=compute,utility
```

- The hook uses `nvidia-container-cli` to inject the host driver libraries and device nodes —
  **no driver installation inside containers**.
- Multiple containers may share the GPU simultaneously.
- For Podman inside a GPU container, the `app-runner` template configures CDI
  (`nvidia-ctk cdi generate`) at first boot.
- Selecting specific GPUs (`NVIDIA_VISIBLE_DEVICES=0,1`) is supported in the API; UI shows "all" in v1.
- **Verified** on the dev machine (Debian 13, RTX 3090, driver 550, nvidia-container-toolkit):
  the three lines above give a working `nvidia-smi` inside an unprivileged container with no
  other changes.

---

## 11. App catalog

### 11.1 Manifest (TOML)

Located at `catalog/apps/<app_id>/app.toml` plus `icon.svg`.

```toml
id = "ollama"
version = "1.0.0"
category = "ai"

[name]
en = "Ollama"          # other languages optional, ignored in v1

[description]
en = "Run large language models locally"

[runtime]
type = "oci"                               # oci | script (v1); image (later)
base = "app-runner-debian13"
image = "docker.io/ollama/ollama@sha256:<digest>"

[resources]
cores = 4
memory_mb = 8192
disk_gb = 20
gpu = "required"                           # required | optional | none

[[volumes]]
name = "models"
mount = "/root/.ollama"
size_gb = 100
backup = true

[[ports]]
name = "api"
internal = 11434
expose = "internal"                        # internal | lan | tunnel

[[settings]]
key = "OLLAMA_KEEP_ALIVE"
label = { en = "Keep models loaded for" }
type = "select"                            # string | number | bool | select | secret
options = ["5m", "1h", "forever"]
default = "5m"

[health]
http = "http://127.0.0.1:11434/api/tags"
timeout_s = 60
```

Multi-service apps (e.g. Nextcloud + Postgres + Redis) use `[[services]]` blocks, run as one
Podman pod inside one container.

As built in M5:

- A single-image app sets `runtime.image` (plus optional `runtime.command` and `runtime.env`);
  every setting becomes an environment variable of that one service, and each volume's `mount`
  is the path inside the app's OCI container. A stack leaves `runtime.image` out and lists
  `[[services]]` (`name`, `image`, `command`, `env`, `volumes = [{ volume, mount }]`, `gpu`,
  `after = [earlier services]`); its volumes have no `mount`.
- All services use the container's network (`Network=host`): they reach each other on
  `127.0.0.1` (so a database binds there), and the app's ports are reachable at the container's
  address. That replaces the pod.
- `env` values are literals or exactly `${SETTING}`; `${ARILBOX_IPV4}` and `${ARILBOX_NAME}`
  are filled in with the container's address and name.
- `third_party = true` marks an image not published by the app's own project (shown in the UI).
- Settings may have `help`, `required` and, for `secret`, `generate = true` (an empty value gets
  32 random hex characters).

### 11.2 Validation rules

- `image` must be pinned by digest; `:latest` or tag-only images are rejected.
- `id` follows the container name regex.
- `gpu = "required"` apps cannot be installed if `capabilities.nvidia = false`.
- `secret` settings are stored encrypted at rest and never returned by the API.
- As built in M5, also: unknown keys are errors; images are fully qualified
  (`registry/path@sha256:<64 hex>`, no tag); `runtime.type` is `oci` (`script`/`image` are
  `not_implemented`) and `runtime.base` is `app-runner-debian13`; ports use `expose = "internal"`
  (`lan`/`tunnel` are `not_implemented`); the health check is `http://127.0.0.1:<one of the app's
  ports>/<path>` with `timeout_s` 5–1800; command arguments and select options use only
  `[A-Za-z0-9._/:=@+,-]`; setting keys look like environment variables and do not start with
  `ARILBOX_`; secrets have no default; texts are plain (no control characters).
- Secret settings are sealed with AES-256-GCM using `<data_dir>/secret.key` (32 random bytes,
  mode 0600, created on first start); the associated data binds each value to its app and key.

### 11.3 Install job steps

1. Validate manifest, settings and capacity (RAM, disk, GPU, name conflict) — before the job.
2. `ensure_template`: build the app-runner template if needed (§5.5).
3. `create_dataset` … `record`: the container steps of §8, as a clone of the template with the
   manifest's limits, nesting, autostart, the GPU if `required` (or `optional` and present), and
   the volumes mounted at `/var/lib/arilbox-app/<volume>`.
4. `start`: start the container and wait for its address.
5. `write_units`: for each service, an env file `/etc/arilbox-app/<service>.env` (0600; the
   settings, or the service's `env`) and a Quadlet unit
   `/etc/containers/systemd/app-<service>.container` (`Network=host`, `Pull=never`, the volumes
   bound to the service's mount paths, `AddDevice=nvidia.com/gpu=all` with a GPU), written from
   stdin, never on a command line; then `systemctl daemon-reload`.
6. `pull`: `podman pull` every image by digest.
7. `start_app`: `systemctl start app-<service>.service` in order.
8. `health`: `curl` the health URL inside the container until it answers or `timeout_s` passes.
9. `record_app`: save the app (secret settings sealed) and report its URL
   (`http://<container IPv4>:<first port>/`).

Failure at any step → compensation (stop + destroy container, keep nothing unless volumes pre-existed).
The template stays.

### 11.4 Update job

Snapshot container (+ volumes) → update image digest → restart → health check →
on failure **restore snapshot automatically** and mark job failed with reason.

Steps: `snapshot` (`arilbox-update-<UTC time>`) → `write_units` → `pull` → `restart_app` →
`health` → `record_app`. If any step after the snapshot fails, the snapshot step's compensation
stops the container, rolls it back to the snapshot (container and volumes) and starts it again.
The snapshot is kept after a successful update (visible in the container's snapshots). Stored
settings carry over; settings new in the version get their defaults. In v1 an update may not
change the app's volumes (`400 not_implemented`); resource limits stay as installed.

### 11.5 Catalog source

- v1: built-in catalog shipped in `catalog/` and installed to `/usr/share/arilbox/catalog`.
- Later: remote Git catalogs with signature verification (minisign); third-party catalogs flagged.

### 11.6 v1 apps

`ollama`, `open-webui`, `comfyui`, `nextcloud` (stack), `cloudflared`.

---

## 12. Authentication & security

- **Single admin user** in v1, created at first start: while no user exists, the daemon prints a
  one-time setup URL `https://<host>:<port>/#/setup?token=<256-bit token>` to the journal at
  every start (the token is in the fragment, so it is never sent to a server or in a Referer;
  it lives only in memory). The first visit sets username (`^[a-z][a-z0-9_-]{0,31}$`) and
  password (at least 12 characters).
- Passwords hashed with **argon2id** (memory 64 MiB, iterations 3, parallelism 1).
- Sessions: random 256-bit ID, server-side in SQLite (only its SHA-256 is stored), cookie
  `arilbox_session` with `HttpOnly; Secure; SameSite=Strict; Path=/`, idle timeout 8 h, absolute
  timeout 7 days. Changing the password ends all other sessions.
- CSRF: `SameSite=Strict` + required header `X-Arilbox-Request: 1` on all mutating requests.
- Login rate limiting: 5 failures / 15 min per client IP (failed logins and wrong setup tokens);
  further attempts get `429` until the oldest failure is 15 min old. Unknown users and wrong
  passwords cost the same hashing work.
- HTTPS only (Go `crypto/tls`, TLS 1.2+), default bind `0.0.0.0:8443`; self-signed cert generated at first start
  in `/etc/arilbox/tls/`; user can replace cert and key.
- Containers unprivileged with generated AppArmor profiles; no privileged mode in v1.
- Audit log table (`audit_log`): `auth.setup`, `auth.setup_failed`, `auth.login`,
  `auth.login_failed`, and every mutating API call (`auth.logout`, `auth.password`,
  `container.create`, `.start`, `.stop`, `.restart`, `.delete`, `.console`, `.update`, `.snapshot`,
  `.restore`, `.snapshot_delete`; snapshot targets are `name@snap`) with user, action,
  target, client IP, request ID, response status and time. Failed logins record the attempted
  username only if it is a valid username. No UI in v1.
- API tokens (M6): `arb_` + 256 random bits, base64url. Only the SHA-256 is stored (table
  `api_tokens`); the secret is returned once. At most 50 per user; optional expiry; `last_used_at`
  is updated at most once a minute. Audit entries made with a token name it (`audit_log.token`),
  and token creation and revocation are audited as `auth.token_create` and `auth.token_delete`.
- Optional TOTP 2FA (M6): RFC 6238, HMAC-SHA1, 6 digits, 30 s steps, one step of clock skew
  either way. The 160-bit secret is sealed with `secret.key` (§11.2). The last accepted step is
  stored and claimed atomically, so a code works once. 10 recovery codes (50 random bits each,
  `xxxxx-xxxxx`, case and dashes ignored) are stored as SHA-256 and work once each. Wrong codes
  count against the login rate limit, also when enabling, disabling or regenerating; a correct
  password without code does not. Enabling ends the user's other sessions. `arilboxd reset-2fa`
  (root, works while the daemon runs) turns 2FA off for all users and is audited as
  `auth.totp_reset`. The web UI shows the setup URI as a QR code (`qrcode-generator`, loaded only
  on setup).

---

## 13. Virtual machines (designed, not in v1)

- `VmBackend` interface mirrors `ContainerBackend` (list, create, start, stop, destroy, snapshot,
  console, set_limits).
- Implementation: one `cloud-hypervisor` process per VM with `--api-socket`; daemon talks HTTP over
  the Unix socket.
- Firmware: `rust-hypervisor-firmware` (Linux cloud images) and Cloud Hypervisor EDK2 build
  (UEFI, Windows).
- Disks: raw/qcow2 on ZFS zvols or files; networking via TAP devices on `arilbox0`.
- GPU: VFIO passthrough (whole device per VM).
- Feature flag: enabled only when `capabilities.kvm = true`; UI hides VM features otherwise.
- **No QEMU** under any circumstances.

---

## 14. Web UI (v1)

| Page | Contents |
|---|---|
| Login / first-run setup | Username, password; setup token flow |
| Dashboard | Host CPU/RAM/disk, GPU status, running containers, recent jobs |
| Containers | List with state, IP, CPU/RAM; start/stop/restart; create wizard |
| Container detail | Overview, limits (editable), snapshots, volumes, console (xterm.js), logs |
| App catalog | Grid of apps; install dialog generated from manifest settings |
| Installed apps | Health, URL, update, uninstall (keep data?) |
| Jobs | List + live progress (SSE) |
| Settings | Storage pools, network, TLS cert, password |

- Built in M3: login and first-run setup, dashboard (host facts, CPU %, memory, load,
  capabilities, running containers, recent jobs; disk and GPU details follow with M4/M5),
  containers (list, actions, create dialog), container detail (overview, console, log), settings
  (password only), and an activity panel that follows jobs started in the tab over SSE. Editable
  limits, snapshots and volumes come with M4; catalog and installed apps with M5.
- Built in M5: the App catalog page (cards with sandboxed icons, GPU and third-party badges, an
  install dialog generated from the settings schema; secrets are password fields, empty generated
  secrets are left to the daemon), the Installed apps page (state, live health, address, update
  with a confirmation that explains the automatic rollback, uninstall with "Keep its data" on by
  default), a GPU card on the dashboard, a GPU option in the create dialog and GPU/app facts on the
  container overview.
- Hash routes (`#/containers/web/console`); the daemon serves `index.html` for any non-API path
  and the hashed assets under `/assets/` with long-lived caching. Strict CSP: scripts and
  connections only from the daemon's origin.
- Responsive down to phone width.
- Light/dark theme.
- All strings through `t('key')` (see §15).

---

## 15. Internationalization (optional / future)

- **v1: English only.**
- The UI must be **i18n-ready** so Arabic, Urdu or other languages can be added without refactoring:
  - every user-facing string uses `t('key')` with `web/src/i18n/en.json`;
  - layout uses CSS logical properties (`inline-start/end`) to allow RTL later;
  - dates and numbers formatted via `Intl` APIs;
  - manifests may carry extra languages; v1 reads `en` only.
- Adding a language later = add `<lang>.json`, a language picker, and `dir="rtl"` handling.

---

## 16. Configuration

`/etc/arilbox/config.toml`:

```toml
[server]
bind = "0.0.0.0:8443"
tls_cert = "/etc/arilbox/tls/cert.pem"
tls_key = "/etc/arilbox/tls/key.pem"

[paths]
data_dir = "/var/lib/arilbox"          # SQLite DB, dnsmasq leases (mode 0711, see §9)
catalog_dir = "/usr/share/arilbox/catalog"
log_dir = "/var/log/arilbox"           # per-container LXC logs in <log_dir>/lxc/<name>.log

[network]
bridge = "arilbox0"
subnet = "10.88.0.1/24"

[[storage]]
name = "local-zfs"
type = "zfs"
dataset = "rpool/arilbox"

[defaults]
storage = "local-zfs"
template = { distro = "debian", release = "13" }
```

The Debian package ships `packaging/config.toml` as this file (a conffile) with the `[[storage]]`
and `[defaults]` blocks commented out: a fresh Debian has no `rpool`, and the daemon runs without
storage until the admin configures a pool (§6.1). `docs/configuration.md` describes every key.

### 16.1 Debian package (v1.0)

Built by `scripts/build-deb.sh` with `dpkg-deb` (no debhelper) from a fresh clone of the committed
`HEAD`; `scripts/check-deb.sh` verifies it. Version `X.Y.Z` for a commit tagged `vX.Y.Z` (the
binary then reports `vX.Y.Z`), else `<next>~dev+<date>.<commit>`.

| Path | Content |
|---|---|
| `/usr/sbin/arilboxd` | The daemon (cgo; depends on `liblxc1t64` via `dpkg-shlibdeps`), web UI embedded |
| `/etc/arilbox/config.toml` | Shipped configuration (conffile); `/etc/arilbox` is 0750 |
| `/usr/lib/systemd/system/arilboxd.service` | `Type=notify` (the daemon sends `READY=1` once it listens), after `network-online`, `nftables` (which flushes the ruleset when it starts), `apparmor`, `zfs-mount` and `lxc-net`; `KillMode=mixed`, `TimeoutStopSec=6min` for job rollbacks; enabled and started on install, restarted on upgrade |
| `/usr/share/arilbox/catalog/` | Built-in app catalog (§11.5) |
| `/usr/share/doc/arilbox/` | README, docs, CHANGELOG, `copyright` (DEP-5, AGPL-3.0-only), `THIRD-PARTY-LICENSES.gz` (Go modules, Go standard library and bundled npm packages, generated by `scripts/notices`) |

Maintainer scripts: `postinst` adds `root:100000:65536` to `/etc/subuid` and `/etc/subgid` when
root has no entry; `prerm` stops the service on remove; `postrm purge` deletes `/etc/arilbox` and
`/var/log/arilbox` only. Containers, `/var/lib/arilbox`, `/var/lib/lxc` and ZFS datasets are
never removed by the package. Stopping the service never stops containers: LXC places each
container's monitor and payload in their own cgroups, outside the service.

---

## 17. Observability

- `log/slog` JSON logs to journald (stdout under systemd); each API request has a `request_id`.
- `/api/v1/host/stats` and `/containers/{name}/stats` read cgroup v2 files directly
  (`cpu.stat`, `memory.current`, `pids.current`).
- Metrics history (graphs, M6): a sampler in the daemon reads host CPU (`/proc/stat`), memory,
  load, GPUs (`nvidia-smi`, only when `capabilities.nvidia`) and each running container's
  `cpu.stat` / `memory.current` once a minute into the SQLite tables `metrics_host` and
  `metrics_container`; samples older than 24 h are deleted (later: longer retention). CPU is a
  rate, so the first minute after a start, and a container's first minute after it starts, have
  no point. Queries average into buckets (1 min for 1 h and 6 h, 4 min for 24 h; at most 360
  points). Graphs are drawn by the UI's own SVG component, no chart library.

---

## 18. Testing strategy

| Level | Scope | Runs where |
|---|---|---|
| Unit | Validators, config, manifest parsing, LXC config generation, error mapping | CI, any machine |
| API | HTTP handlers via `net/http/httptest` against `Mock` + in-memory SQLite | CI |
| Integration | Real LXC: create/start/stop/snapshot/destroy, GPU hook (if present) | Debian 13 VM/host, root, `go test -tags lxc_integration` |
| End-to-end | UI flows (Playwright) against a dev daemon with `Mock` | CI |

All unit and API tests run with the race detector (`go test -race ./...`).

---

## 19. Milestones

| Milestone | Scope | Acceptance criteria |
|---|---|---|
| **M1 — Initial-Setup** | Go module, config, `arilboxd` boots, HTTPS, health endpoint, `Mock` backend | `go test -race ./...` green; `GET /api/v1/host` returns host info |
| **M2 — Containers** | `LxcGo` (go-lxc): list/create/start/stop/delete; jobs + SSE; bridge + DHCP | Create a Debian 13 container via API, it gets an IP and reaches the internet |
| **M3 — Auth + UI** | First-run setup, login, sessions, CSRF; dashboard, containers list/detail, console | Full container lifecycle from the browser |
| **M4 — Storage & snapshots** | ZFS pools, volumes, quotas, snapshots/restore, limits editing | Snapshot → modify → restore returns container to prior state |
| **M5 — GPU + catalog** | NVIDIA hook, `app-runner` template, catalog with 5 apps, update with auto-rollback | Install Ollama with GPU in one click; `nvidia-smi` works inside; failed update rolls back |
| **v1.0** | M1–M5 complete, Debian package, docs | Fresh Debian 13 → install `.deb` → working platform |
| M6 (v1.x) | API tokens, TOTP 2FA, metrics graphs, scheduled backups (restic); released as v1.1.0 (tokens, 2FA), v1.2.0 (metrics), v1.3.0 (backups) | 1. `curl` with an API token creates and deletes a container; a revoked token gets `401`. 2. With 2FA on, login needs an authenticator code; a recovery code works once; a reused code is refused. 3. Dashboard and container pages show 1 h and 24 h CPU and memory graphs that survive a daemon restart. 4. A scheduled backup of a running container goes to a restic repository on another disk; after deleting the container it is restored from the backup (same files, starts, gets an IP); old backups are pruned by the keep counts |
| M7 (v2) | Cloud Hypervisor VMs, custom installer ISO, optional multilingual UI | — |

---

## 20. Open questions

1. Name availability check for **Arilbox** (domain, GitHub org, Go module path, trademark).
2. ~~Frontend framework~~: decided in M3: Svelte 5 + Vite + TypeScript, xterm.js for the console,
   built with Debian 13's Node 20.
3. ~~Backup target formats~~: decided for M6: **restic** repositories (local or mounted path,
   restic REST server, S3-compatible), from a ZFS snapshot of the root filesystem and volumes.
   Restore into a new container, or in place into a stopped one (new datasets, swapped in after a
   safety snapshot). ZFS send streams and SFTP targets may follow later.
4. ~~Licensing~~: decided for v1.0: **AGPL-3.0-only** (`LICENSE`). go-lxc is LGPL-2.1 with an
   explicit exception for static and dynamic linking, liblxc (LGPL-2.1+) is linked dynamically,
   and every other shipped component is under a permissive license; the package lists them all
   in `/usr/share/doc/arilbox/THIRD-PARTY-LICENSES.gz`. The web UI's Settings page shows the
   version, the license and the source link (AGPL §13).
