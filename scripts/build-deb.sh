#!/bin/bash
# Builds the Debian package build/arilbox_<version>_amd64.deb (SPEC §16).
#
#   scripts/build-deb.sh            # as your user, from anywhere; no root needed
#
# Needs the development tools from CLAUDE.md (Go, Node/npm, lxc-dev,
# build-essential with dpkg-dev). Uses dpkg-deb only: no debhelper.
#
# It always builds the committed HEAD, from a fresh clone in build/src:
# uncommitted changes are never packaged (a warning says so), and the binary's
# version stamp is clean. If HEAD is tagged vX.Y.Z the package is X.Y.Z and
# the binary reports vX.Y.Z. Otherwise it is a development build
# <next>~dev+<UTC date>.<commit>, which sorts after the last release and
# before <next>. <next> is ARILBOX_NEXT_VERSION, or the newest release tag
# reachable from HEAD with its minor version raised (v1.0.0 → 1.1.0), or
# 1.0.0 without any tag.
#
# The Maintainer field defaults to the GitHub no-reply address; set
# DEB_MAINTAINER="Name <email>" to change it.
set -euo pipefail
umask 022 # package files must not be group- or world-writable

REPO=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
cd "$REPO"
OUT=$REPO/build
ROOT=$OUT/root
MAINTAINER=${DEB_MAINTAINER:-pixelmavenai <pixelmavenai@users.noreply.github.com>}

die() { echo "build-deb: $*" >&2; exit 1; }

for tool in go npm dpkg-deb dpkg-shlibdeps git gzip; do
  command -v "$tool" >/dev/null || die "$tool not found"
done

# --- version -----------------------------------------------------------------
if [ -n "$(git status --porcelain --untracked-files=no)" ]; then
  echo "build-deb: warning: uncommitted changes are not included; building HEAD" >&2
