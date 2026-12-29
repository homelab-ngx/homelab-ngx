#!/usr/bin/env bash
# update-hashes.sh: refresh the dependency hashes in nix/pkgs/homelab.nix,
# after go.mod/go.sum (daemon) or package-lock.json (dashboard) changed.
#   scripts/update-hashes.sh [daemon|dashboard|all]    (default: all)
#
# iets downloads the dependencies and prints their hash, whatever hash the
# file holds. A stale one is replaced, and then the package is built. The file
# keeps its hash when the download fails.
#
# It runs itself through `make update-hashes`, which takes the build lock and
# enters the iets dev shell: that shell has the iets that flake.lock pins, and
# sets HOMELAB_IETS_SHELL.
set -euo pipefail

die() { echo "update-hashes: $*" >&2; exit 1; }

target=${1:-all}
case $target in
  daemon | dashboard) packages=("$target") ;;
  all) packages=(daemon dashboard) ;;
  *) echo "usage: scripts/update-hashes.sh [daemon|dashboard|all]" >&2; exit 2 ;;
esac

cd "$(git rev-parse --show-toplevel)"
file=nix/pkgs/homelab.nix

if [ -z "${HOMELAB_IETS_SHELL:-}" ]; then
  [ "$(uname -s)" = Linux ] || die "the packages build only on Linux; run this there"
  exec make --no-print-directory update-hashes TARGET="$target"
fi

# refresh <package> <dependencies attribute> <field in $file>
refresh() {
  local package=$1 field=$3 old new text
  echo "==> $package: $field"
  old=$(sed -n "s|^ *$field = \"\(sha256-[^\"]*\)\";\$|\1|p" "$file")
  [[ $old =~ ^sha256-[A-Za-z0-9+/]{43}=$ ]] || die "$file does not hold one $field = \"sha256-…\""
  new=$(iets prefetch ".#$package.$2") || die "could not fetch the $package dependencies; $field is unchanged"
  [[ $new =~ ^sha256-[A-Za-z0-9+/]{43}=$ ]] || die "iets printed no hash for $package.$2: '$new'; $field is unchanged"
  if [ "$new" = "$old" ]; then
    echo "$field is current: $old"
    return
  fi
  text=$(sed "s|^\( *$field = \"\)sha256-[^\"]*\";\$|\1$new\";|" "$file")
  printf '%s\n' "$text" >"$file"
  echo "$field was $old"
  echo "$field is  $new"
}

for package in "${packages[@]}"; do
  case $package in
    daemon) refresh daemon goModules vendorHash ;;
    dashboard) refresh dashboard npmDeps dashboardNpmDepsHash ;;
  esac
done

echo "==> Building ${packages[*]}"
for package in "${packages[@]}"; do
  # never: a mismatch here is a failure, not one more hash to rewrite.
  iets --iets-option fix-hashes never build ".#$package" || die "the $package build failed"
done
echo "The hashes are current, and ${packages[*]} built."
