#!/bin/bash
# Checks a built Arilbox .deb: control fields, file list, modes and owners,
# conffiles, maintainer scripts, and that no build-machine paths leaked into
# the binary. Usage: scripts/check-deb.sh build/arilbox_<version>_amd64.deb
set -euo pipefail

deb=${1:?usage: check-deb.sh <package.deb>}
fail=0
bad() { echo "check-deb: FAIL: $*" >&2; fail=1; }

field() { dpkg-deb --field "$deb" "$1"; }
[ "$(field Package)" = arilbox ] || bad "Package is not arilbox"
[ "$(field Architecture)" = amd64 ] || bad "Architecture is not amd64"
for dep in liblxc lxc dnsmasq-base nftables apparmor libc6; do
  [[ ", $(field Depends)" == *", $dep"* ]] || bad "Depends lacks $dep: $(field Depends)"
done
[[ $(field Recommends) == *zfsutils-linux* ]] || bad "Recommends lacks zfsutils-linux"
[[ $(field Maintainer) =~ ^.+\ \<.+@.+\>$ ]] || bad "Maintainer is not 'Name <email>'"

# Every file and directory, with mode and owner.
listing=$(dpkg-deb --contents "$deb")
want() { # mode path
  local line
  line=$(awk -v p="./$2" '$6 == p' <<<"$listing")
  [ -n "$line" ] || { bad "missing $2"; return; }
  [[ $line == "$1 root/root "* ]] || bad "$2: want $1 root/root, got: $line"
}
want -rwxr-xr-x usr/sbin/arilboxd
want drwxr-x--- etc/arilbox/
want -rw-r--r-- etc/arilbox/config.toml
want -rw-r--r-- usr/lib/systemd/system/arilboxd.service
want -rw-r--r-- usr/share/arilbox/catalog/apps/ollama/app.toml
want -rw-r--r-- usr/share/doc/arilbox/copyright
want -rw-r--r-- usr/share/doc/arilbox/THIRD-PARTY-LICENSES.gz
want -rw-r--r-- usr/share/doc/arilbox/changelog.Debian.gz
want -rw-r--r-- usr/share/doc/arilbox/README.md
want -rw-r--r-- usr/share/doc/arilbox/install.md
for app in ollama open-webui comfyui nextcloud cloudflared; do
  grep -q "\./usr/share/arilbox/catalog/apps/$app/app.toml$" <<<"$listing" || bad "catalog app $app missing"
done
if grep -vE '^[d-]' <<<"$listing" | grep -q .; then bad "links or special files in the package"; fi
if awk '{print $2}' <<<"$listing" | grep -qv '^root/root$'; then bad "files not owned by root"; fi
# Only our own paths, plus the standard parent directories.
while read -r path; do
  case "$path" in
  ./ | ./etc/ | ./usr/ | ./usr/sbin/ | ./usr/lib/ | ./usr/lib/systemd/ | ./usr/lib/systemd/system/ | ./usr/share/ | ./usr/share/doc/) ;;
  ./etc/arilbox/* | ./usr/sbin/arilboxd | ./usr/lib/systemd/system/arilboxd.service | ./usr/share/arilbox/* | ./usr/share/doc/arilbox/*) ;;
  *) bad "unexpected path in the package: $path" ;;
  esac
done < <(awk '{print $6}' <<<"$listing")

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
dpkg-deb --control "$deb" "$tmp/DEBIAN"
[ "$(cat "$tmp/DEBIAN/conffiles")" = /etc/arilbox/config.toml ] || bad "conffiles is not exactly /etc/arilbox/config.toml"
for s in postinst prerm postrm; do
  [ -x "$tmp/DEBIAN/$s" ] || bad "$s missing or not executable"
  sh -n "$tmp/DEBIAN/$s" || bad "$s: syntax error"
done

dpkg-deb --extract "$deb" "$tmp/root"
bin=$tmp/root/usr/sbin/arilboxd
for leak in "$HOME" /home/ /root/go; do
  if grep -qaF "$leak" "$bin"; then bad "the binary contains the build path $leak"; fi
done
if command -v systemd-analyze >/dev/null; then
  # Only unit syntax: the binary path does not exist on the build machine.
  out=$(systemd-analyze verify "$tmp/root/usr/lib/systemd/system/arilboxd.service" 2>&1 | grep -v "/usr/sbin/arilboxd" || true)
  [ -z "$out" ] || bad "systemd-analyze: $out"
fi
(cd "$tmp/root" && md5sum --quiet -c "$tmp/DEBIAN/md5sums") || bad "md5sums do not match"

if [ "$fail" != 0 ]; then
  exit 1
fi
echo "check-deb: OK $(basename "$deb") ($(field Version), Depends: $(field Depends))"
