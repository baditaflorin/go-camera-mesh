#!/usr/bin/env bash
# e2e/run.sh [--build-page] [--page-url URL] [--only detection,password,consume,serve] [--hub-bin FILE]
#
# One command: builds camhub from this checkout, takes the camera page (default: ../mesh-camera-node/docs,
# the committed build; --build-page builds it from source first; --page-url tests a deployed page instead),
# and runs e2e/harness.mjs in the Playwright container: real hub binary + real page in headless Chromium +
# a fake camera playing a photo of a person. --hub-bin tests a linux/amd64 camhub you already have (a release,
# say) instead of building one. Both steps run on a fleet build host through `fleet-job`
# (nothing heavy runs on this Mac). Results: PASS/FAIL lines, e2e/out/ (report.json, hub logs,
# screenshots); exit status 1 if any check failed. If the chosen host's CPU lacks SSE4.1 the browser step
# runs through ~/bin/serverlab/js-remote.sh instead. With --build-page the built page is also embedded in
# the camhub under test (not in this checkout; scripts/sync-page.sh does that).
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
NODE_REPO="$(cd "$ROOT/../mesh-camera-node" 2>/dev/null && pwd || true)"
IMAGE="${E2E_IMAGE:-mcr.microsoft.com/playwright:v1.58.2-noble}"
BUILD_PAGE=0; PAGE_URL=""; ONLY=""; HUB_BIN_FILE=""
while [ $# -gt 0 ]; do
  case "$1" in
    --build-page) BUILD_PAGE=1; shift;;
    --page-url) PAGE_URL="$2"; shift 2;;
    --only) ONLY="$2"; shift 2;;
    --hub-bin) HUB_BIN_FILE="$2"; shift 2;;
    -h|--help) sed -n '2,11p' "$0"; exit 0;;
    *) echo "unknown option $1" >&2; exit 64;;
  esac
