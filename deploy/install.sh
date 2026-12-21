#!/bin/sh
# Install camhub as a systemd service on a Linux server (run as root):
#   curl -fsSL https://raw.githubusercontent.com/baditaflorin/go-camera-mesh/main/deploy/install.sh | sudo sh -s -- cams.example.org
# Behind your own nginx (it does the HTTPS; see deploy/nginx.conf), add --behind-proxy:
#   ... | sudo sh -s -- cams.example.org --behind-proxy
# Downloads the latest release for this machine, checks its SHA-256 against the release's SHA256SUMS,
# installs /usr/local/bin/camhub and a locked-down service, and prints where to find the setup link.
set -eu
DOMAIN="${1:-}"
MODE="${2:-}"
case "$MODE" in ""|--behind-proxy) ;; *) echo "unknown option $MODE" >&2; exit 64;; esac
if [ "$MODE" = --behind-proxy ]; then
  RUN="serve -domain $DOMAIN -listen 127.0.0.1:8480 -data /var/lib/camhub"
else
  RUN="serve -domain $DOMAIN -data /var/lib/camhub"
fi
case "$DOMAIN" in ""|*/*|*:*|*" "*) echo "usage: install.sh cams.example.org  (a bare domain name that points at this machine)" >&2; exit 64;; esac
[ "$(id -u)" = 0 ] || { echo "run as root (sudo)" >&2; exit 1; }
command -v systemctl >/dev/null || { echo "this installer needs systemd; see SERVER.md for Docker" >&2; exit 1; }
case "$(uname -m)" in x86_64|amd64) A=amd64;; aarch64|arm64) A=arm64;; *) echo "unsupported CPU $(uname -m)" >&2; exit 1;; esac
BASE=https://github.com/baditaflorin/go-camera-mesh/releases/latest/download
T="$(mktemp -d)"; trap 'rm -rf "$T"' EXIT
curl -fsSL -o "$T/camhub" "$BASE/camhub-linux-$A"
curl -fsSL -o "$T/SHA256SUMS" "$BASE/SHA256SUMS"
WANT="$(grep " camhub-linux-$A\$" "$T/SHA256SUMS" | cut -d' ' -f1)"
GOT="$(sha256sum "$T/camhub" | cut -d' ' -f1)"
[ -n "$WANT" ] && [ "$WANT" = "$GOT" ] || { echo "checksum mismatch: not installing" >&2; exit 1; }
install -m 0755 "$T/camhub" /usr/local/bin/camhub
cat > /etc/systemd/system/camhub.service <<UNIT
[Unit]
Description=camhub camera events service
After=network-online.target
Wants=network-online.target

[Service]
ExecStart=/usr/local/bin/camhub $RUN
DynamicUser=yes
StateDirectory=camhub
StateDirectoryMode=0700
AmbientCapabilities=CAP_NET_BIND_SERVICE
CapabilityBoundingSet=CAP_NET_BIND_SERVICE
NoNewPrivileges=yes
ProtectSystem=strict
ProtectHome=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectKernelTunables=yes
ProtectKernelModules=yes
ProtectControlGroups=yes
RestrictAddressFamilies=AF_INET AF_INET6
RestrictNamespaces=yes
LockPersonality=yes
MemoryDenyWriteExecute=yes
SystemCallFilter=@system-service
Restart=on-failure
RestartSec=3

[Install]
WantedBy=multi-user.target
UNIT
systemctl daemon-reload
systemctl enable --now camhub
echo
echo "camhub is running for https://$DOMAIN"
echo "The one-time setup link is in the log:  journalctl -u camhub | grep setup"
if [ "$MODE" = --behind-proxy ]; then
  echo "camhub listens on 127.0.0.1:8480. Now add the nginx site (deploy/nginx.conf in the repository, with your domain)"
  echo "and its certificate, then reload nginx. Nothing in nginx was changed by this script."
fi