fi
commit=$(git rev-parse --short=12 HEAD)
tag=$(git tag --points-at HEAD --list 'v[0-9]*.[0-9]*.[0-9]*' | sort -V | tail -1)
if [ -n "$tag" ]; then
  version=${tag#v}
  release=1
else
  next=${ARILBOX_NEXT_VERSION:-}
  if [ -z "$next" ]; then
    last=$(git describe --tags --abbrev=0 --match 'v[0-9]*.[0-9]*.[0-9]*' 2>/dev/null || true)
    if [[ $last =~ ^v([0-9]+)\.([0-9]+)\.[0-9]+$ ]]; then
      next="${BASH_REMATCH[1]}.$((BASH_REMATCH[2] + 1)).0"
    else
      next=1.0.0
    fi
  fi
  version="$next~dev+$(date -u +%Y%m%d%H%M%S).$commit"
  release=0
fi
[[ $version =~ ^[0-9][0-9A-Za-z.+~]*$ ]] || die "bad version $version"
echo "build-deb: version $version"

# Reproducible timestamps: everything is dated at the commit.
SOURCE_DATE_EPOCH=$(git log -1 --format=%ct)
export SOURCE_DATE_EPOCH

rm -rf "$OUT"
mkdir -p "$ROOT/DEBIAN"
SRC=$OUT/src
git clone --quiet --no-checkout "$REPO" "$SRC"
git -C "$SRC" checkout --quiet --detach "$(git rev-parse HEAD)"
cd "$SRC"

# --- web UI and binary -------------------------------------------------------
(cd web && npm ci --no-audit --no-fund && ARILBOX_BUNDLED_LIST="$OUT/bundled.json" npm run build)
[ -s "$OUT/bundled.json" ] || die "the web build did not list its bundled packages"

install -d -m 0755 "$ROOT/usr/sbin"
ldflags="-s -w"
# A release reports its tag (from the module version); a dev build its package version.
[ "$release" = 1 ] || ldflags="$ldflags -X main.packageVersion=$version"
CGO_ENABLED=1 go build -trimpath -buildvcs=true -ldflags="$ldflags" -o "$ROOT/usr/sbin/arilboxd" ./cmd/arilboxd
if [ "$release" = 1 ]; then
  built=$(go version -m "$ROOT/usr/sbin/arilboxd" | awk '$1 == "mod" { print $3; exit }')
  [ "$built" = "$tag" ] || die "binary reports version $built, expected $tag"
fi

# --- files -------------------------------------------------------------------
install -d -m 0750 "$ROOT/etc/arilbox"
install -m 0644 packaging/config.toml "$ROOT/etc/arilbox/config.toml"
install -D -m 0644 packaging/arilboxd.service "$ROOT/usr/lib/systemd/system/arilboxd.service"

install -d -m 0755 "$ROOT/usr/share/arilbox/catalog"
cp -r catalog/apps "$ROOT/usr/share/arilbox/catalog/"
find "$ROOT/usr/share/arilbox" -type d -exec chmod 0755 {} +
find "$ROOT/usr/share/arilbox" -type f -exec chmod 0644 {} +

DOC=$ROOT/usr/share/doc/arilbox
install -d -m 0755 "$DOC"
install -m 0644 README.md "$DOC/README.md"
for f in docs/*.md; do
  install -m 0644 "$f" "$DOC/$(basename "$f")"
done
install -m 0644 packaging/deb/copyright.in "$DOC/copyright"
go run ./scripts/notices -npm-list "$OUT/bundled.json" -web web -o "$DOC/THIRD-PARTY-LICENSES"
date_rfc=$(date -u -R -d "@$SOURCE_DATE_EPOCH")
cat >"$DOC/changelog.Debian" <<EOF
arilbox ($version) unstable; urgency=medium

  * Built from commit $commit. See /usr/share/doc/arilbox/CHANGELOG.md.

 -- $MAINTAINER  $date_rfc
EOF
install -m 0644 CHANGELOG.md "$DOC/CHANGELOG.md"
gzip -9n "$DOC/THIRD-PARTY-LICENSES" "$DOC/changelog.Debian"

# --- control -----------------------------------------------------------------
# The shared-library dependencies (libc, liblxc) of the cgo binary.
shlib_dir=$(mktemp -d)
trap 'rm -rf "$shlib_dir"' EXIT
mkdir -p "$shlib_dir/debian"
printf 'Source: arilbox\n\nPackage: arilbox\nArchitecture: any\n' >"$shlib_dir/debian/control"
shlibs=$(cd "$shlib_dir" && dpkg-shlibdeps -O "$ROOT/usr/sbin/arilboxd" | sed -n 's/^shlibs:Depends=//p')
[[ $shlibs == *liblxc* ]] || die "dpkg-shlibdeps found no liblxc dependency: $shlibs"

for f in postinst prerm postrm; do
  install -m 0755 "packaging/deb/$f" "$ROOT/DEBIAN/$f"
done
install -m 0644 packaging/deb/conffiles "$ROOT/DEBIAN/conffiles"
size=$(du -sk --exclude=DEBIAN "$ROOT" | cut -f1)
sed -e "s|@VERSION@|$version|" -e "s|@MAINTAINER@|$MAINTAINER|" \
  -e "s|@INSTALLED_SIZE@|$size|" -e "s|@SHLIBS@|$shlibs|" \
  packaging/deb/control.in >"$ROOT/DEBIAN/control"
(cd "$ROOT" && find . -path ./DEBIAN -prune -o -type f -printf '%P\0' | sort -z | xargs -0 md5sum) >"$ROOT/DEBIAN/md5sums"
chmod 0644 "$ROOT/DEBIAN/md5sums"

deb=$OUT/arilbox_${version}_amd64.deb
dpkg-deb --root-owner-group -Zxz --build "$ROOT" "$deb" >/dev/null
cd "$REPO"
rm -rf "$SRC"
echo "build-deb: wrote $deb"
"$REPO/scripts/check-deb.sh" "$deb"
