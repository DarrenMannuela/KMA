#!/bin/sh
# Says whether KMA's containers are up, waiting for any still starting
# (up to KMA_WAIT seconds, 180 unless set):
#
#   KMA/server/health.sh                  the backend, the auth service and the app
#   KMA/server/health.sh kma_backend      only the ones named
#
# Exits 1, with the last lines of its log, when one isn't healthy. The
# backup containers and Tailscale are listed too when they're here, but
# never waited for: a fresh backup container stays "starting" until its
# first check, two minutes in.
set -u
wait=${KMA_WAIT:-180}
named=$#
[ $# -gt 0 ] || set -- kma_backend kma_auth_backend kma_frontend

state() { # (docker inspect prints an empty line for a missing container, then fails)
  if out=$(docker inspect -f '{{.State.Status}}{{if .State.Health}} {{.State.Health.Status}}{{end}}' "$1" 2>/dev/null); then
    echo "$out"
  else
    echo "not there"
  fi
}

bad=0
for c in "$@"; do
  waited=0
  while :; do
    s=$(state "$c")
    case $s in
      "running healthy" | running | "running unhealthy" | exited* | dead* | "not there") break ;;
    esac
    [ "$waited" -ge "$wait" ] && break
    sleep 3
    waited=$((waited + 3))
  done
  case $s in
    "running healthy" | running) printf '  ✓ %-18s %s\n' "$c" "$s" ;;
    *)
      printf '  ✗ %-18s %s\n' "$c" "$s"
      docker logs --tail 20 "$c" 2>&1 | sed 's/^/      /'
      bad=1
      ;;
  esac
done

if [ "$named" -eq 0 ]; then
  for c in kma_tailscale kma_backup kma_auth_backup; do
    s=$(state "$c")
    [ "$s" = "not there" ] || printf '    %-18s %s\n' "$c" "$s"
  done
fi
exit $bad
