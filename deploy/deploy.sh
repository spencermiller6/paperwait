#!/usr/bin/env bash
# Build Paperwait for linux/amd64 and install it on a server over SSH, with
# its service, the admin site's and the admin API's (installed, but run only
# once enabled), and, if fail2ban is installed, a jail banning addresses that
# keep failing to log in.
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
scp -q "$root/deploy/paperwait-admin.service" "$host:/tmp/paperwait-admin.service.new"
scp -q "$root/deploy/paperwait-api.service" "$host:/tmp/paperwait-api.service.new"
scp -q "$root/deploy/fail2ban/paperwait-filter.conf" "$host:/tmp/paperwait-filter.conf.new"
scp -q "$root/deploy/fail2ban/paperwait-jail.conf" "$host:/tmp/paperwait-jail.conf.new"

# -t gives sudo a terminal to ask for the password on.
ssh -t "$host" 'set -e
  id paperwait >/dev/null 2>&1 || sudo useradd --system --home-dir /var/lib/paperwait --shell /usr/sbin/nologin paperwait
  sudo install -m 0755 /tmp/paperwait.new /usr/local/bin/paperwait
  sudo install -m 0644 /tmp/paperwait.service.new /etc/systemd/system/paperwait.service
  sudo install -m 0644 /tmp/paperwait-admin.service.new /etc/systemd/system/paperwait-admin.service
  sudo install -m 0644 /tmp/paperwait-api.service.new /etc/systemd/system/paperwait-api.service
  sudo systemctl daemon-reload
  sudo systemctl enable paperwait >/dev/null 2>&1
  sudo systemctl restart paperwait
  # The admin site and API run once enabled; if they are, they get the new version too.
  sudo systemctl try-restart paperwait-admin paperwait-api
  # Ban addresses that keep failing to log in, if fail2ban is installed. A
  # problem here is reported but does not undo the deploy.
  if [ -d /etc/fail2ban ]; then
    sudo install -m 0644 /tmp/paperwait-filter.conf.new /etc/fail2ban/filter.d/paperwait.conf
    sudo install -m 0644 /tmp/paperwait-jail.conf.new /etc/fail2ban/jail.d/paperwait.conf
    sudo systemctl reload fail2ban || echo "fail2ban did not reload; check it with: sudo fail2ban-client -t"
  fi
  rm -f /tmp/paperwait.new /tmp/paperwait.service.new /tmp/paperwait-admin.service.new /tmp/paperwait-api.service.new \
    /tmp/paperwait-filter.conf.new /tmp/paperwait-jail.conf.new
  sudo systemctl --no-pager --lines=5 status paperwait'
