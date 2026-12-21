#!/usr/bin/env bash
# e2e/nginx-check.sh: camhub behind a real nginx (deploy/nginx.conf), tested on the build server:
# camhub in proxy mode on 127.0.0.1, nginx in docker on 127.0.0.1:8443 with a throw-away certificate,
# and a Go client that does the whole phone/owner flow through it. Nothing touches your real nginx.
set -euo pipefail
HERE="$(cd "$(dirname "$0")" && pwd)"; ROOT="$(cd "$HERE/.." && pwd)"
STAGE="${TMPDIR:-/tmp}/camhub-nginx-stage"; mkdir -p "$STAGE/src"
rsync -a --delete --exclude .git --exclude e2e/node_modules --exclude e2e/out "$ROOT"/ "$STAGE/src/"
"$HOME/bin/serverlab/lab-remote.sh" camhub_nginx "$STAGE" bash -c '
set -euo pipefail
cd src
mkdir -p ../bin && CGO_ENABLED=0 go build -o ../bin/camhub ./cmd/camhub && CGO_ENABLED=0 go build -o ../bin/nginxcheck ./e2e/nginxcheck
cd ..
W=$PWD; D=$(mktemp -d); trap "kill \$HUB 2>/dev/null || true; docker rm -f camhub-nginx-test >/dev/null 2>&1 || true; rm -r $D" EXIT
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=cams.test -keyout $D/k.pem -out $D/c.pem >/dev/null 2>&1
sed -e "s/cams.example.org/cams.test/g" -e "s#/etc/letsencrypt/live/cams.test/fullchain.pem#/t/c.pem#" -e "s#/etc/letsencrypt/live/cams.test/privkey.pem#/t/k.pem#" -e "s/listen 443 ssl;/listen 8443 ssl;/" -e "/listen \[::\]:443/d" -e "/listen \[::\]:80/d" -e "s/listen 80;/listen 8081;/" src/deploy/nginx.conf > $D/site.conf
printf "events{}\nhttp{ include /t/site.conf; }\n" > $D/nginx.conf
$W/bin/camhub serve -domain cams.test -listen 127.0.0.1:8480 -data $D/data > $D/hub.log 2>&1 &
HUB=$!
for i in $(seq 50); do grep -q "/setup#" $D/hub.log && break; sleep 0.2; done
TOKEN=$(sed -n "s#.*/setup\#\([A-Za-z0-9_-]*\).*#\1#p" $D/hub.log | head -1)
docker run -d --name camhub-nginx-test --network host -v $D:/t:ro nginx:alpine nginx -c /t/nginx.conf -g "daemon off;" >/dev/null
for i in $(seq 50); do curl -sk --max-time 1 -o /dev/null https://127.0.0.1:8443/ && break; sleep 0.2; done
$W/bin/nginxcheck cams.test 127.0.0.1:8443 "$TOKEN"
'
