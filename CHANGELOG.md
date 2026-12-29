# Changelog

## 1.0.0 — 2026-12-29

First release.

- **Containers:** unprivileged LXC system containers (Debian 13, Ubuntu 24.04, AlmaLinux 10,
  Alpine). Create, start, stop, restart and delete them; edit CPU, memory, swap, process and disk
  limits live; use the browser console and the log viewer; and set *start with the host*, which
  takes effect once per boot.
- **Storage:** ZFS datasets per container with quotas, separate data volumes, and atomic
  snapshots of the root filesystem and volumes with restore. A pool that is missing at startup is
  reported instead of stopping the service.
- **Networking:** a managed bridge with DHCP and DNS (dnsmasq) and NAT (nftables).
- **GPU:** NVIDIA GPUs in containers through LXC's NVIDIA hook, and Podman inside containers with
  CDI.
- **App catalog:** Ollama, Open WebUI, ComfyUI, Nextcloud and cloudflared, pinned by digest, with
  one-click install, encrypted secret settings, health checks, and updates that roll back
  automatically when the new version is unhealthy.
- **Web UI and API:** first-run setup, a single admin account (argon2id), sessions with CSRF
  protection, a login rate limit, an audit log, a jobs API with live progress (SSE), and HTTPS
  with a self-signed certificate.
- **Packaging:** a Debian 13 package with a systemd service, a default configuration, the
  catalog, documentation and third-party licenses.
- **License:** AGPL-3.0-only.
