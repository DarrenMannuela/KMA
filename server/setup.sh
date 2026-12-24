#!/usr/bin/env bash
# Sets KMA up on a server of its own (Ubuntu or Debian; any Linux with
# Docker works), either fresh or moved over from the Mac. Run it on the
# server:
#
#   KMA/server/setup.sh                       a fresh start, no data yet
#   KMA/server/setup.sh kma-move-<date>.tar   a move: the data and settings
#                                             server/export.sh packed on the Mac
#   KMA/server/setup.sh --replace kma-move-<date>.tar
#                                             the same over an earlier run (a
#                                             practice copy): the data here is
#                                             set aside, not deleted
#
# The three folders sit side by side, for example /opt/kma/KMA,
# /opt/kma/KMA-Auth and /opt/kma/KMA-Frontend; a missing one is cloned
# from GitHub. Then, in order:
#   1. Docker and the tools: offers to install what's missing, and makes
#      Docker start when the server boots.
#   2. Settings: writes each stack's .env where there isn't one yet, from
#      the bundle or new (fresh secrets, the address staff will open).
#   3. Data: puts the bundle's database, photos and accounts in place, only
#      into an empty install unless --replace is given, which first moves
#      what's here to db_data/before-setup-<date>/ (and asks).
#   4. Starts KMA, then KMA-Auth, then KMA-Frontend, waiting for each.
#   5. Signs the Tailscale container in, when that's how staff reach KMA.
#   6. Installs the watchdog: a systemd timer that checks every 5 minutes.
# Running it again is safe: each step skips what's already done.
#
# The answers can come from the environment instead of questions, for an
# unattended install: KMA_URL, KMA_ADMIN_EMAIL, KMA_ADMIN_PASSWORD,
# KMA_SMTP_USERNAME, KMA_SMTP_APP_PASSWORD, KMA_BACKUP_COPY_DIR,
# TS_AUTHKEY, KMA_YES=1 (yes to every question), KMA_NO_WATCHDOG=1, and
# KMA_RUN=practice|move from the Desktop kit (changes only the closing words).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/../.." && pwd)
kma_env=$root/KMA/.env
auth_env=$root/KMA-Auth/.env
web_env=$root/KMA-Frontend/.env

if [ -t 1 ]; then bold=$'\033[1m' dim=$'\033[2m' off=$'\033[0m'; else bold='' dim='' off=''; fi
say() { printf '\n%s%s%s\n' "$bold" "$*" "$off"; }
ok() { printf '  ✓ %s\n' "$*"; }
note() { printf '  %s· %s%s\n' "$dim" "$*" "$off"; }
die() {
  printf '\n✗ %s\n' "$*" >&2
  exit 1
}
as_root() { if [ "$(id -u)" = 0 ]; then "$@"; else sudo "$@"; fi; }
asks() { [ -t 0 ] && [ "${KMA_YES:-}" != 1 ]; }

yes_no() { # question, default (y or n); true for yes
  local answer
  [ "${KMA_YES:-}" = 1 ] && return 0
  if ! [ -t 0 ]; then [ "$2" = y ]; return; fi
  read -r -p "  $1 $([ "$2" = y ] && echo '[Y/n]' || echo '[y/N]') " answer
  case ${answer:-$2} in [Yy]*) return 0 ;; *) return 1 ;; esac
}

ask() { # variable, question, default. A value already in the environment wins.
  local _answer=
  [ -n "${!1:-}" ] && return 0
  if asks; then read -r -p "  $2${3:+ [$3]}: " _answer; fi
  printf -v "$1" '%s' "${_answer:-${3:-}}"
}

ask_secret() { # variable, question. Typed without showing; may be left empty.
  local _answer=
  [ -n "${!1:-}" ] && return 0
  if asks; then
    read -r -s -p "  $2: " _answer
    echo
  fi
  printf -v "$1" '%s' "$_answer"
}

env_get() { # file, key: the value, without quotes around it
  [ -f "$1" ] || return 0
  sed -n "s/^$2=//p" "$1" | tail -n 1 | sed -e "s/^'\(.*\)'\$/\1/" -e 's/^"\(.*\)"$/\1/'
}

