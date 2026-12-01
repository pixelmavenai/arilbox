# Installing Arilbox

## Requirements

| | |
|---|---|
| OS | Debian 13 (trixie), amd64, with the stock kernel (cgroups v2) |
| CPU and RAM | Any x86_64 CPU; virtualization extensions are not needed. 2 GB RAM for the platform, plus whatever your containers use |
| Storage | A ZFS pool. A spare disk or partition is best; a file works for trying it out |
| Network | Port 8443/tcp reachable from your browser |
| GPU (optional) | An NVIDIA card with the driver and `nvidia-container-toolkit` installed |

Arilbox runs as root, because it manages LXC, ZFS and networking. Install it on a server you
dedicate to it, not on a machine that already runs another container manager such as Proxmox,
LXD/Incus or Docker.

## 1. APT sources

ZFS is in Debian's `contrib` section and the NVIDIA driver is in `non-free`. Make sure
`/etc/apt/sources.list.d/debian.sources` lists all of these sections on each `Components:` line:

```
Components: main contrib non-free non-free-firmware
```

Then run `sudo apt update`.

## 2. ZFS

```bash
sudo apt install linux-headers-amd64 zfs-dkms zfsutils-linux
sudo modprobe zfs
```

`zfs-dkms` compiles the kernel module, which takes a few minutes. Next, create a pool. Arilbox
itself never creates or changes pools.

- **On a spare disk or partition (recommended).** This erases the disk:

  ```bash
  ls -l /dev/disk/by-id/                 # find the disk by its stable name
  sudo zpool create -o ashift=12 tank /dev/disk/by-id/<disk>
  ```

- **In a file (for testing only).** This is slower, and the file lives on your root filesystem:

  ```bash
  sudo truncate -s 100G /var/lib/arilbox-tank.img
  sudo zpool create tank /var/lib/arilbox-tank.img
  ```

  A pool in a file is not imported automatically at boot. After a reboot, run
  `sudo zpool import -d /var/lib/arilbox-tank.img tank`, then `sudo systemctl restart arilboxd`.

If your server already boots from ZFS (for example `rpool`), you can use that pool and skip
creating one.

## 3. Install the package

```bash
sudo apt install ./arilbox_1.0.0_amd64.deb
```

`apt` installs the dependencies (`lxc`, `dnsmasq-base`, `nftables`, `apparmor`). The service
`arilboxd` is enabled and started straight away.

## 4. Point Arilbox at the pool

Edit `/etc/arilbox/config.toml` and uncomment the storage example. Set the dataset to
`<your pool>/arilbox`:

```toml
[[storage]]
name = "local-zfs"
type = "zfs"
dataset = "tank/arilbox"

[defaults]
storage = "local-zfs"
```

```bash
sudo systemctl restart arilboxd
```

Arilbox creates `tank/arilbox` and the datasets below it. Until storage is configured, Arilbox
still runs, but it cannot create containers; the Dashboard says why.

## 5. Create the admin account

When there is no admin yet, Arilbox logs a one-time setup link at every start:

```bash
sudo journalctl -u arilboxd -g setup_url
```

The link looks like `https://<hostname>:8443/#/setup?token=…`. If your browser cannot resolve
that hostname, replace it with the server's IP address. Your browser will warn you about the
self-signed certificate; this is expected (see
[Configuration](configuration.md#tls-certificate) to use your own certificate). Then choose a
username and a password of at least 12 characters.

The link only works until the account exists. A restart prints a new one.

## 6. Optional: NVIDIA GPU

Arilbox passes the host's NVIDIA driver into containers with LXC's NVIDIA hook, which needs
`nvidia-container-cli` on the host.

1. Install the driver from Debian's `non-free` section:
   `sudo apt install nvidia-driver firmware-misc-nonfree`, then reboot. `nvidia-smi` should list
   your card.
2. Install `nvidia-container-toolkit` from NVIDIA's repository. Follow NVIDIA's instructions for
   Debian/Ubuntu (apt), which add their signing key and the repository, then run
   `sudo apt install nvidia-container-toolkit`.
3. Restart Arilbox: `sudo systemctl restart arilboxd`. The Dashboard shows a GPUs card, the
   "NVIDIA GPU" capability is available, and new containers and apps can use the GPU.

Without the driver, everything else works, and the GPU options don't appear.

## 7. First steps

- **Containers → Create:** a Debian 13 container gets an IP on `10.88.0.0/24` within seconds and
  can reach the internet.
- **App catalog → Install** (e.g. Open WebUI, or Ollama with a GPU): the first app install also
  builds the shared app template (a few minutes), then pulls the app's image.
- **Settings:** change your password, and see the version and license.

Next: [Configuration](configuration.md) · [Apps and GPUs](apps.md) · [Operations](operations.md)
