# Configuration

Arilbox reads `/etc/arilbox/config.toml` at start. After you change it, run
`sudo systemctl restart arilboxd`. Unknown keys and invalid values are errors: the service then
fails to start, and `sudo journalctl -u arilboxd -n 20` says which key is wrong.

Relative paths are resolved against the directory of the config file. The package's file sets
every key except `[[storage]]` and `[defaults]`, which are commented out until you configure a
pool.

## `[server]`

| Key | Default | Meaning |
|---|---|---|
| `bind` | `0.0.0.0:8443` | Address and port for the web UI and API. Use `127.0.0.1:8443` to allow only local access (e.g. behind a reverse proxy) |
| `tls_cert` | `/etc/arilbox/tls/cert.pem` | TLS certificate (PEM) |
| `tls_key` | `/etc/arilbox/tls/key.pem` | TLS private key (PEM) |

### TLS certificate

On its first start, Arilbox creates a self-signed certificate for the server's hostname,
`localhost` and the loopback addresses (plus the `bind` address when it is a specific IP).
Browsers warn about it, because nothing vouches for it. To use your own certificate (for example from your internal CA or
Let's Encrypt), put the full chain and the key at these paths, or point the two keys elsewhere.
Then restart the service. The key must be readable by root only (`chmod 600`).

Arilbox serves HTTPS only (TLS 1.2 or later). There is no plain HTTP port.

## `[paths]`

| Key | Default | Meaning |
|---|---|---|
| `data_dir` | `/var/lib/arilbox` | Database (`arilbox.db`), secret key for app settings (`secret.key`), DHCP leases, mount points of data volumes |
| `catalog_dir` | `/usr/share/arilbox/catalog` | The built-in app catalog |
| `log_dir` | `/var/log/arilbox` | Per-container LXC logs in `lxc/<name>.log` |

## `[network]`

| Key | Default | Meaning |
|---|---|---|
| `bridge` | `arilbox0` | The bridge Arilbox creates for its containers |
| `subnet` | `10.88.0.1/24` | The bridge's address and prefix. Containers get DHCP addresses from it, and Arilbox's dnsmasq answers DNS at the bridge address. Traffic to other networks is NATed |

Pick a subnet that does not overlap your LAN. Arilbox adds its own nftables table `ip arilbox`
and enables IPv4 forwarding. It does not change other firewall rules.

## `[[storage]]`

One block per pool. v1.0 creates containers on ZFS pools only.

| Key | Meaning |
|---|---|
| `name` | Pool name in Arilbox (`^[a-z][a-z0-9-]*$`), e.g. `local-zfs` |
| `type` | `zfs` (or `dir`, which is listed but cannot hold containers yet) |
| `dataset` | For `zfs`: the root dataset, e.g. `tank/arilbox`. Arilbox creates it and `containers/`, `volumes/` and `templates/` below it. The pool (`tank`) must exist and be imported |
| `path` | For `dir`: a directory |

If a pool cannot be used at start (it isn't imported, or ZFS isn't installed), Arilbox still
starts. It marks the pool unavailable and shows the reason on the Dashboard. Fix the problem and
restart the service.

## `[defaults]`

| Key | Default | Meaning |
|---|---|---|
| `storage` | none | The pool for new containers and apps. Required for creating anything |
| `template` | `{ distro = "debian", release = "13" }` | Default OS of new containers: `debian` 13, `ubuntu` 24.04, `almalinux` 10 or `alpine` edge |

## Example

```toml
[server]
bind = "0.0.0.0:8443"
tls_cert = "/etc/arilbox/tls/cert.pem"
tls_key = "/etc/arilbox/tls/key.pem"

[paths]
data_dir = "/var/lib/arilbox"
catalog_dir = "/usr/share/arilbox/catalog"
log_dir = "/var/log/arilbox"

[network]
bridge = "arilbox0"
subnet = "10.88.0.1/24"

[[storage]]
name = "local-zfs"
type = "zfs"
dataset = "tank/arilbox"

[defaults]
storage = "local-zfs"
template = { distro = "debian", release = "13" }
```
