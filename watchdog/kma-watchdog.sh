#!/bin/bash
# Checks that KMA's frontend, backend and auth service answer, and brings
# back whatever doesn't: Docker Desktop itself first, then the stacks, then
# the Tailscale address staff use. It says what happened in one notification
# per problem, only after checking that the fix worked.
#
# Why this exists: on 2026-10-14 the kma_backend and kma_auth_backend
# containers stopped cleanly (not a crash) while the Mac stayed up the whole
# time — Docker Desktop itself likely restarted (e.g. an auto-update) without
# bringing the containers back, despite `restart: unless-stopped` being set.
# Nobody noticed for ~41 hours. This is the safety net for that: it runs
# every 5 minutes via the com.kma.watchdog LaunchAgent (launchctl list |
# grep kma to check it's loaded) and self-heals within that window instead.
#
# Until 2026-12-25 it notified "was down — restarted it" every 5 minutes,
# three at a time, even when Docker Desktop wasn't running and nothing could
# be restarted (after the Mac restarted, Docker Desktop didn't open by
# itself): nearly all of its 6,000 log entries were that. Now it opens Docker
# Desktop, waits for it, and reports what actually happened.
#
# This file is the source of truth, version-controlled here so the watchdog
# itself isn't just loose, unbacked-up state on one Mac (see README.md's
# Watchdog section for the setup — it has to run from outside this repo,
# at ~/Library/Scripts/, for macOS's folder-access protection to allow a
# background process to execute it at all).

set -uo pipefail
# Appended, so launchd's short PATH gains Docker's and Tailscale's CLIs.
export PATH="$PATH:/usr/local/bin:/opt/homebrew/bin:/usr/bin:/bin:/usr/sbin:/sbin"

