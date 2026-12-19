#!/bin/sh
# Practises a restore without touching anything live:
#
#   ./backup/check.sh                                       the newest KMA backup
#   ./backup/check.sh backups/kma-<date>.sqlite.gz          a given one
#   ./backup/check.sh ../KMA-Auth/auth_backups/auth-<date>.sqlite.gz
#                                                           an auth (accounts) backup
#
# It unpacks the backup into a temporary folder and checks that copy:
# SQLite's integrity check, its foreign-key check, and every table's row
# count next to the live database's (opened read-only; the live one has
# moved on since the backup, so a few more rows there is normal). It also
# checks that the second copy (BACKUP_COPY_DIR in .env) holds the same file
# byte for byte, and that the photos backup from the same run unpacks. The
# temporary copy is deleted at the end. Nothing live is changed; to put a
# backup back for real, use restore.sh.
set -eu
cd "$(dirname "$0")/.."

file="${1:-}"
if [ -z "$file" ]; then
  file="$(ls -1t backups/kma-[0-9]*.sqlite.gz 2>/dev/null | head -n 1 || true)"
fi
if [ -z "$file" ] || [ ! -f "$file" ]; then
  echo "No backup found. Usage: ./backup/check.sh [backups/kma-<date>.sqlite.gz]"
  exit 1
fi

name="$(basename "$file")"
dir="$(cd "$(dirname "$file")" && pwd)"
case "$name" in
  auth-*) live="$dir/../auth_db_data/auth.sqlite"; envfile="$dir/../.env" ;;
  *)      live="db_data/kma.sqlite";               envfile=".env" ;;
esac
stamp="$(echo "$name" | sed -E 's/^[a-z]+-([0-9]{8}-[0-9]{6})\.sqlite\.gz$/\1/')"

failed=0
say() { printf '%-28s %s\n' "$1" "$2"; }

echo "Checking $file"
echo

# 1. It unpacks, and SQLite finds nothing wrong with it.
gzip -t "$file"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
gunzip -c "$file" > "$tmp/restored.sqlite"
integrity="$(sqlite3 "$tmp/restored.sqlite" 'PRAGMA integrity_check;' 2>&1 || true)"
if [ "$integrity" = "ok" ]; then say "Integrity check" "ok"; else say "Integrity check" "FAILED: $integrity"; failed=1; fi
fk="$(sqlite3 "$tmp/restored.sqlite" 'PRAGMA foreign_key_check;' 2>&1 || true)"
if [ -z "$fk" ]; then say "Links between records" "ok"; else say "Links between records" "BROKEN:"; echo "$fk" | head -n 10; failed=1; fi

# 2. What's in it, table by table, next to the live database.
echo
printf '%-28s %10s %10s\n' "Table" "Backup" "Live now"
tables="$(sqlite3 "$tmp/restored.sqlite" "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%' ORDER BY name;")"
for t in $tables; do
  in_backup="$(sqlite3 "$tmp/restored.sqlite" "SELECT COUNT(*) FROM \"$t\";")"
  in_live="?"
  if [ -f "$live" ]; then
    in_live="$(sqlite3 "file:$live?mode=ro" "SELECT COUNT(*) FROM \"$t\";" 2>/dev/null || echo '?')"
  fi
  printf '%-28s %10s %10s\n' "$t" "$in_backup" "$in_live"
done
echo

# 3. The second copy is the same file.
copydir=""
if [ -f "$envfile" ]; then
  copydir="$(sed -n 's/^BACKUP_COPY_DIR=//p' "$envfile" | tail -n 1 | sed "s#^~#$HOME#; s#\$HOME#$HOME#; s#\${HOME}#$HOME#")"
fi
if [ -z "$copydir" ]; then
  say "Second copy" "not set up (BACKUP_COPY_DIR in .env)"
elif [ ! -f "$copydir/$name" ]; then
  say "Second copy" "MISSING from $copydir"; failed=1
elif cmp -s "$file" "$copydir/$name"; then
  say "Second copy" "same file, in $copydir"
else
  say "Second copy" "DIFFERENT from the backup ($copydir)"; failed=1
fi

# 4. The photos from the same run (KMA only).
photos="$dir/kma-uploads-$stamp.tar.gz"
case "$name" in
  kma-*)
    if [ -f "$photos" ]; then
      if gzip -t "$photos" 2>/dev/null; then
        say "Photos backup" "$(tar -tzf "$photos" | grep -cv '/$') files, unpacks ok"
      else
        say "Photos backup" "DAMAGED: $photos"; failed=1
      fi
    else
      say "Photos backup" "none from this run"
    fi
    ;;
esac

echo
if [ "$failed" -eq 0 ]; then
  echo "This backup can be restored. (The temporary copy has been deleted.)"
else
  echo "Something is wrong with this backup; see above. Nothing live was changed."
  exit 1
fi
