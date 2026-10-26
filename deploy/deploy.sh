#!/usr/bin/env bash
# Build myfeed for linux/amd64 and install it on a server over SSH.
# Usage: deploy/deploy.sh [user@]host
# The remote user needs sudo. Safe to re-run; it also handles first-time setup.
set -euo pipefail

host="${1:?usage: deploy/deploy.sh [user@]host}"
root="$(cd "$(dirname "$0")/.." && pwd)"
bin="$(mktemp)"
trap 'rm -f "$bin"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$bin" "$root/cmd/myfeed"

scp -q "$bin" "$host:/tmp/myfeed.new"
scp -q "$root/deploy/myfeed.service" "$host:/tmp/myfeed.service.new"

# -t gives sudo a terminal to ask for the password on.
ssh -t "$host" 'set -e
  id myfeed >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/myfeed --shell /usr/sbin/nologin myfeed
  sudo install -m 0755 /tmp/myfeed.new /usr/local/bin/myfeed
  sudo install -m 0644 /tmp/myfeed.service.new /etc/systemd/system/myfeed.service
  rm -f /tmp/myfeed.new /tmp/myfeed.service.new
  sudo systemctl daemon-reload
  sudo systemctl enable myfeed >/dev/null 2>&1
  sudo systemctl restart myfeed
  sudo systemctl --no-pager --lines=5 status myfeed'
