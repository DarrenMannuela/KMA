#!/bin/sh
# The server's watchdog. Every 5 minutes (kma-watchdog.timer) it checks
# that the app, the backend and the auth service answer on this server,
# and starts any stack that doesn't again, saying so in the journal:
#
#   journalctl -u kma-watchdog        what it did (nothing, while all is well)
#
# Docker already restarts a crashed container and starts them all at boot;
# this is the net under that, for a container that stopped and wasn't
# brought back (on the Mac, on 2026-10-14, for 41 hours: README.md,
# Watchdog). It asks this server directly (KMA_LOCAL_URL,
# http://127.0.0.1:8088), not the Tailscale address, and leaves everything
# alone while a .kma-maintenance file younger than an hour sits next to the
# three folders (update-all.sh and restore.sh make one while they work).
#
# KMA_ALERT_URL, when set (systemctl edit kma-watchdog), also gets each
# message as a POST: an https://ntfy.sh/<a-long-random-name> address puts
# them on a phone with the ntfy app.
set -u
home=${KMA_HOME:-$(cd "$(dirname "$0")/../.." && pwd)}
base=${KMA_LOCAL_URL:-http://127.0.0.1:8088}

if [ -n "$(find "$home" -maxdepth 1 -name .kma-maintenance -mmin -60 2>/dev/null)" ]; then
  exit 0
fi

tell() {
  echo "$*"
  if [ -n "${KMA_ALERT_URL:-}" ]; then
    curl -fsS --max-time 10 -d "KMA: $*" "$KMA_ALERT_URL" >/dev/null 2>&1 || true
  fi
}
answers() { curl -fsS --max-time 10 -o /dev/null "$base$1" 2>/dev/null; }
start() { # stack folder, what didn't answer
  tell "$2 didn't answer: starting $1 again"
  (cd "$home/$1" && docker compose up -d) 2>&1 | sed 's/^/  /'
}

# While nginx is down nothing behind it answers either, so then all three
# are started, in their order: KMA first, since it makes the network the
# other two join. (Starting a stack that's already up changes nothing.)
if ! answers /; then
  tell "The app (nginx) didn't answer: starting KMA, KMA-Auth and KMA-Frontend again"
  for stack in KMA KMA-Auth KMA-Frontend; do
    (cd "$home/$stack" && docker compose up -d) 2>&1 | sed 's/^/  /'
  done
else
  answers /api/v1/healthz || start KMA "The backend"
  answers /auth/healthz || start KMA-Auth "The auth service"
fi

# Tailscale, when this server has its container: staff can't reach KMA
# without it even while everything above answers.
if docker inspect kma_tailscale >/dev/null 2>&1; then
  case $(docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' kma_tailscale) in
    "running healthy" | "running starting") ;;
    "running unhealthy")
      tell "Tailscale was unhealthy: restarting it"
      docker restart kma_tailscale >/dev/null
      ;;
    *) start KMA-Frontend "Tailscale" ;;
  esac
fi
exit 0
