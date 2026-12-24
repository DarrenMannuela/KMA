#!/bin/sh
# Packs what KMA needs to move to another computer into one file, for
# server/setup.sh to unpack there. Run it where KMA runs now (the Mac):
#
#   ./server/export.sh           fresh backups, packed; KMA keeps running
#                                here (a practice run, or a test server)
#   ./server/export.sh --final   the move itself: stops the backend and the
#                                auth service here first, so nothing changes
#                                after the backup, and the Mac's watchdog,
#                                so it doesn't start them again (on a
#                                server, its systemd watchdog)
#
# The file, kma-move-<date>.tar next to the three folders, holds the
# database, the photos, the accounts (their password hashes) and the two
# .env files (the shared key, the two-factor key, the mail password). Keep
# it to yourself: copy it straight to the server (scp), and delete it from
# both computers once the server runs.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
final=
case ${1:-} in
  --final) final=1 ;;
  "") ;;
  *)
    echo "Usage: ./server/export.sh [--final]"
    exit 1
    ;;
esac
umask 077

for f in KMA/.env KMA-Auth/.env; do
  [ -f "$root/$f" ] || {
    echo "$root/$f is missing: export.sh runs where KMA runs now."
    exit 1
  }
done

stamp=$(date +%Y%m%d-%H%M%S)
name=kma-move-$stamp
out=$root/$name.tar
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/$name/env"

if [ -n "$final" ]; then
  echo "This stops KMA on this computer (the backend and the auth service), so the"
  echo "backup is the last word: staff can't work until the server takes over."
  if [ "${KMA_YES:-}" = 1 ]; then
    answer=yes # the move kit asked already
  else
    printf 'Type yes to go on: '
    read -r answer
  fi
  if [ "$answer" != yes ]; then
    echo "Nothing was changed."
    exit 1
  fi
  plist=$HOME/Library/LaunchAgents/com.kma.watchdog.plist
  if [ -f "$plist" ] && launchctl list 2>/dev/null | grep -q com.kma.watchdog; then
    # -w: it stays off after the Mac restarts too, or it would start the
    # Mac's old copy again whenever the address didn't answer.
    launchctl unload -w "$plist"
    echo "Stopped the Mac's watchdog for good (launchctl load -w $plist starts it again)."
  fi
  if command -v systemctl >/dev/null 2>&1 && systemctl is-enabled --quiet kma-watchdog.timer 2>/dev/null; then
    # On a server, for a move back to the Mac: the same, for its watchdog.
    if [ "$(id -u)" = 0 ]; then systemctl disable --now kma-watchdog.timer; else sudo systemctl disable --now kma-watchdog.timer; fi
    echo "Stopped this server's watchdog (sudo systemctl enable --now kma-watchdog.timer starts it again)."
  fi
  (cd "$root/KMA" && docker compose stop backend)
  (cd "$root/KMA-Auth" && docker compose stop auth-backend)
fi

backup() { # stack folder, its backup service
  if (cd "$root/$1" && docker compose ps --status running --services | grep -qx "$2"); then
    (cd "$root/$1" && docker compose exec -T "$2" sh /backup.sh)
  else
    (cd "$root/$1" && docker compose run --rm --no-deps "$2" sh /backup.sh)
  fi
}
fresh() { # folder, file pattern: the newest such file made by this run
  find "$1" -maxdepth 1 -name "$2" -newer "$work/started" | sort | tail -n 1
}

touch "$work/started"
sleep 1
echo "Backing up..."
backup KMA backup
backup KMA-Auth auth-backup

db=$(fresh "$root/KMA/backups" 'kma-[0-9]*.sqlite.gz')
photos=$(fresh "$root/KMA/backups" 'kma-uploads-[0-9]*.tar.gz')
accounts=$(fresh "$root/KMA-Auth/auth_backups" 'auth-[0-9]*.sqlite.gz')
if [ -z "$db" ] || [ -z "$accounts" ]; then
  echo "The backups didn't come out (docker logs kma_backup, docker logs kma_auth_backup); nothing was packed."
  exit 1
fi
cp "$db" "$work/$name/kma.sqlite.gz"
cp "$accounts" "$work/$name/auth.sqlite.gz"
[ -z "$photos" ] || cp "$photos" "$work/$name/kma-uploads.tar.gz"
cp "$root/KMA/.env" "$work/$name/env/KMA.env"
cp "$root/KMA-Auth/.env" "$work/$name/env/KMA-Auth.env"
{
  echo "Packed by KMA/server/export.sh on $(hostname) at $(date '+%Y-%m-%d %H:%M')${final:+, KMA stopped there (--final)}."
  echo "Database: $(basename "$db")"
  echo "Photos:   ${photos:+$(basename "$photos")}"
  echo "Accounts: $(basename "$accounts")"
} >"$work/$name/ABOUT.txt"

# No macOS extras (._ files, extended attributes) for Linux's tar to trip on.
if [ "$(uname -s)" = Darwin ]; then
  COPYFILE_DISABLE=1 tar --no-xattrs --no-mac-metadata -cf "$out" -C "$work" "$name"
else
  tar -cf "$out" -C "$work" "$name"
fi

echo
echo "Packed $out ($(du -h "$out" | cut -f1 | tr -d ' ')):"
sed 's/^/  /' "$work/$name/ABOUT.txt"
echo
echo "Copy it to the server, then run setup there:"
echo "  scp $out you@server:"
echo "  ssh -t you@server /opt/kma/KMA/server/setup.sh $name.tar"
if [ -n "$final" ]; then
  echo
  echo "KMA is stopped on this computer. If the move has to wait, start it again:"
  echo "  (cd $root/KMA && docker compose start backend)"
  echo "  (cd $root/KMA-Auth && docker compose start auth-backend)"
fi
