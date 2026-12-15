#!/usr/bin/env bash
# Copy the built camera page (mesh-camera-node/docs) into the program, so `camhub serve` can serve it.
# Run it after every page build, then commit internal/server/web/node.
set -euo pipefail
here="$(cd "$(dirname "$0")/.." && pwd)"
src="${1:-$here/../mesh-camera-node/docs}"
[ -f "$src/index.html" ] || { echo "no page build at $src (build mesh-camera-node first)" >&2; exit 1; }
rsync -a --delete --exclude '*.map' --exclude 'adr/' --exclude '*.md' "$src"/ "$here/internal/server/web/node/"
du -sh "$here/internal/server/web/node"
