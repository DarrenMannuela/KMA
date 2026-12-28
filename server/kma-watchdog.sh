#!/bin/sh
# The server's watchdog. Every 5 minutes (kma-watchdog.timer) it checks
# that Docker runs and that the app, the backend and the auth service answer
# on this server, brings back whatever doesn't, and checks again before
# saying what happened, in the journal:
#
#   journalctl -u kma-watchdog        what it did (nothing, while all is well)
#
# Docker already restarts a crashed container and starts them all at boot;
# this is the net under that, for a container that stopped and wasn't
# brought back (on the Mac, on 2026-10-14, for 41 hours: README.md,
# Watchdog). It asks this server directly (KMA_LOCAL_URL,
# http://127.0.0.1:8088), not the Tailscale address, and leaves everything
# alone while a .kma-maintenance file younger than an hour sits next to the
# three folders (update-all.sh, update.sh, setup.sh and restore.sh make one
# while they work).
#
# KMA_ALERT_URL, when set (systemctl edit kma-watchdog), also gets each
# message as a POST: an https://ntfy.sh/<a-long-random-name> address puts
# them on a phone with the ntfy app. One message per problem: the same one
# again only after an hour, and "works again" once a problem it couldn't
# fix is over.
set -u
home=${KMA_HOME:-$(cd "$(dirname "$0")/../.." && pwd)}
base=${KMA_LOCAL_URL:-http://127.0.0.1:8088}
state=${KMA_WATCHDOG_STATE:-/var/tmp/kma-watchdog.state}
wait_s=${KMA_WAIT:-180}  # seconds Docker or a stack gets to come back
settle=${KMA_SETTLE:-30} # seconds for a second look before acting

if [ -n "$(find "$home" -maxdepth 1 -name .kma-maintenance -mmin -60 2>/dev/null)" ]; then
  exit 0
fi

send() {
  if [ -n "${KMA_ALERT_URL:-}" ]; then
    curl -fsS --max-time 10 -d "KMA: $1" "$KMA_ALERT_URL" >/dev/null 2>&1 || true
  fi
}
alert() { # key, message: always in the journal; sent on once per problem
  echo "$2"
  last_key='' last_time=0 now=$(date +%s)
  if [ -f "$state" ]; then read -r last_key last_time <"$state" || true; fi
  if [ "$1" != "$last_key" ] || [ $((now - ${last_time:-0})) -ge 3600 ]; then
    send "$2"
    echo "$1 $now" >"$state"
  fi
}
all_well() {
  last_key=''
  [ -f "$state" ] || return 0
  read -r last_key _ <"$state" || true
  case $last_key in
    *-down)
      rm -f "$state"
      echo "KMA works again"
      send "KMA works again"
      ;;
  esac
}

wait_for() { # seconds, command...: true as soon as the command succeeds
  end=$(($(date +%s) + $1))
  shift
  until "$@"; do
    [ "$(date +%s)" -lt "$end" ] || return 1
    sleep 5
  done
}
answers() { curl -fsS --max-time 10 -o /dev/null "$base$1" 2>/dev/null; }
docker_up() { docker info >/dev/null 2>&1; }
stacks_answer() { answers / && answers /api/v1/healthz && answers /auth/healthz; }
up() { # stack folders...
  for stack in "$@"; do
    echo "Starting the $stack stack again (docker compose up -d)"
    (cd "$home/$stack" && docker compose up -d) 2>&1 | sed 's/^/  /'
  done
}

# ── 1. Docker ───────────────────────────────────────────────────────────
docker_was_off=''
if ! docker_up; then
  docker_was_off=1
  echo "Docker isn't running: starting it"
  systemctl start docker 2>&1 | sed 's/^/  /'
  if ! wait_for "$wait_s" docker_up; then
    alert docker-down "Docker isn't running and didn't start, so KMA is offline (systemctl status docker)"
    exit 0
  fi
  # Docker starts the containers itself (restart: unless-stopped).
  wait_for "$wait_s" stacks_answer || true
fi

# ── 2. The stacks ───────────────────────────────────────────────────────
if ! stacks_answer && ! wait_for "$settle" stacks_answer; then
  # While nginx is down nothing behind it answers either, so then all three
  # are started, in their order: KMA first, since it makes the network the
  # other two join. (Starting a stack that's already up changes nothing.)
  if ! answers /; then
    what="KMA"
    up KMA KMA-Auth KMA-Frontend
  else
    what=''
    if ! answers /api/v1/healthz; then what="The backend" && up KMA; fi
    if ! answers /auth/healthz; then
      what="${what:+$what and the auth service}"
      what="${what:-The auth service}"
      up KMA-Auth
    fi
  fi
  if wait_for "$wait_s" stacks_answer; then
    if [ -n "$docker_was_off" ]; then
      alert docker-fixed "Docker had stopped, so KMA was offline; it runs again and KMA answers"
    else
      alert stacks-fixed "${what:-KMA} had stopped; started again, and it answers"
    fi
  else
    alert stacks-down "${what:-KMA} didn't come back after being started (docker compose ps, docker logs)"
    exit 0
  fi
elif [ -n "$docker_was_off" ]; then
  alert docker-fixed "Docker had stopped, so KMA was offline; it runs again and KMA answers"
fi

# ── 3. Tailscale, when this server has its container ────────────────────
# Staff can't reach KMA without it even while everything above answers.
ts_state() { docker inspect -f '{{.State.Status}} {{if .State.Health}}{{.State.Health.Status}}{{end}}' kma_tailscale 2>/dev/null; }
ts_fine() { [ "$(ts_state)" = "running healthy" ]; }
if docker inspect kma_tailscale >/dev/null 2>&1 && ! ts_fine && ! wait_for "$settle" ts_fine; then
  case $(ts_state) in
    "running starting") ;; # still coming up: it gets the wait below
    "running unhealthy")
      echo "Tailscale is unhealthy: restarting it"
      docker restart kma_tailscale >/dev/null
      ;;
    *) up KMA-Frontend ;;
  esac
  if wait_for "$wait_s" ts_fine; then
    alert tailscale-fixed "Tailscale had stopped or hung, so staff couldn't reach KMA; it works again"
  else
    alert tailscale-down "Tailscale isn't healthy, so staff can't reach KMA (docker logs kma_tailscale)"
    exit 0
  fi
fi

all_well
exit 0