quote() { # a value written the way docker compose reads it back unchanged
  case $1 in
    *"'"*) die "A value can't contain a single quote ('): $2" ;;
    *[!A-Za-z0-9_./:@,+=-]*) printf "'%s'" "$1" ;; # spaces, $, !: kept literally
    *) printf '%s' "$1" ;;
  esac
}

env_set() { # file, key, value: replaces the line, or adds it at the end
  local tmp value
  value=$(quote "$3" "$2")
  tmp=$(mktemp "$1.XXXXXX")
  K=$2 V=$value awk 'BEGIN { k = ENVIRON["K"]; v = ENVIRON["V"] }
    index($0, k "=") == 1 { if (!done) print k "=" v; done = 1; next }
    { print }
    END { if (!done) print k "=" v }' "$1" >"$tmp"
  chmod 600 "$tmp"
  mv "$tmp" "$1"
}

running() { [ "$(docker inspect -f '{{.State.Running}}' "$1" 2>/dev/null)" = true ]; }

replace=
if [ "${1:-}" = --replace ]; then
  replace=1
  shift
fi
bundle=${1:-}
[ -z "$replace" ] || [ -n "$bundle" ] || die "--replace needs the bundle: setup.sh --replace kma-move-<date>.tar"
work=$(mktemp -d)
# A watchdog an earlier run installed leaves KMA alone while this runs: it
# stops and starts the containers itself.
pause_file=$root/.kma-maintenance
touch "$pause_file"
trap 'rm -rf "$work"; rm -f "$pause_file"' EXIT

[ "$(uname -s)" = Linux ] || die "This is for a Linux server. On the Mac, KMA runs as README.md's Deployment topology describes."

# ── 1. Docker and the tools ─────────────────────────────────────────────
say "1/6  Docker and the tools"
missing=()
for tool in curl openssl sqlite3 git rsync; do
  command -v "$tool" >/dev/null || missing+=("$tool")