VSCODE=${KMA_HOME:-$HOME/Documents/vscode}
LOCAL=${KMA_LOCAL_URL:-http://127.0.0.1:8088}       # this Mac's nginx, directly
BASE=${KMA_URL:-https://kma.corvus-grouper.ts.net} # what staff open, through Tailscale
LOG=${KMA_WATCHDOG_LOG:-$HOME/Library/Logs/kma-watchdog.log}
STATE=${KMA_WATCHDOG_STATE:-$HOME/Library/Logs/kma-watchdog.state}
WAIT=${KMA_WAIT:-180}     # seconds Docker or a stack gets to come back
SETTLE=${KMA_SETTLE:-30}  # seconds for a second look before acting

log() { echo "[$(date '+%Y-%m-%d %H:%M:%S')] $*" >> "$LOG"; }

# The log stays small: its last 2,000 lines once it passes 1 MB.
if [ -f "$LOG" ] && [ "$(wc -c < "$LOG")" -gt 1000000 ]; then
  tail -n 2000 "$LOG" > "$LOG.tmp" && mv "$LOG.tmp" "$LOG"
fi

# Paused while update-all.sh, setup.sh or a restore.sh works (they make this
# file next to the three folders; one older than an hour is ignored).
if [ -n "$(find "$VSCODE" -maxdepth 1 -name .kma-maintenance -mmin -60 2>/dev/null)" ]; then
  exit 0
fi

notify() {
  osascript -e "display notification \"$1\" with title \"KMA Watchdog\"" >/dev/null 2>&1 || true
}

# One notification per problem: the same one again only after an hour, and
# "working again" once a problem it couldn't fix is over. Always logged.
alert() { # key, message
  local last_key='' last_time=0 now
  now=$(date +%s)
  if [ -f "$STATE" ]; then read -r last_key last_time < "$STATE" || true; fi
  if [ "$1" != "$last_key" ] || [ $((now - ${last_time:-0})) -ge 3600 ]; then
    notify "$2"
    echo "$1 $now" > "$STATE"
  fi
  log "$2"
}
all_well() {
  local last_key=''
  [ -f "$STATE" ] || return 0
  read -r last_key _ < "$STATE" || true
  case $last_key in
    *-down)
      rm -f "$STATE"
      notify "KMA is working again."
      log "KMA is working again."
      ;;
  esac
}

wait_for() { # seconds, command...: true as soon as the command succeeds
  local end=$(($(date +%s) + $1))
  shift
  until "$@"; do
    [ "$(date +%s)" -lt "$end" ] || return 1
    sleep 5
  done
}
answers() { curl -fsS --max-time 10 -o /dev/null "$1" 2>/dev/null; }
docker_up() { docker info >/dev/null 2>&1; }
stacks_answer() { answers "$LOCAL/" && answers "$LOCAL/api/v1/healthz" && answers "$LOCAL/auth/healthz"; }
address_answers() { answers "$BASE/api/v1/healthz"; }

# Just after the Mac starts, Docker Desktop not running yet is expected:
# starting it then is logged, not notified (failing to start still is).
boot=$(sysctl -n kern.boottime 2>/dev/null | sed -n 's/^{ sec = \([0-9]*\),.*/\1/p')
docker_back() {
  if [ -n "$boot" ] && [ $(($(date +%s) - boot)) -lt "${KMA_BOOT_GRACE:-900}" ]; then
    log "Docker Desktop started after the Mac did; KMA works."
  else
    alert docker-fixed "Docker Desktop had stopped (did the Mac restart?), so KMA was offline. It's started again, and KMA works."
  fi
}

# ── 1. Docker Desktop ───────────────────────────────────────────────────
docker_was_off=''
if ! docker_up; then
  docker_was_off=1
  log "Docker isn't running: opening Docker Desktop"
  open -g -a Docker >/dev/null 2>&1 || true
  if ! wait_for "$WAIT" docker_up; then
    alert docker-down "Docker Desktop isn't running and didn't start, so KMA is offline. Open Docker Desktop."
    exit 0
  fi
  log "Docker is running"
  # Docker starts the containers itself (restart: unless-stopped).
  wait_for "$WAIT" stacks_answer || true
fi

# ── 2. The stacks, asked on this Mac directly ───────────────────────────
# A short second look first: just after the Mac wakes, things answer late.
if ! stacks_answer && ! wait_for "$SETTLE" stacks_answer; then
  if ! answers "$LOCAL/"; then
    # Nothing behind nginx answers while it's down: all three, KMA first,
    # since it makes the network the other two join.
    stacks="KMA KMA-Auth KMA-Frontend"
    what="KMA"
  else
    stacks='' what=''
    if ! answers "$LOCAL/api/v1/healthz"; then stacks="KMA" what="KMA's backend"; fi
    if ! answers "$LOCAL/auth/healthz"; then
      stacks="$stacks KMA-Auth"
      what="${what:+$what and }KMA's sign-in service"
    fi
  fi
  for stack in $stacks; do
    log "$stack doesn't answer: docker compose up -d"
    (cd "$VSCODE/$stack" && docker compose up -d) >> "$LOG" 2>&1
  done
  if wait_for "$WAIT" stacks_answer; then
    if [ -n "$docker_was_off" ]; then
      docker_back
    else
      case $what in
        *" and "*) alert stacks-fixed "$what had stopped. Started them again, and they work." ;;
        *) alert stacks-fixed "${what:-KMA} had stopped. Started it again, and it works." ;;
      esac
    fi
  else
    alert stacks-down "${what:-KMA} didn't come back after being started. What happened: ~/Library/Logs/kma-watchdog.log"
    exit 0
  fi
elif [ -n "$docker_was_off" ]; then
  docker_back
fi

# ── 3. The address staff use ────────────────────────────────────────────
# KMA runs here, so when its address doesn't answer it's the way in:
# Tailscale, or this Mac's internet.
if ! address_answers && ! wait_for $((SETTLE * 2)) address_answers; then
  if ! tailscale status >/dev/null 2>&1; then
    log "Tailscale isn't connected: opening it"
    open -g -a Tailscale >/dev/null 2>&1 || true
    if wait_for $((SETTLE * 3)) address_answers; then
      alert tailscale-fixed "Tailscale wasn't connected, so staff couldn't reach KMA. It's connected again."
      exit 0
    fi
  fi
  alert address-down "KMA runs on this Mac, but $BASE doesn't answer. Is Tailscale connected, and is the internet up?"
  exit 0
fi

all_well
