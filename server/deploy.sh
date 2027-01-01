#!/bin/sh
# Sends the code in the three folders here to the server, then updates it
# there the way ./update.sh does on the Mac: a backup first, then rebuild.
# Run it on the Mac:
#
#   ./server/deploy.sh you@server            to /opt/kma on the server
#   ./server/deploy.sh you@server:/srv/kma   somewhere else
#
# Only code travels: never the data (db_data, uploads, the backups, the yearly files), the
# .env files, node_modules or .git; whatever each repository's .gitignore
# leaves out stays out. Uncommitted changes go too, so the server runs
# exactly what you tested here. (Or commit, push, and run
# KMA/server/update-all.sh --pull on the server: pick one way and keep to
# it.) The first time, it stops after copying and says how to run setup.sh.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
target=${1:-}
if [ -z "$target" ]; then
  echo "Usage: ./server/deploy.sh you@server[:/opt/kma]"
  exit 1
fi
case $target in
  *:*) host=${target%%:*} dir=${target#*:} ;;
  *) host=$target dir=/opt/kma ;;
esac
dir=${dir%/}

if ! ssh "$host" "mkdir -p '$dir' && test -w '$dir'"; then
  echo "Can't write to $dir on $host. Once, there: sudo mkdir -p $dir && sudo chown \$USER $dir"
  exit 1
fi

for repo in KMA KMA-Auth KMA-Frontend; do
  echo "Sending $repo..."
  # The .env.example files first: .gitignore's ".env.*" would leave them out.
  rsync -az --delete \
    --include=.env.example \
    --filter=':- .gitignore' \
    --exclude=.git --exclude=.env --exclude='.env.*' \
    --exclude=/db_data --exclude=/uploads --exclude=/backups --exclude=/arsip \
    --exclude=/auth_db_data --exclude=/auth_backups \
    --exclude='*.sqlite' --exclude='*.sqlite-*' --exclude=node_modules --exclude=/dist \
    --exclude=.DS_Store --exclude=.claude --exclude='*.log' \
    "$root/$repo/" "$host:$dir/$repo/"
done

if ssh "$host" "test -f '$dir/KMA/.env'"; then
  ssh -t "$host" "sh '$dir/KMA/server/update-all.sh'"
else
  echo
  echo "Copied. This server isn't set up yet; run setup there (with the bundle from export.sh, for a move):"
  echo "  ssh -t $host $dir/KMA/server/setup.sh [kma-move-<date>.tar]"
fi