done
if [ ${#missing[@]} -gt 0 ]; then
  if command -v apt-get >/dev/null && yes_no "Install ${missing[*]} (apt)?" y; then
    as_root apt-get update -qq
    as_root apt-get install -y -qq "${missing[@]}" >/dev/null
    ok "installed ${missing[*]}"
  else
    die "Missing: ${missing[*]}. Install them and run this again."
  fi
fi

if ! command -v docker >/dev/null; then
  yes_no "Docker isn't installed. Install it now, with Docker's own script (get.docker.com)?" y ||
    die "Install Docker Engine first: https://docs.docker.com/engine/install/"
  curl -fsSL https://get.docker.com | as_root sh
fi
docker compose version >/dev/null 2>&1 ||
  die "Docker is here but its compose plugin isn't. On Ubuntu or Debian: sudo apt-get install docker-compose-plugin"
if ! docker info >/dev/null 2>&1; then
  if [ "$(id -u)" != 0 ] && as_root docker info >/dev/null 2>&1; then
    as_root usermod -aG docker "$(id -un)"
    die "Added $(id -un) to the docker group, so Docker works without sudo. Log out and back in, then run this again."
  fi
  die "Docker isn't running. Start it (sudo systemctl start docker) and run this again."
fi
ok "Docker $(docker version -f '{{.Server.Version}}'), compose $(docker compose version --short)"
if [ -d /run/systemd/system ]; then
  systemctl is-enabled --quiet docker 2>/dev/null || as_root systemctl enable docker >/dev/null 2>&1 || true
  if systemctl is-enabled --quiet docker 2>/dev/null; then
    ok "Docker starts by itself when the server boots"
  else
    note "Couldn't make Docker start at boot: sudo systemctl enable docker"
  fi
fi

# Where KMA itself was cloned from; deploy.sh's copies aren't clones.
git_base=${KMA_GIT_BASE:-$(git -C "$root/KMA" remote get-url origin 2>/dev/null || true)}
git_base=$(printf '%s' "$git_base" | sed 's#/KMA\(\.git\)\{0,1\}$##')
git_base=${git_base:-https://github.com/DarrenMannuela}
for repo in KMA-Auth KMA-Frontend; do
  if [ ! -d "$root/$repo" ]; then
    git clone -q "$git_base/$repo.git" "$root/$repo"
    ok "cloned $repo into $root"
  fi
done

# ── The bundle, checked before anything uses it ─────────────────────────
pack=
if [ -n "$bundle" ]; then
  [ -f "$bundle" ] || die "No such file: $bundle"
  tar -xf "$bundle" -C "$work" 2>/dev/null || die "$bundle doesn't unpack: is it from server/export.sh?"
  pack=$(find "$work" -mindepth 1 -maxdepth 1 -type d -name 'kma-move-*' | head -n 1)
  for f in kma.sqlite.gz auth.sqlite.gz env/KMA.env env/KMA-Auth.env; do
    [ -n "$pack" ] && [ -f "$pack/$f" ] || die "$bundle has no $f: is it from server/export.sh?"
  done
  for db in kma auth; do
    gzip -t "$pack/$db.sqlite.gz"
    gunzip -c "$pack/$db.sqlite.gz" >"$work/$db.sqlite"
    check=$(sqlite3 "$work/$db.sqlite" 'PRAGMA integrity_check;' 2>&1 || true)
    [ "$check" = ok ] || die "$db.sqlite in the bundle fails SQLite's integrity check, so nothing was changed: $check"
  done
  count() { sqlite3 "$work/kma.sqlite" "SELECT count(*) FROM $1;" 2>/dev/null || echo '?'; }
  ok "$(basename "$pack"): $(count clients) clients, $(count orders) orders, $(count invoices) invoices," \
    "$(sqlite3 "$work/auth.sqlite" 'SELECT count(*) FROM users;' 2>/dev/null || echo '?') accounts; both pass SQLite's integrity check"
fi

# ── 2. Settings ─────────────────────────────────────────────────────────
say "2/6  Settings (.env)"
records() { # database, query: how many records it holds; "?" when it can't tell
  # Counted in a copy: a database in WAL mode can't be opened read-only once
  # a clean stop has removed its -shm file, nor written to as another user.
  local copy count=
  copy=$(mktemp -d)
  if cp "$1" "$copy/db" 2>/dev/null && { [ ! -f "$1-wal" ] || cp "$1-wal" "$copy/db-wal"; }; then
    count=$(sqlite3 "$copy/db" "$2" 2>/dev/null || true)
  fi
  rm -rf "$copy"
  echo "${count:-?}"
}
stamp=$(date +%Y%m%d-%H%M%S)
kma_records="SELECT (SELECT count(*) FROM clients) + (SELECT count(*) FROM orders) + (SELECT count(*) FROM invoices);"
# Whether step 3 will put the bundle's data in place: when this server has
# none yet, or --replace. The settings go with the data, as the accounts
# need their keys (two-factor secrets are encrypted with
# AUTH_TOTP_ENCRYPTION_KEY), so a server set up before keeps its own
# settings only when it keeps its own data.
takes_data=
if [ -n "$pack" ] && { [ -n "$replace" ] || [ ! -s "$root/KMA/db_data/kma.sqlite" ] ||
  [ "$(records "$root/KMA/db_data/kma.sqlite" "$kma_records")" = 0 ]; }; then
  takes_data=1
fi
if [ -n "$pack" ] && [ -n "$replace" ] && [ -s "$root/KMA/db_data/kma.sqlite" ]; then
  echo "  --replace: the database, photos, accounts and settings on this server are set aside"
  echo "  (as before-setup-$stamp, not deleted) and the bundle's take their place."
  yes_no "Go on?" n || die "Nothing was changed."
fi
if [ -n "$pack" ]; then
  old_url=$(env_get "$auth_env" AUTH_APP_BASE_URL)
  for stack in KMA KMA-Auth; do
    env="$root/$stack/.env"
    if [ ! -f "$env" ]; then
      cp "$pack/env/$stack.env" "$env"
      chmod 600 "$env"
      ok "$stack/.env from the bundle"
    elif [ -n "$takes_data" ]; then
      mv "$env" "$env.before-setup-$stamp"
      cp "$pack/env/$stack.env" "$env"
      chmod 600 "$env" "$env.before-setup-$stamp"
      # The bundle's copy folder is the Mac's; this server's own stays.
      dir=$(env_get "$env.before-setup-$stamp" BACKUP_COPY_DIR)
      if [ -n "$dir" ] && [ -d "$dir" ]; then env_set "$env" BACKUP_COPY_DIR "$dir"; fi
      ok "$stack/.env from the bundle (this server's old one: $stack/.env.before-setup-$stamp)"
    else
      note "$stack/.env is already here: kept, as this server keeps its own data"
    fi
  done
  new_url=$(env_get "$auth_env" AUTH_APP_BASE_URL)
  if [ -n "$takes_data" ] && [ -f "$web_env" ] && [ -n "$old_url" ] && [ "$old_url" != "$new_url" ]; then
    # Made for the old address: made again below for the bundle's.
    mv "$web_env" "$web_env.before-setup-$stamp"
    note "KMA-Frontend/.env was for $old_url: set aside, a new one follows for $new_url"
  fi
fi

url=$(env_get "$auth_env" AUTH_APP_BASE_URL)
[ "$url" != http://localhost:5173 ] || url= # .env.example's development value isn't an answer
if [ -z "$url" ] && [ -z "${KMA_URL:-}" ] && asks; then
  cat <<'EOF'
  How will staff open KMA?
    1) Through Tailscale, as on the Mac: https://kma.<your-tailnet>.ts.net (recommended)
    2) An HTTPS address you've set up yourself, in front of port 8088
    3) On the shop's network only, plain http://<this server's address>
EOF
  how='' ts_name='' tailnet=''
  ask how "1, 2 or 3" 1
  case $how in
    1)
      ask ts_name "The device's name on the tailnet" kma
      ask tailnet "Your tailnet's DNS name (admin console, DNS page), e.g. tail1234.ts.net" ""
      [ -n "$tailnet" ] || die "The tailnet's DNS name is needed to know the address."
      KMA_URL=https://$ts_name.${tailnet#.}
      ;;
    2) ask KMA_URL "The address, e.g. https://kma.example.com" "" ;;
    3)
      ip=$(hostname -I 2>/dev/null | awk '{print $1}' || true)
      ask KMA_URL "The address staff will type, e.g. http://192.168.1.20" "${ip:+http://$ip}"
      ;;
    *) die "Pick 1, 2 or 3." ;;
  esac
