---
name: lxc-config
description: Use when generating or changing LXC container configuration in Arilbox (idmap, cgroup v2 limits, AppArmor, nesting, mounts, networking, NVIDIA GPU hook) in Go with go-lxc. Keeps container configs secure, deterministic and tested.
---

# Generating LXC configuration

The LXC config is the security boundary between a container and the host. Most container
escapes come from a bad config line. Arilbox generates every config from typed data; it never
copies user text into the config.

Source of truth: `SPEC.md` §5.3 (defaults), §5.4 (limits), §6.3 (volumes), §9 (network),
§10 (GPU). If the spec does not say what a line should be, **stop and ask** — do not guess or
copy lines from a blog post.

## How configs are produced

1. Build a typed `ContainerConfig` (in `internal/arilxc`) from `CreateSpec` + `Limits` + volumes
   + GPU flag.
2. Render it with a **pure function**:
   ```go
   type ConfigItem struct{ Key, Value string }

   func RenderConfig(c ContainerConfig) ([]ConfigItem, error)
   ```
   - deterministic order (same input → identical slice);
   - returns an error if any value contains `\n`, `\r`, `\x00` or `#` (defence in depth: the
     validators should already have rejected it).
3. **Apply** it in `internal/arilxc/lxcgo` with go-lxc: clear keys that are set as lists
   (`ClearConfigItem`), then `SetConfigItem(key, value)` for each item in order, then
   `SaveConfigFile`. Write nothing to the config file by hand.
4. Changing limits on a **running** container: update the config (persisted for next start)
   *and* apply live with go-lxc's cgroup setters (`SetCgroupItem`). If the live apply fails,
   report it; the saved config still takes effect on next start.

## Required items (every container)

```
lxc.idmap = u 0 100000 65536
lxc.idmap = g 0 100000 65536
lxc.apparmor.profile = generated
lxc.apparmor.allow_nesting = 0
lxc.cgroup2.memory.max = <bytes>
lxc.cgroup2.memory.swap.max = <bytes>
lxc.cgroup2.cpu.max = <quota> 100000
lxc.cgroup2.pids.max = <n, default 4096>
lxc.start.auto = <0|1>
lxc.net.0.type = veth
lxc.net.0.link = <validated bridge name>
lxc.net.0.flags = up
```

- `cpu.max` quota = cores × 100000 (4 cores → `400000 100000`). "Unlimited" is `max 100000`.
- Memory values are bytes computed from MiB; check for overflow before multiplying.

Note: Debian's `/etc/lxc/default.conf` sets `allow_nesting = 1`. Arilbox containers must not
inherit host defaults: render every item explicitly so the result never depends on
`default.conf`.

## Forbidden — never generate these

- `lxc.apparmor.profile = unconfined` (or any profile other than `generated`).
- Removing ID mapping, or any idmap other than the one above (privileged containers are out of v1).
- Empty `lxc.cap.drop`, or any `lxc.cap.keep`.
- `lxc.cgroup2.devices.allow` entries beyond what the NVIDIA hook needs.
- `lxc.hook.*` other than the NVIDIA hook constant below.
- `lxc.init.cmd`, `lxc.execute.cmd`, or `lxc.environment` values taken from user input.
- `lxc.include` of any path.

## Nesting (Podman inside a container)

Only when `Nesting == true`: `lxc.apparmor.allow_nesting = 1` plus the nesting items specified in
`SPEC.md` §5.3. Off by default; only the app catalog's `app-runner` template or an explicit user
choice turns it on.

## Volumes / mount entries

```
lxc.mount.entry = <host_path> <target> none bind,create=dir 0 0
```

- `host_path` is a dataset/directory created by Arilbox under the configured volume root;
  `filepath.Clean` + `filepath.EvalSymlinks` and check it stays inside that root.
- `target` is relative (no leading `/`), has no `..` segments, no spaces, and matches the
  validated mount path from the request.
- Volumes are chowned to the mapped root (`100000:100000`) so the container can write.

## GPU (only when `GPU == true` and `capabilities.nvidia == true`)

Exactly these items from `SPEC.md` §10 (verified working on the RTX 3090 dev machine):

```
lxc.hook.mount = /usr/share/lxc/hooks/nvidia
lxc.environment = NVIDIA_VISIBLE_DEVICES=<all | validated index list>
lxc.environment = NVIDIA_DRIVER_CAPABILITIES=compute,utility
```

GPU requested but `capabilities.nvidia == false` → validation error (409); never write a config
that silently lacks the GPU.

## Tests (required for every change)

- **Golden tests:** for each scenario (default, limits changed, nesting, volumes, GPU), compare
  `RenderConfig` output to `internal/arilxc/testdata/*.golden`. Support an `-update` flag to
  regenerate, and review the diff.
- **Determinism:** rendering twice gives equal slices (`cmp.Diff`).
- **Rejection:** hostile names/paths (`../etc`, `/etc/shadow`, `a\nlxc.include=/x`, `a b`) are
  rejected before rendering.
- **Integration (`lxc_integration` tag):** create an `arilbox-test-*` container with the config,
  start it, check `/proc/self/uid_map` inside shows the mapping, destroy it in `t.Cleanup`.

## Checklist before finishing

- [ ] Change matches `SPEC.md`; spec updated in the same change if the design changed.
- [ ] No forbidden item can be produced (add a test when adding a field).
- [ ] Golden files updated and reviewed.
- [ ] Config applied only through go-lxc, never by writing the file directly.
