#!/usr/bin/env bash
# build.sh [--core] [VERSION]: the image (mkosi, Arch) and the core extension
# (core-extension.sh) into image/out, named for systemd-sysupdate:
#   homelab_VERSION.raw                     the whole disk (installer, VM; not
#                                           for an update, see below)
#   homelab_VERSION.efi                     the UKI
#   homelab_VERSION.root.UUID.raw           one root slot, and its verity hash
#   homelab_VERSION.root-verity.UUID.raw
#   core/homelab-core_VERSION.raw           the core system extension
# With --core, only the core extension is built into image/out/core (no sudo,
# no mkosi, no Arch build root).
# VERSION defaults to the newest release tag and the commit time in UTC
# (X.Y.Z.YYYYMMDDHHMM after tag vX.Y.Z; 0.0.YYYYMMDDHHMM before the first
# release). The same commit builds the same files, a later commit sorts after
# it, and a build of main sorts after the release it follows (0.1.0 <
# 0.1.0.202611190130) and before the next one (0.1.1). A release passes its
# own VERSION.
#
# mkosi runs in an Arch build root of the image's own snapshot, under
# systemd-nspawn: mkosi from nixpkgs cannot bootstrap Arch on NixOS (its
# pacman runs no package scriptlets, and its sandbox cannot reach the host's
# certificates). The build root is made once, shared by every checkout, in
# $HOMELAB_IMAGE_CACHE (default /var/cache/homelab-image). Needs sudo, or
# root: the image host's daemon builds its own updates with this script.
# HOMELAB_IMAGE_OUT moves the output (default image/out).
#
# mkosi keeps the snapshot's packages in the cache, so a second build
# downloads none, and a build whose download failed tries again (three
# tries) without fetching the same packages twice. HOMELAB_IMAGE_UPDATE=1 builds an update for the host it
# runs on (the daemon sets it): mkosi starts from the OS tree of the build
# before (Incremental=) when the packages are the same, and the whole-disk
# .raw, which only an installer needs, is removed.
set -euo pipefail
# Fixed umask so files this script creates (var-tree, SHA256SUMS) have the
# same permissions regardless of the caller's shell.
umask 022
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
core_only=0
if [ "${1:-}" = "--core" ]; then
  core_only=1
  shift
fi
if [ "$#" -gt 1 ]; then
  echo "usage: $0 [--core] [VERSION]" >&2
  exit 2
fi
if [ -n "${1:-}" ]; then
  version=$1
else
  # awk reads every line, so git never sees a closed pipe.
  base=$(git -C "$root" tag -l --sort=-v:refname | awk '!f && /^v[0-9]+\.[0-9]+\.[0-9]+$/ { sub(/^v/, ""); print; f = 1 }')
  version=${base:-0.0}.$(TZ=UTC git -C "$root" log -1 --format=%cd --date=format-local:%Y%m%d%H%M)
fi
cache=${HOMELAB_IMAGE_CACHE:-/var/cache/homelab-image}
out=${HOMELAB_IMAGE_OUT:-$here/out}
if [ "$core_only" -eq 1 ]; then
  echo "core $version"
  mkdir -p "$out/core"
  rm -f "$out"/homelab_"$version".* "$out/core/homelab-core_$version.raw"
  ext=$("$here/core-extension.sh")
  install -m644 "$ext/homelab-core.raw" "$out/core/homelab-core_$version.raw"
  (cd "$out/core" && LC_ALL=C sha256sum homelab-core_"$version".raw > SHA256SUMS)
  ls -l "$out/core"
  exit 0
fi
# Root (the daemon on the image host) needs no sudo, and may not have it.
sudo=sudo
[ "$(id -u)" = 0 ] && sudo=

# The snapshot every package comes from, the build root's included.
snapshot=$(sed -n 's/^Snapshot=//p' "$here/base/mkosi.conf")
# Arch's bootstrap tarball the build root starts from, and its sha256 from
# the archive's sha256sums.txt.
bootstrap_date=2026.11.01
bootstrap_sha256=655bc99849b80859173fa39338a6c910185e952173f6a1a61526cfa34ab8339c