fi
url=${url:-${KMA_URL:-}}
url=${url%/}
[ -n "$url" ] || die "Set KMA_URL to the address staff will open (e.g. https://kma.tail1234.ts.net) and run this again."
case $url in https://* | http://*) ;; *) die "The address has to start with https:// or http:// ($url)." ;; esac
host=${url#*://}
host=${host%%/*}
port=
case $host in *:*) port=${host##*:} host=${host%:*} ;; esac

key=$(env_get "$auth_env" AUTH_INTERNAL_KEY)
key=${key:-$(env_get "$kma_env" AUTH_INTERNAL_KEY)}
key=${key:-$(openssl rand -hex 32)}

if [ ! -f "$kma_env" ]; then
  cp "$root/KMA/.env.example" "$kma_env"
  env_set "$kma_env" AUTH_INTERNAL_KEY "$key"
  env_set "$kma_env" BACKUP_EVERY_DAYS 1
  ok "KMA/.env: new, daily backups"
fi
[ -n "$(env_get "$kma_env" AUTH_INTERNAL_KEY)" ] || env_set "$kma_env" AUTH_INTERNAL_KEY "$key"

made_password=
if [ ! -f "$auth_env" ]; then
  KMA_ADMIN_EMAIL=${KMA_ADMIN_EMAIL:-}
  KMA_ADMIN_PASSWORD=${KMA_ADMIN_PASSWORD:-}
  KMA_SMTP_USERNAME=${KMA_SMTP_USERNAME:-}
  KMA_SMTP_APP_PASSWORD=${KMA_SMTP_APP_PASSWORD:-}
  ask KMA_ADMIN_EMAIL "Email for the first admin account" ""
  [ -n "$KMA_ADMIN_EMAIL" ] || die "The first admin account needs an email (KMA_ADMIN_EMAIL)."
  ask_secret KMA_ADMIN_PASSWORD "Its password (Enter to have one made up)"
  if [ -z "$KMA_ADMIN_PASSWORD" ]; then
    KMA_ADMIN_PASSWORD=$(openssl rand -base64 24 | tr -d '/+=\n' | cut -c1-20)
    made_password=1
  fi
  note "Invites (Users page) are emailed through Gmail. Leave these empty to add them to KMA-Auth/.env later."
  ask KMA_SMTP_USERNAME "Gmail address that sends them" ""
  [ -z "$KMA_SMTP_USERNAME" ] || ask_secret KMA_SMTP_APP_PASSWORD "Its app password (Google Account, Security, App passwords)"

  cp "$root/KMA-Auth/.env.example" "$auth_env"
  chmod 600 "$auth_env"
  case $url in
    https://*)
      env_set "$auth_env" AUTH_ENV production
      env_set "$auth_env" AUTH_COOKIE_DOMAIN "$host"
      ;;
    *)
      # Plain http can't carry the Secure cookies production asks for.
      env_set "$auth_env" AUTH_ENV development
      env_set "$auth_env" AUTH_COOKIE_DOMAIN ""
      ;;
  esac
  env_set "$auth_env" AUTH_ALLOWED_ORIGINS "$url"
  env_set "$auth_env" AUTH_APP_BASE_URL "$url"
  env_set "$auth_env" AUTH_INTERNAL_KEY "$key"
  env_set "$auth_env" AUTH_TOTP_ENCRYPTION_KEY "$(openssl rand -hex 32)"
  env_set "$auth_env" AUTH_BOOTSTRAP_EMAIL "$KMA_ADMIN_EMAIL"
  env_set "$auth_env" AUTH_BOOTSTRAP_PASSWORD "$KMA_ADMIN_PASSWORD"
  env_set "$auth_env" AUTH_SMTP_USERNAME "$KMA_SMTP_USERNAME"
  env_set "$auth_env" AUTH_SMTP_APP_PASSWORD "$KMA_SMTP_APP_PASSWORD"
  env_set "$auth_env" BACKUP_EVERY_DAYS 1
  ok "KMA-Auth/.env: new, for $url, with fresh secrets"
fi
if [ -z "$(env_get "$auth_env" AUTH_TOTP_ENCRYPTION_KEY)" ]; then
  # Without it two-factor sign-in refuses every request.
  env_set "$auth_env" AUTH_TOTP_ENCRYPTION_KEY "$(openssl rand -hex 32)"
  ok "KMA-Auth/.env: added the missing two-factor key"
fi
[ "$(env_get "$auth_env" AUTH_INTERNAL_KEY)" = "$(env_get "$kma_env" AUTH_INTERNAL_KEY)" ] ||
  die "AUTH_INTERNAL_KEY differs between KMA/.env and KMA-Auth/.env; they have to match (KMA-Auth/AuthRotate.md)."

if [ ! -f "$web_env" ]; then
  cp "$root/KMA-Frontend/.env.example" "$web_env"
  case $url in
    https://*.ts.net)
      env_set "$web_env" KMA_WEB_BIND 127.0.0.1
      env_set "$web_env" KMA_WEB_PORT 8088
      env_set "$web_env" COMPOSE_PROFILES tailscale
      env_set "$web_env" TS_HOSTNAME "${host%%.*}"
      [ -z "${TS_AUTHKEY:-}" ] || env_set "$web_env" TS_AUTHKEY "$TS_AUTHKEY"
      ok "KMA-Frontend/.env: this server only (127.0.0.1:8088), and its own Tailscale device, ${host%%.*}"
      ;;
    https://*)
      env_set "$web_env" KMA_WEB_BIND 127.0.0.1
      env_set "$web_env" KMA_WEB_PORT 8088
      ok "KMA-Frontend/.env: this server only (127.0.0.1:8088), for your HTTPS proxy to pass $url to"
      ;;
    *)
      env_set "$web_env" KMA_WEB_BIND ""
      env_set "$web_env" KMA_WEB_PORT "${port:-80}"
      ok "KMA-Frontend/.env: port ${port:-80} on every network the server is on"
      ;;
  esac
  chmod 600 "$web_env"
fi

# A second copy of each backup, off this disk.
for env in "$kma_env" "$auth_env"; do
  dir=$(env_get "$env" BACKUP_COPY_DIR)
  if [ -n "$dir" ] && [ ! -d "$dir" ]; then
    env_set "$env" BACKUP_COPY_DIR ""
    note "BACKUP_COPY_DIR ($dir) isn't a folder on this server: cleared it in ${env#"$root"/}"
  fi
done
if [ -z "$(env_get "$kma_env" BACKUP_COPY_DIR)" ] || [ -z "$(env_get "$auth_env" BACKUP_COPY_DIR)" ]; then
  KMA_BACKUP_COPY_DIR=${KMA_BACKUP_COPY_DIR:-}
  note "Backups are also copied to a second folder, off this disk if you can: an external drive,"
  note "a NAS share, or a folder rclone sends to Google Drive (KMA/README.md, Backups)."
  ask KMA_BACKUP_COPY_DIR "That folder (Enter for none for now)" ""
  if [ -n "$KMA_BACKUP_COPY_DIR" ]; then
    copy=${KMA_BACKUP_COPY_DIR%/}
    mkdir -p "$copy/kma" "$copy/kma-auth" 2>/dev/null || as_root mkdir -p "$copy/kma" "$copy/kma-auth"
    # The accounts' backups hold password hashes.
    chmod 700 "$copy/kma-auth" 2>/dev/null || as_root chmod 700 "$copy/kma-auth"
    [ -n "$(env_get "$kma_env" BACKUP_COPY_DIR)" ] || env_set "$kma_env" BACKUP_COPY_DIR "$copy/kma"
    [ -n "$(env_get "$auth_env" BACKUP_COPY_DIR)" ] || env_set "$auth_env" BACKUP_COPY_DIR "$copy/kma-auth"
    ok "second copies go to $copy/kma and $copy/kma-auth"
  fi
fi
chmod 600 "$kma_env" "$auth_env" "$web_env"

# ── 3. Data ─────────────────────────────────────────────────────────────
say "3/6  Data"
mkdir -p "$root/KMA/db_data" "$root/KMA/uploads" "$root/KMA/backups" \
  "$root/KMA-Auth/auth_db_data" "$root/KMA-Auth/auth_backups"
chmod 700 "$root/KMA-Auth/auth_db_data" "$root/KMA-Auth/auth_backups" 2>/dev/null || true

place() { # database from the bundle, where it goes, its container, a query counting its records[, 1 to replace one holding records]
  local held aside what
  if [ -s "$2" ]; then
    held=$(records "$2" "$4")
    if [ "$held" = 0 ]; then
      # A database nothing was entered in yet, made by a start before this
      # step had run.
      what="a new, empty database"
    elif [ -n "$replace" ] || [ -n "${5:-}" ]; then
      what="holding $held records"
    else
      note "${2#"$root"/} already holds data: left as it is (setup.sh --replace or backup/restore.sh replaces it)"
      return 1
    fi
    # Set aside, never deleted. Inside db_data, which deploy.sh never touches.
    running "$3" && docker stop "$3" >/dev/null
    aside="$(dirname "$2")/before-setup-$stamp"
    mkdir -p "$aside"
    for f in "$2" "$2-wal" "$2-shm"; do
      if [ -f "$f" ]; then mv "$f" "$aside/"; fi
    done
    note "${2#"$root"/} ($what): moved to ${aside#"$root"/}"
  fi
  running "$3" && docker stop "$3" >/dev/null
  rm -f "$2-wal" "$2-shm"
  cp "$1" "$2"
  ok "${2#"$root"/} from the bundle"
}
if [ -n "$pack" ]; then
  if place "$work/kma.sqlite" "$root/KMA/db_data/kma.sqlite" kma_backend "$kma_records"; then
    if [ -f "$pack/kma-uploads.tar.gz" ]; then
      if [ -n "$replace" ] && [ -n "$(ls -A "$root/KMA/uploads")" ]; then
        # Their contents, not the folder: the backup container has the folder
        # itself mounted, and would keep backing up the moved one.
        mkdir -p "$root/KMA/db_data/before-setup-$stamp/uploads"
        find "$root/KMA/uploads" -mindepth 1 -maxdepth 1 -exec mv {} "$root/KMA/db_data/before-setup-$stamp/uploads/" \;
        note "KMA/uploads: the photos here moved to KMA/db_data/before-setup-$stamp/uploads"
      fi
      if [ -z "$(ls -A "$root/KMA/uploads")" ]; then
        tar -xzf "$pack/kma-uploads.tar.gz" -C "$root/KMA/uploads"
        ok "KMA/uploads from the bundle ($(find "$root/KMA/uploads" -type f | wc -l | tr -d ' ') photos and files)"
      else
        note "KMA/uploads already has files: left as they are"
      fi
    fi
    # The accounts move with the data, never on their own: whatever accounts
    # this server had are set aside with its settings. A start before this
    # step makes the first admin from .env, so an account database holding
    # only that one counts as new.
    admin=$(env_get "$auth_env.before-setup-$stamp" AUTH_BOOTSTRAP_EMAIL)
    admin=$(printf '%s' "${admin:-$(env_get "$auth_env" AUTH_BOOTSTRAP_EMAIL)}" | sed "s/'/''/g")
    place "$work/auth.sqlite" "$root/KMA-Auth/auth_db_data/auth.sqlite" kma_auth_backend \
      "SELECT count(*) FROM users WHERE lower(email) <> lower('$admin');" 1
  else
    note "so the accounts are left as they are too"
  fi
else
  if [ -s "$root/KMA/db_data/kma.sqlite" ]; then ok "KMA's database is already here"; else ok "starting with an empty database"; fi
fi

# ── 4. Start, in order ──────────────────────────────────────────────────
touch "$pause_file" # a slow first build can take a while
say "4/6  Starting KMA, KMA-Auth, then KMA-Frontend (the first build takes a few minutes)"
(cd "$root/KMA" && docker compose up -d --build)
sh "$here/health.sh" kma_backend
(cd "$root/KMA-Auth" && docker compose up -d --build)
sh "$here/health.sh" kma_auth_backend
(cd "$root/KMA-Frontend" && docker compose up -d --build frontend)
sh "$here/health.sh" kma_frontend

# ── 5. Tailscale ────────────────────────────────────────────────────────
case ",$(env_get "$web_env" COMPOSE_PROFILES)," in
  *,tailscale,*)
    say "5/6  Tailscale"
    cd "$root/KMA-Frontend"
    if [ -n "$(env_get "$web_env" TS_AUTHKEY)" ] ||
      docker compose run --rm --no-deps --entrypoint sh tailscale -c 'test -s /var/lib/tailscale/tailscaled.state' >/dev/null 2>&1; then
      docker compose up -d
    else
      ./docker/tailscale/login.sh
    fi
    sh "$here/health.sh" kma_tailscale
    ts() { docker exec kma_tailscale tailscale --socket=/tmp/tailscaled.sock "$@"; }
    dns_name() { ts status --json 2>/dev/null | sed -n 's/.*"DNSName": *"\([^"]*\)\.".*/\1/p' | head -n 1 || true; }
    joined=$(dns_name)
    if [ "${KMA_RUN:-}" = practice ] && [ -n "$joined" ] && [ "$joined" != "$host" ]; then
      ok "on the tailnet as $joined for now: the Mac still has ${host%%.*}, and moving day hands it over"
      joined=''
    elif [ -n "$joined" ] && [ "$joined" != "$host" ]; then
      # Ask for the name again: it's free once the device that had it (the
      # Mac) was renamed. While it's still taken, Tailscale keeps the -1.
      # Asking for the same name it already asked for changes nothing, so
      # step through a passing name first.
      ts set --hostname="${host%%.*}-moving" >/dev/null 2>&1 || true
      sleep 3
      ts set --hostname="${host%%.*}" >/dev/null 2>&1 || true
      for _ in 1 2 3 4 5 6; do
        sleep 5
        joined=$(dns_name)
        [ "$joined" != "$host" ] || break
      done
    fi
    if [ -n "$joined" ] && [ "$joined" != "$host" ]; then
      say "!  The container joined the tailnet as $joined, but KMA is set up for $host."
      echo "   Sign-in only works at $host. In the Tailscale admin console, rename or remove the"
      echo "   device that has that name now (the Mac, if it was KMA's), then:"
      echo "     docker exec kma_tailscale tailscale --socket=/tmp/tailscaled.sock set --hostname=${host%%.*}"
    elif [ -n "$joined" ]; then
      ok "on the tailnet as $joined. In the admin console: Machines, this device, Disable key expiry."
    fi
    cd "$root"
    ;;
  *) say "5/6  Tailscale: not used (staff open $url)" ;;
esac

# ── 6. Watchdog ─────────────────────────────────────────────────────────
bind=$(env_get "$web_env" KMA_WEB_BIND)
case $bind in "" | 0.0.0.0) bind=127.0.0.1 ;; esac
local_url=http://$bind:$(env_get "$web_env" KMA_WEB_PORT)
local_url=${local_url%:}
if [ "${KMA_NO_WATCHDOG:-}" = 1 ]; then
  say "6/6  Watchdog: skipped (KMA_NO_WATCHDOG=1)"
