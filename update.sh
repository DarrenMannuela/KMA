#!/bin/sh
# Updates this stack after a code change: takes a backup first, then
# rebuilds and restarts whatever changed.
#   ./update.sh
#
# The three KMA stacks start in this order: this one first (it creates
# kma_network), then KMA-Auth, then KMA-Frontend.
set -eu
cd "$(dirname "$0")"

# The watchdog leaves things alone meanwhile, rather than report the restart
# as an outage. Left in place when update-all.sh made it: that removes it.
pause=../.kma-maintenance
if [ ! -e "$pause" ] && touch "$pause" 2>/dev/null; then
  trap 'rm -f "$pause"' EXIT
fi

echo "Backing up before the update..."
if docker compose ps --status running --services | grep -qx backup; then
  docker compose exec -T backup sh /backup.sh
else
  docker compose run --rm --no-deps backup sh /backup.sh
fi

docker compose up -d --build
docker compose ps
