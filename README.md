# Arilbox

Arilbox is a self-hosted platform for running containers on a Debian server, managed from a web UI.
It is built on LXC system containers, ZFS storage and, optionally, NVIDIA GPUs. (An *aril* is the
sealed seed pocket inside a pomegranate.)

- **Containers:** unprivileged LXC containers (Debian 13, Ubuntu 24.04, AlmaLinux 10, Alpine).
  You can create, start, stop, delete and edit their resource limits, and open a console in the
  browser.
- **Storage:** every container gets a ZFS dataset with a disk quota. Separate data volumes keep
  their data when the container is changed or reinstalled. Snapshots can be restored.
- **Networking:** containers get their own bridge with DHCP, DNS and NAT. Nothing is exposed to
  your network unless you set it up.
- **App catalog:** Ollama, Open WebUI, ComfyUI, Nextcloud and cloudflared install in one click.
  Each app runs in its own container (Podman inside LXC) and uses the GPU when the host has one.
  Updates roll back automatically if the new version doesn't come up healthy.
- **Security:** a single admin account with argon2id passwords, HTTPS only, CSRF protection and
  an audit log.

## Install

You need Debian 13 (trixie) on amd64, and a ZFS pool for containers.

```bash
sudo apt install ./arilbox_1.0.0_amd64.deb
sudo journalctl -u arilboxd -g setup_url     # the one-time link for creating the admin account
```

Then open `https://<server>:8443`. The full guide is in [docs/install.md](docs/install.md):
ZFS setup, GPU drivers and first login.

## Documentation

- [Installation](docs/install.md)
- [Configuration](docs/configuration.md)
- [Apps and GPUs](docs/apps.md)
- [Operations](docs/operations.md): service, logs, upgrades, backups, uninstalling and
  troubleshooting
- [Specification](SPEC.md): architecture, the REST API and design decisions
- [Changelog](CHANGELOG.md)

## Building from source

```bash
scripts/build-deb.sh          # writes build/arilbox_<version>_amd64.deb
```

This needs Go, Node.js/npm, `lxc-dev`, `pkg-config` and `build-essential`. The development setup,
the tests and the project rules are in [CLAUDE.md](CLAUDE.md).

## License

Arilbox is free software under the [GNU Affero General Public License v3.0](LICENSE)
(AGPL-3.0-only). If you modify it and let others use it over a network, you must offer them your
modified source code. Third-party components and their licenses are listed in
`/usr/share/doc/arilbox/THIRD-PARTY-LICENSES.gz` in the installed package.
