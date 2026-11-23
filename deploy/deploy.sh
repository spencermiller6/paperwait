#!/usr/bin/env bash
# Build paperwait for linux/amd64 and install it on a server over SSH.
# Usage: deploy/deploy.sh [user@]host
# The remote user needs sudo. Safe to re-run; it also handles first-time setup.
set -euo pipefail

host="${1:?usage: deploy/deploy.sh [user@]host}"
root="$(cd "$(dirname "$0")/.." && pwd)"
bin="$(mktemp)"
trap 'rm -f "$bin"' EXIT

CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w" -o "$bin" "$root/cmd/paperwait"

scp -q "$bin" "$host:/tmp/paperwait.new"
scp -q "$root/deploy/paperwait.service" "$host:/tmp/paperwait.service.new"

# -t gives sudo a terminal to ask for the password on.
ssh -t "$host" 'set -e
  id paperwait >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/paperwait --shell /usr/sbin/nologin paperwait
  sudo install -m 0755 /tmp/paperwait.new /usr/local/bin/paperwait
  sudo install -m 0644 /tmp/paperwait.service.new /etc/systemd/system/paperwait.service
  rm -f /tmp/paperwait.new /tmp/paperwait.service.new
  sudo systemctl daemon-reload
  sudo systemctl enable paperwait >/dev/null 2>&1
  sudo systemctl restart paperwait
  sudo systemctl --no-pager --lines=5 status paperwait'