elif [ -d /run/systemd/system ]; then
  say "6/6  Watchdog"
  sed -e "s#@KMA_HOME@#$root#g" -e "s#@KMA_LOCAL_URL@#$local_url#g" "$here/kma-watchdog.service" |
    as_root tee /etc/systemd/system/kma-watchdog.service >/dev/null
  as_root cp "$here/kma-watchdog.timer" /etc/systemd/system/kma-watchdog.timer
  as_root systemctl daemon-reload
  as_root systemctl enable --now kma-watchdog.timer >/dev/null 2>&1
  ok "checks $local_url every 5 minutes (journalctl -u kma-watchdog shows what it did)"
else
  say "6/6  Watchdog: no systemd here"
  note "Run it from cron every 5 minutes instead:"
  note "*/5 * * * * KMA_LOCAL_URL=$local_url sh $here/kma-watchdog.sh"
fi

# ── Done ────────────────────────────────────────────────────────────────
say "Done"
for path in / /api/v1/healthz /auth/healthz; do
  if curl -fs --max-time 10 -o /dev/null "$local_url$path"; then ok "$local_url$path answers"; else note "$local_url$path doesn't answer yet"; fi
done
echo
echo "  Staff open: $url"
if [ -n "$made_password" ]; then
  echo "  First sign-in: $KMA_ADMIN_EMAIL with the password $KMA_ADMIN_PASSWORD"
  echo "  (made up just now and kept in KMA-Auth/.env; change it in KMA after signing in)."
fi
# KMA_RUN: set by the Desktop kit, which does the Mac's part itself.
if [ "${KMA_RUN:-}" = practice ]; then
  echo
  echo "  This is a practice copy: KMA keeps running on the Mac, and nothing changes for staff."
elif [ "${KMA_RUN:-}" = move ]; then
  echo
  echo "  Back to the Mac's window: it checks the address and finishes the move."
elif [ -n "$pack" ]; then
  echo
  echo "  Last steps of the move, on the Mac (KMA/README.md, Running on a server of its own):"
  echo "    cd ~/Documents/vscode/KMA-Frontend && docker compose down"
  echo "    cd ../KMA-Auth && docker compose down && cd ../KMA && docker compose down"
  echo "  and delete $(basename "$bundle") from both computers: it holds the secrets and the accounts."
fi
echo "  Later updates: server/deploy.sh from the Mac, or KMA/server/update-all.sh here."
