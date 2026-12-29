#!/usr/bin/env bash
# core-extension.sh: build the core extension and print its store path. For
# build.sh.
#
# iets builds it (CONTRIBUTING.md, "Update iets"). `make core` and `make image`
# run in a shell with the iets that flake.lock pins, and a host that builds its
# own update has the one in its Live Extension. A host whose Live Extension is
# older than iets builds the pinned one with Nix first. The extension contains
# that same binary, so this builds nothing extra.
#
# The builds run in nix-daemon.service, under its limits, also for root.
# HOMELAB_BUILD_JOBS limits how many run at once: the host building its own
# update (the daemon sets 1) may have little memory to spare.
#
# This is not in build.sh because a change to build.sh makes the next release
# publish a new OS Image (scripts/image-key), and the extension is not part of
# that image.
set -euo pipefail
root=$(cd "$(dirname "$0")/.." && pwd)
jobs=${HOMELAB_BUILD_JOBS:-auto}

if ! iets=$(command -v iets); then
  echo "no iets here; building it with nix" >&2
  iets=$(nix --extra-experimental-features 'nix-command flakes' build --max-jobs "$jobs" \
    --no-link --print-out-paths "$root#iets")/bin/iets
fi
# builder: the extension must end up in this machine's store, whatever iets.toml says.
# fix-hashes: iets must not offer to rewrite a hash in the checkout.
# build-gc-root: it would keep every extension it builds from the store cleanup.
# A host runs this script from main with the iets it already has, which refuses
# an option it does not know: use only options that a released iets has.
exec "$iets" build --builder daemon --iets-option fix-hashes never --iets-option build-gc-root false \
  --max-jobs "$jobs" "$root#core-extension"
