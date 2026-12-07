#!/usr/bin/env bash
# remote-go.sh <go args...>   e.g.  scripts/remote-go.sh test ./...
# Heavy Go jobs run on the build server, never on this Mac. lab-remote.sh wants a
# worktree root with src/, so the module is staged as <stage>/src first.
set -euo pipefail
HERE="$(cd "$(dirname "$0")/.." && pwd)"
STAGE="${TMPDIR:-/tmp}/gocam-stage"
mkdir -p "$STAGE/src"
rsync -a --delete --exclude .git --exclude bin "$HERE"/ "$STAGE/src/"
exec "$HOME/bin/serverlab/lab-remote.sh" gocam "$STAGE" bash -c 'cd src && go "$@"' _ "$@"
