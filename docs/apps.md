# Apps and GPUs

## The catalog

| App | What it is | GPU |
|---|---|---|
| Ollama | Runs large language models locally | Required |
| Open WebUI | Chat interface for Ollama and OpenAI-compatible APIs | No |
| ComfyUI | Node-based image generation (Stable Diffusion and others); its image comes from a community maintainer and is marked *third party* | Required |
| Nextcloud | File sync and sharing, with PostgreSQL and Redis | No |
| cloudflared | Cloudflare Tunnel connector; needs a tunnel token from your Cloudflare account | No |

Every image is pinned by its digest, so an app installs exactly the version that was tested.

## How an app runs

Each app gets its own unprivileged LXC container, cloned from a shared template
(`app-runner-debian13-v1`: Debian 13 with Podman and NVIDIA's container toolkit). Inside it, the
app's images run as Podman containers under systemd.

The first install builds this template once, which takes a few minutes and needs internet
access. After that, a new app container is ready in seconds and the install mostly waits for its
image to download.

An app's data lives in volumes: separate ZFS datasets, mounted below `/var/lib/arilbox-app/` in
the container. Updates, rollbacks and reinstalls never touch them.

## Installing

**App catalog → (app) → Install.** You choose a name for the container. Some apps also ask for
settings; settings marked *secret* (passwords, tokens) are stored encrypted with
`<data_dir>/secret.key` and never shown again. The installer checks that the app's memory and
disk fit, creates the container and volumes, pulls the images, starts the app and waits until
its health check passes. If any step fails, everything the install created is removed.

**Installed apps** shows each app's version, health and its URL, e.g. `http://10.88.0.165:11434/`.

### Reaching an app

In v1.0, app ports are *internal*: they are reachable on the Arilbox bridge (`10.88.0.0/24`), from
the server itself and from other containers, but not from your LAN. Nothing is exposed without
you doing it. To open an app from your computer, forward a port over SSH:

```bash
ssh -L 8080:10.88.0.174:8080 you@server      # then open http://localhost:8080
```

Or put an app on the internet with the cloudflared app and a Cloudflare Tunnel. Publishing ports
to the LAN from the UI is planned.

Open WebUI finds Ollama at the URL in its `OLLAMA_BASE_URL` setting, for example
`http://10.88.0.165:11434`.

## GPUs

When the host has an NVIDIA GPU (see [Installation](install.md#6-optional-nvidia-gpu)), apps that
need one (Ollama, ComfyUI) get all GPUs. Without a GPU, they cannot be installed (`gpu_unavailable`). Inside the container, `nvidia-smi` works and Podman passes
the GPU to the app through CDI. Several containers can share one GPU; its memory is not
partitioned.

For your own containers, tick **GPU** when creating them.

## Updating

When the catalog has a newer version of an app (after a package upgrade), **Installed apps**
offers **Update**:

1. Arilbox snapshots the app's container and volumes (`arilbox-update-<time>`).
2. It pulls the new images, restarts the app and waits for the health check.
3. If anything fails, it stops the app, rolls the container and volumes back to the snapshot and
   starts the old version again. The job reports the failure, and the app is as it was before.

Limits in v1.0:

- An update cannot add or remove volumes; such versions report `not_implemented`.
- The container's limits stay as they were at install.
- Update snapshots are kept; delete old ones under **Containers → (app) → Snapshots**.

## Uninstalling

**Installed apps → Uninstall** removes the app's container. *Keep its data* (on by default) keeps
the volumes, so installing the same app under the same name later picks them up again. Without
it, the volumes are destroyed as well.