done
STAGE="${TMPDIR:-/tmp}/camhub-e2e-stage"    # fixed, reused (rsync --delete keeps it clean)
GOSTAGE="${TMPDIR:-/tmp}/camhub-go-stage"
JOBS=()
cleanup() { [ ${#JOBS[@]} -eq 0 ] || fleet-job clean "${JOBS[@]}" >/dev/null 2>&1 || true; }
trap cleanup EXIT

# job DIR ARGS... : run `fleet-job submit --wait ARGS` with DIR as the tree. Sets JOB (its id) and RC.
job() {
  local dir="$1" out tries=0; shift
  out="$(mktemp)"
  while :; do
    RC=0
    (cd "$dir" && fleet-job submit --json --wait --logs 400 "$@") >"$out" || RC=$?
    # 242 (and 241): every build host is busy and nothing ran anywhere: wait for room, do not force it
    { [ "$RC" = 242 ] || [ "$RC" = 241 ]; } && [ "$tries" -lt "${E2E_BUSY_RETRIES:-30}" ] || break
    tries=$((tries + 1)); sleep 60
  done
  JOB="$(python3 -I -c 'import json,sys; d=json.load(open(sys.argv[1])); sys.stderr.write(d.get("log_tail","")); print(d.get("id",""))' "$out")"
  rm -f "$out"
  [ -z "$JOB" ] || JOBS+=("$JOB")
}

mkdir -p "$STAGE/page"
echo "== 1/3 camera page" >&2
if [ -n "$PAGE_URL" ]; then
  echo "using the deployed page $PAGE_URL" >&2
elif [ "$BUILD_PAGE" = 1 ]; then
  [ -n "$NODE_REPO" ] || { echo "no ../mesh-camera-node checkout" >&2; exit 1; }
  COMMIT="$(git -C "$NODE_REPO" log -1 --format=%H -- . ':(exclude)docs' | cut -c1-12)"
  LOGF="$STAGE.page-build.log"
  "$NODE_REPO/scripts/remote.sh" sh -c "export VITE_GIT_COMMIT=$COMMIT; npx tsc -b && npx vite build && cp docs/index.html docs/404.html" > "$LOGF" 2>&1 || { tail -30 "$LOGF" >&2; exit 1; }
  HOST="$(sed -n 's/^heavy-run: running on \([^ ]*\) .*/\1/p' "$LOGF" | tail -1)"
  [ -n "$HOST" ] || { echo "could not tell which server built the page" >&2; exit 1; }
  rsync -a --delete --exclude '*.map' -e "ssh -o BatchMode=yes" "$HOST:domainscope-lab/nodework/${KEY_PAGE:-meshcamnode}/docs/" "$STAGE/page/"
  echo "built the page from source ($COMMIT)" >&2
else
  [ -d "$NODE_REPO/docs" ] || { echo "no ../mesh-camera-node/docs (use --page-url or --build-page)" >&2; exit 1; }
  rsync -a --delete --exclude '*.map' --exclude '*.md' --exclude adr "$NODE_REPO/docs/" "$STAGE/page/"
  echo "using the committed page build in $NODE_REPO/docs" >&2
fi

# fleet-job pull puts files under ./fleet-job-<id>/
if [ -n "$HUB_BIN_FILE" ]; then
  echo "== 2/3 using $HUB_BIN_FILE" >&2
  cp "$HUB_BIN_FILE" "$STAGE/camhub"
else
  echo "== 2/3 build camhub (linux/amd64)" >&2
  mkdir -p "$GOSTAGE"
  rsync -a --delete --exclude .git --exclude bin --exclude e2e "$ROOT"/ "$GOSTAGE/"
  # `camhub serve` serves the page embedded in the program: embed the one just built
  [ "$BUILD_PAGE" = 0 ] || [ -n "$PAGE_URL" ] || "$GOSTAGE/scripts/sync-page.sh" "$STAGE/page" >&2
  job "$GOSTAGE" -- sh -c 'mkdir -p out && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=false -trimpath -ldflags "-s -w -X main.version=e2e" -o out/camhub ./cmd/camhub'
  [ "$RC" = 0 ] || { echo "build failed" >&2; exit "$RC"; }
  (cd "$STAGE" && fleet-job pull "$JOB" out/camhub >&2 && mv "fleet-job-$JOB/out/camhub" camhub && rm -r "fleet-job-$JOB")
fi
chmod +x "$STAGE/camhub"

echo "== 3/3 run in the Playwright container" >&2
rsync -a "$HERE/harness.mjs" "$HERE/package.json" "$STAGE/"
rsync -a --delete "$HERE/fixtures" "$STAGE/"
# The person detector is WebAssembly SIMD, which needs SSE4.1. Some build hosts are VMs with a generic CPU that lacks it (exit 77).
rm -rf "$HERE/out"
job "$STAGE" --image "$IMAGE" --cache camhub-e2e-npm:/cache \
  --env "PAGE_URL=$PAGE_URL" --env "E2E_ONLY=$ONLY" --env E2E_ROOT=/src --env CI=1 --env npm_config_cache=/cache \
  -- sh -c 'grep -qw sse4_1 /proc/cpuinfo || exit 77; mkdir -p out && npm install --no-audit --no-fund --loglevel=error >&2 && node harness.mjs; rc=$?; tar -czf results.tgz out; exit $rc'
if [ "$RC" = 77 ]; then
  # js-remote.sh chooses its own server; its Playwright container works on a copy laid out as <dir>/frontend
  echo "that build host has no SSE4.1: running through js-remote.sh instead" >&2
  LAB="${TMPDIR:-/tmp}/camhub-e2e-lab"
  mkdir -p "$LAB/frontend"
  rsync -a --delete --exclude 'fleet-job-*' "$STAGE"/ "$LAB/frontend/"
  RC=0
  # the report goes to stderr, so stdout carries only the results archive
  "$HOME/bin/serverlab/js-remote.sh" camhube2e "$LAB" --playwright env "PAGE_URL=$PAGE_URL" "E2E_ONLY=$ONLY" E2E_ROOT=/w/frontend sh -c \
    'mkdir -p out && npm install --no-audit --no-fund --loglevel=error >&2 && node harness.mjs >&2; rc=$?; tar -czf - out; exit $rc' > "$LAB/results.tgz" || RC=$?
  tar -xzf "$LAB/results.tgz" -C "$HERE" || echo "no results came back" >&2
elif [ -n "$JOB" ] && (cd "$STAGE" && fleet-job pull "$JOB" results.tgz >&2); then
  tar -xzf "$STAGE/fleet-job-$JOB/results.tgz" -C "$HERE" && rm -r "$STAGE/fleet-job-$JOB"
fi
echo "artifacts: $HERE/out (exit status $RC)" >&2
exit "$RC"
