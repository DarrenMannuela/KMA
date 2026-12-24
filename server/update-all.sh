#!/bin/sh
# Updates the three stacks on this server in order, each taking a backup
# before it rebuilds (their own update.sh), then checks they're healthy:
#
#   KMA/server/update-all.sh           the code that's here (deploy.sh sends it)
#   KMA/server/update-all.sh --pull    fetch the newest commits from GitHub first
#
# The watchdog leaves KMA alone while this runs.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)

touch "$root/.kma-maintenance"
trap 'rm -f "$root/.kma-maintenance"' EXIT

if [ "${1:-}" = --pull ]; then
  for repo in KMA KMA-Auth KMA-Frontend; do
    echo "Pulling $repo..."
    git -C "$root/$repo" pull --ff-only
  done
fi

sh "$root/KMA/update.sh"
sh "$root/KMA-Auth/update.sh"
(cd "$root/KMA-Frontend" && docker compose up -d --build)
# Each rebuild leaves the image it replaced behind, a few hundred MB.
docker image prune -f >/dev/null
echo
sh "$here/health.sh"