arch_upstream=https://archive.archlinux.org
arch_mirror=${HOMELAB_ARCH_MIRROR:-https://dl.homelab-ngx.com/arch}
arch_mirror=${arch_mirror%/}
# Arch's live repository, for the build root's archlinux-keyring package only;
# the image's packages still come from the snapshot.
arch_live=${HOMELAB_ARCH_LIVE_MIRROR:-https://geo.mirror.pkgbuild.com}
arch_live=${arch_live%/}

buildroot=$cache/buildroot-${snapshot//\//-}
# mkosi's package cache and, for updates, its incremental cache, both for
# this snapshot only.
mkcache=$cache/mkosi-${snapshot//\//-}
update=${HOMELAB_IMAGE_UPDATE:-}
nspawn() {
  $sudo systemd-nspawn -q -D "$buildroot" --resolv-conf=copy-host --pipe \
    --setenv=PATH=/usr/local/sbin:/usr/local/bin:/usr/bin "$@" 2> >(grep -v 'future version of systemd-nspawn' >&2)
}

# The snapshot's archlinux-keyring is fixed at its date, and mkosi builds the
# image's keyring from the build root's copy and mounts it read-only while
# installing packages. Arch packager keys expire as time passes, so refresh
# only the keyring package from Arch's live repository when it is newer, in a
# temporary database: the snapshot mirrorlist and sync databases stay as they
# are. Fresh seeds run this before installing the snapshot tools; existing
# build roots run it before mkosi.
refresh_keyring() {
  # The script runs inside the build root, so its variables expand there.
  # shellcheck disable=SC2016
  nspawn --setenv=ARCH_LIVE="$arch_live" /usr/bin/bash -euo pipefail -c '
    live=$ARCH_LIVE
    tmp=$(mktemp -d)
    cleanup() { rm -rf -- "$tmp"; }
    trap cleanup EXIT
    mkdir -p "$tmp/db" "$tmp/cache" "$tmp/hooks"
    printf "[options]\nArchitecture = auto\nDisableSandbox\nSigLevel = Required DatabaseOptional\nLocalFileSigLevel = Required\n[core]\nServer = %s/\$repo/os/\$arch\n" "$live" > "$tmp/pacman.conf"
    try=1
    until pacman -Sy --noconfirm --config "$tmp/pacman.conf" --dbpath "$tmp/db" \
      --cachedir "$tmp/cache" --hookdir "$tmp/hooks" >/dev/null; do
      if [ "$try" = 3 ]; then
        echo "could not sync Arch live repository at $live" >&2
        exit 1
      fi
      sleep $((try * 5))
      try=$((try + 1))
    done
    want=$(pacman -Si --config "$tmp/pacman.conf" --dbpath "$tmp/db" archlinux-keyring |
      awk -F": " "/^Version/ {print \$2; exit}")
    if [ -z "$want" ]; then
      echo "archlinux-keyring not in Arch live repository at $live" >&2
      exit 1
    fi
    populate() {
      if ! pacman-key --populate archlinux >/dev/null 2>&1; then
        echo "could not populate the archlinux keyring in the build root" >&2
        exit 1
      fi
    }
    if have=$(pacman -Q archlinux-keyring 2>/dev/null | awk "{print \$2}") &&
      [ "$(vercmp "$want" "$have")" -le 0 ]; then
      populate
      exit 0
    fi
    echo "build root archlinux-keyring ${have:-missing} -> $want"
    arch=$(uname -m)
    pkg=archlinux-keyring-$want-any.pkg.tar.zst
    for file in "$pkg" "$pkg.sig"; do
      curl -fsSL --connect-timeout 30 --max-time 300 --retry 3 --retry-delay 5 \
        -o "$tmp/$file" "$live/core/os/$arch/$file"
    done
    pacman -U --noconfirm --config "$tmp/pacman.conf" --dbpath /var/lib/pacman \
      --cachedir "$tmp/cache" --hookdir "$tmp/hooks" --logfile /dev/null "$tmp/$pkg"
    populate
  '
}

if ! $sudo test -e "$buildroot/.ready"; then
  echo "build root for snapshot $snapshot"
  $sudo mkdir -p "$cache"
  tarball=$cache/archlinux-bootstrap-$bootstrap_date-x86_64.tar.zst
  if ! $sudo test -e "$tarball"; then
    iso_path=iso/$bootstrap_date/archlinux-bootstrap-$bootstrap_date-x86_64.tar.zst
    if ! $sudo curl -fsSL --connect-timeout 30 --max-time 300 --retry 3 --retry-delay 5 -o "$tarball" "$arch_mirror/$iso_path"; then
      $sudo rm -f "$tarball"
      [ "$arch_mirror" != "$arch_upstream" ] || exit 1
      echo "bootstrap not on $arch_mirror; falling back to $arch_upstream" >&2
      $sudo curl -fsSL --connect-timeout 30 --max-time 300 --retry 3 --retry-delay 5 -o "$tarball" "$arch_upstream/$iso_path"
    fi
  fi
  echo "$bootstrap_sha256  $tarball" | sha256sum -c --quiet
  $sudo rm -rf "$buildroot.tmp"
  $sudo mkdir -p "$buildroot.tmp"
  $sudo tar --numeric-owner --zstd -xpf "$tarball" -C "$buildroot.tmp" --strip-components=1 2> >(grep -v 'unknown extended header' >&2)
  # Inside systemd-nspawn on kernels without Landlock, pacman's download
  # sandbox fails to restrict the filesystem or switch to user alpm.
  $sudo sed -i 's/^DownloadUser =.*/DisableSandbox/' "$buildroot.tmp/etc/pacman.conf"
  {
    [ "$arch_mirror" = "$arch_upstream" ] || echo "Server = $arch_mirror/repos/$snapshot/\$repo/os/\$arch"
    echo "Server = $arch_upstream/repos/$snapshot/\$repo/os/\$arch"
  } | $sudo tee "$buildroot.tmp/etc/pacman.d/mirrorlist" >/dev/null
  $sudo rm -rf "$buildroot"
  $sudo mv "$buildroot.tmp" "$buildroot"
  nspawn /usr/bin/bash -c 'pacman-key --init >/dev/null 2>&1 && pacman-key --populate archlinux >/dev/null 2>&1'
  refresh_keyring
  nspawn /usr/bin/bash -c 'pacman -Syu --noconfirm --needed mkosi systemd-ukify dosfstools mtools erofs-utils squashfs-tools cpio zstd xz openssl git >/dev/null'
  $sudo touch "$buildroot/.ready"
else
  refresh_keyring
fi

# mkosi 27.1 concatenates microcode files in directory order (fixed upstream
# in b27c908b13). Patch the build root until Snapshot= moves past 27.1.
nspawn /usr/bin/python3 -c '
import pathlib, py_compile, mkosi
p = pathlib.Path(mkosi.__file__)
s = p.read_text()
t = s.replace("for p in amd.iterdir():", "for p in sorted(amd.iterdir()):").replace(
    "for p in intel.iterdir():", "for p in sorted(intel.iterdir()):"
)
if t != s:
    p.write_text(t)
    for opt in (0, 1):
        py_compile.compile(str(p), optimize=opt, doraise=True)
'

echo "image $version (snapshot $snapshot, $(nspawn /usr/bin/mkosi --version))"
mkdir -p "$out/core"
# An earlier build of the same version leaves root files with other UUIDs,
# which SHA256SUMS would list next to this build's.
$sudo rm -f "$out"/homelab_"$version".* "$out/core/homelab-core_$version.raw"
# Another snapshot's caches are of no further use.
$sudo find "$cache" -mindepth 1 -maxdepth 1 -name 'mkosi-*' ! -path "$mkcache" -exec rm -rf {} +
$sudo mkdir -p "$mkcache/images" "$mkcache/packages"

# The core extension first: the disk image is also the installer stick, and
# its /var starts with the core (where sysupdate keeps it) and the marker
# that starts the daemon in installer mode.
ext=$("$here/core-extension.sh")
install -m644 "$ext/homelab-core.raw" "$out/core/homelab-core_$version.raw"
tree=$out/var-tree
$sudo rm -rf "$tree"
mkdir -p "$tree/var/lib/extensions.d" "$tree/var/lib/extensions" "$tree/var/lib/homelab"
cp "$out/core/homelab-core_$version.raw" "$tree/var/lib/extensions.d/"
ln -s "/var/lib/extensions.d/homelab-core_$version.raw" "$tree/var/lib/extensions/homelab-core.raw"
echo "Remove this file and the system leaves installer mode." > "$tree/var/lib/homelab/installer"
find "$tree" ! -type l -exec chmod u+rw,go=rX {} +
$sudo chown -R 0:0 "$tree"

# mkosi's workspace is in the /out bind, so it renames its outputs into
# place: from another mount it copies them, gigabytes each time.
work=$out/.mkosi-work
# Stage image/base with normalized permissions (0644/0755) so git checkout
# umask does not leak into the root image or initrd.
base=$out/.mkosi-base
$sudo rm -rf "$base"
cp -a "$here/base" "$base"
find "$base" ! -type l -exec chmod u+rw,go=rX {} +
# pacman gives up on a download that stalls for 10 s, and the Arch archive
# stalls now and then. The packages it did fetch stay in the package cache,
# so another try fetches only the rest. Any other failure ends the build.
log=$(mktemp)
mirror=$arch_mirror
for try in 1 2 3 4; do
  $sudo rm -rf "$work"
  mkdir -p "$work"
  if nspawn --bind="$base:/work" --bind="$out:/out" --bind="$mkcache:/cache" --chdir=/work \
    /usr/bin/mkosi --mirror "$mirror" --image-version "$version" --output-directory /out --workspace-directory /out/.mkosi-work \
    --cache-directory /cache/images --package-cache-dir /cache/packages \
    ${update:+--incremental=yes} --extra-tree=/out/var-tree:/ --force build 2>&1 | tee "$log"; then
    break
  fi
  if [ "$try" = 4 ] || ! grep -q 'failed retrieving file' "$log"; then
    rm -f "$log"
    exit 1
  fi
  if [ "$mirror" != "$arch_upstream" ]; then
    echo "mirror $mirror failed to serve a file; falling back to $arch_upstream"
    mirror=$arch_upstream
    continue
  fi
  wait=$(((try - 1) * 15))
  [ "$wait" -gt 0 ] || wait=15
  echo "a package download failed (try $try of 4); waiting ${wait}s before trying again"
  sleep "$wait"
done
rm -f "$log"
$sudo rm -rf "$tree" "$work" "$base"
# An update needs no installer image; repart writes it with the split files.
[ -z "$update" ] || $sudo rm -f "$out/homelab_$version.raw"
$sudo chown -R "$(id -u):$(id -g)" "$out"

# sysupdate reads a manifest in each folder.
(cd "$out" && LC_ALL=C sha256sum homelab_"$version".efi homelab_"$version".root*.raw > SHA256SUMS)
(cd "$out/core" && LC_ALL=C sha256sum homelab-core_"$version".raw > SHA256SUMS)
ls -l "$out" "$out/core"
