#!/usr/bin/env bash
# e2e/run.sh [--build-page] [--page-url URL] [--only detection,password,consume,serve]
#
# One command: builds camhub from this checkout (on the build server), takes the camera page
# (default: ../mesh-camera-node/docs, the committed build; --build-page builds it from source first;
# --page-url tests a deployed page instead), and runs e2e/harness.mjs on the build server inside the
# Playwright container: real hub binary + real page in headless Chromium + a fake camera playing a
# photo of a person. Nothing heavy runs on this Mac. Results: PASS/FAIL lines, e2e/out/ (report.json,
# hub logs, screenshots); exit status 1 if any check failed.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
NODE_REPO="$(cd "$ROOT/../mesh-camera-node" 2>/dev/null && pwd || true)"
E2E_SRV="${E2E_SERVER:-0pipe_build_agent}"
IMAGE="${E2E_IMAGE:-mcr.microsoft.com/playwright:v1.58.2-noble}"
KEY=camhub_e2e
BUILD_PAGE=0; PAGE_URL=""; ONLY=""
while [ $# -gt 0 ]; do
  case "$1" in
    --build-page) BUILD_PAGE=1; shift;;
    --page-url) PAGE_URL="$2"; shift 2;;
    --only) ONLY="$2"; shift 2;;
    -h|--help) sed -n '2,11p' "$0"; exit 0;;
    *) echo "unknown option $1" >&2; exit 64;;
  esac
done
STAGE="${TMPDIR:-/tmp}/camhub-e2e-stage"   # fixed, reused (rsync --delete keeps it clean)
mkdir -p "$STAGE/page"

echo "== 1/4 build camhub (linux/amd64) on the build server" >&2
GOSTAGE="${TMPDIR:-/tmp}/gocam-stage"
mkdir -p "$GOSTAGE/src"
rsync -a --delete --exclude .git --exclude bin --exclude e2e "$ROOT"/ "$GOSTAGE/src/"
"$HOME/bin/serverlab/lab-remote.sh" gocam "$GOSTAGE" bash -c 'cd src && mkdir -p ../out && CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=e2e" -o ../out/camhub-e2e ./cmd/camhub' >&2
"$HOME/bin/serverlab/lab-fetch.sh" work/gocam/out/camhub-e2e "$STAGE/camhub"
chmod +x "$STAGE/camhub"

echo "== 2/4 camera page" >&2
if [ -n "$PAGE_URL" ]; then
  echo "using the deployed page $PAGE_URL" >&2
elif [ "$BUILD_PAGE" = 1 ]; then
  [ -n "$NODE_REPO" ] || { echo "no ../mesh-camera-node checkout" >&2; exit 1; }
  COMMIT="$(git -C "$NODE_REPO" log -1 --format=%H -- . ':(exclude)docs' | cut -c1-12)"
  LOGF="$STAGE/page-build.log"
  "$NODE_REPO/scripts/remote.sh" sh -c "export VITE_GIT_COMMIT=$COMMIT; npx tsc -b && npx vite build && cp docs/index.html docs/404.html" > "$LOGF" 2>&1 || { tail -30 "$LOGF" >&2; exit 1; }
  HOST="$(sed -n 's/^heavy-run: running on \([^ ]*\) .*/\1/p' "$LOGF" | tail -1)"
  [ -n "$HOST" ] || { echo "could not tell which server built the page" >&2; exit 1; }
  # remote.sh stages with a random key dir name per KEY (default meshcamnode)
  rsync -a --delete --exclude '*.map' -e "ssh -o BatchMode=yes" "$HOST:domainscope-lab/nodework/${KEY_PAGE:-meshcamnode}/docs/" "$STAGE/page/"
  echo "built the page from source ($COMMIT) on $HOST" >&2
else
  [ -d "$NODE_REPO/docs" ] || { echo "no ../mesh-camera-node/docs (use --page-url or --build-page)" >&2; exit 1; }
  rsync -a --delete --exclude '*.map' --exclude '*.md' --exclude adr "$NODE_REPO/docs/" "$STAGE/page/"
  echo "using the committed page build in $NODE_REPO/docs" >&2
fi

echo "== 3/4 stage on $E2E_SRV" >&2
rsync -a "$HERE/harness.mjs" "$HERE/package.json" "$STAGE/"
rsync -a "$HERE/fixtures" "$STAGE/"
SSH=(ssh -o BatchMode=yes "$E2E_SRV")
"${SSH[@]}" "mkdir -p ~/domainscope-lab/e2e/$KEY/work ~/domainscope-lab/e2e/$KEY/nm"
rsync -a --delete --exclude node_modules --exclude out -e "ssh -o BatchMode=yes" "$STAGE"/ "$E2E_SRV:domainscope-lab/e2e/$KEY/work/"

echo "== 4/4 run in the Playwright container" >&2
set +e
"${SSH[@]}" "L=\$HOME/domainscope-lab/e2e/$KEY; mkdir -p \$L/work/out; docker run --rm -i --memory 4g --memory-swap 4g --cpus 4 --ipc=host -u \$(id -u):\$(id -g) -e HOME=/tmp -e CI=1 -e PAGE_URL='$PAGE_URL' -e E2E_ONLY='$ONLY' -v \$L/work:/w -v \$L/nm:/w/node_modules -w /w $IMAGE sh -c 'npm install --no-audit --no-fund --loglevel=error >&2 && node harness.mjs'"
STATUS=$?
set -e
mkdir -p "$HERE/out"
rsync -a --delete -e "ssh -o BatchMode=yes" "$E2E_SRV:domainscope-lab/e2e/$KEY/work/out/" "$HERE/out/" 2>/dev/null || true
echo "artifacts: $HERE/out (exit status $STATUS)" >&2
exit "$STATUS"
