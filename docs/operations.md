# Operating Arilbox

## The service

```bash
sudo systemctl status arilboxd
sudo systemctl restart arilboxd
sudo journalctl -u arilboxd -f            # follow the log (JSON lines)
```

Stopping or restarting `arilboxd` does **not** stop containers; they keep running. On stop,
Arilbox cancels running jobs and rolls back their partial work. This can take up to a few
minutes for an app update.

At boot, Arilbox starts every container marked *Start with the host* once its bridge and storage
are ready. This happens only after a host boot: restarting the service doesn't start containers
you stopped.

## Logs

| What | Where |
|---|---|
| Daemon, jobs, API requests | `journalctl -u arilboxd` (each request has a `request_id`) |
| One container's LXC log | `/var/log/arilbox/lxc/<name>.log`, or **Containers → (name) → Log** |
| Job progress and errors | **Dashboard → Recent jobs**, or `GET /api/v1/jobs` |
| Logins and every change | Table `audit_log` in `/var/lib/arilbox/arilbox.db` |

## Two-factor authentication

Under **Settings → Two-factor authentication**, choose **Set up**, scan the QR code with an
authenticator app and enter the code it shows. You then get 10 recovery codes: save them (e.g.
download the file) somewhere other than your phone. From then on, logging in asks for the current
code from the app; a recovery code works instead, once each.

If you lose both the phone and the recovery codes, turn two-factor authentication off on the
server and log in with your password:

```bash
sudo arilboxd reset-2fa
```

This works while the service runs and is recorded in the audit log.

## API tokens

For scripts and automation, create a token under **Settings → API tokens**. It is shown once;
copy it then. Send it in the `Authorization` header:

```bash
TOKEN=arb_…                                     # better: read it from a file only you can read
curl -k -H "Authorization: Bearer $TOKEN" https://server:8443/api/v1/containers
curl -k -H "Authorization: Bearer $TOKEN" -H 'Content-Type: application/json' \
  -d '{"name":"web"}' https://server:8443/api/v1/containers          # returns a job ID
```

A token can do everything you can in the API, except log out, change the password, manage tokens
or change two-factor authentication. Calls made with a token are recorded in the audit log with
the token's name. Revoke a token you no longer need, or one that may have leaked; it stops working
at once. Changing your password does not revoke tokens.

## Upgrading

```bash
sudo apt install ./arilbox_<new version>_amd64.deb
```

The package restarts the service. Containers keep running. Database changes are applied
automatically at start. Your `/etc/arilbox/config.toml` is kept; if the new package ships a
changed default, `dpkg` asks what to do.

## Backups

Back up these together:

| What | Why |
|---|---|
| `/etc/arilbox/` | Configuration and TLS certificate |
| `/var/lib/arilbox/arilbox.db` | Containers, apps, settings, users, jobs, audit log. Copy it while the service is stopped, or with `sqlite3 arilbox.db ".backup /path/backup.db"` |
| `/var/lib/arilbox/secret.key` | **Required** to read the secret app settings in the database. Without it, those settings are lost |
| `/var/lib/lxc/<name>/config` | Each container's LXC configuration |
| The ZFS datasets under `<pool>/arilbox` | Containers' root filesystems and data volumes: `zfs snapshot -r tank/arilbox@backup`, then `zfs send -R` to another machine |

Scheduled backups are planned for a later version (M6).

## Uninstalling

```bash
sudo apt remove arilbox        # stops the service; configuration and data stay
sudo apt purge arilbox         # also deletes /etc/arilbox and /var/log/arilbox
```

Neither removes your containers, apps or data. Containers that were running keep running (they
just aren't managed any more). Their files stay in `/var/lib/arilbox`, `/var/lib/lxc/<name>` and
the ZFS datasets under `<pool>/arilbox`. Remove those yourself if you no longer need them: stop
the containers (`sudo lxc-stop -n <name>`), then `sudo lxc-destroy -n <name>` and
`sudo zfs destroy -r tank/arilbox`. Also delete the bridge, `sudo ip link delete arilbox0`, and
the firewall table, `sudo nft delete table ip arilbox`.

## Troubleshooting

**The setup link is gone or expired.** Restart the service; while no admin account exists, every
start logs a new link: `sudo journalctl -u arilboxd -g setup_url`.

**Dashboard: storage "unavailable" or "No storage pool is configured".** The pool isn't imported
(`sudo zpool import` lists importable pools), ZFS isn't installed, or `[[storage]]` is still
commented out in the config. Fix it and restart the service.

**Containers get no IP address, and the log repeats `failed to create listening socket … Address
already in use`.** Something else holds DNS or DHCP on the bridge address. Run
`sudo ss -lunp | grep -E ':(53|67) '` to see what.

- A full `dnsmasq` package with its own service listening on all interfaces: configure it with
  `bind-interfaces` and `except-interface=arilbox0`, or disable it.
- A leftover dnsmasq from a daemon that was killed hard: Arilbox stops it at its next start.
  `pgrep -a dnsmasq` shows each one's interface. Never stop the one for `lxcbr0`, which belongs
  to Debian's LXC.

**Containers have no internet after `systemctl restart nftables`.** Debian's
`/etc/nftables.conf` begins with `flush ruleset`, which also deletes Arilbox's NAT table. Run
`sudo systemctl restart arilboxd` to recreate it. At boot, Arilbox starts after `nftables`, so
this only happens when nftables is reloaded later.

**An app is "unhealthy".** Open **Containers → (app) → Console** and run
`systemctl status 'app-*'` and `podman logs <service>`. The app's container is a normal Debian
system.

**GPU missing in a container.** Check `nvidia-smi` on the host, then that `nvidia-container-cli
info` works on the host (it comes from `nvidia-container-toolkit`), then restart the container.
