#!/bin/sh
# Backs up the shared database and every user's into one archive, encrypted with
# age (SEC-42). Run nightly as root on the home server. It never reads .env: keep
# EVE_MCP_SECRET_KEY separately, or the refresh tokens in a backup cannot be
# opened (which is the point).
#
#   BACKUP_AGE_RECIPIENT  age public key (required); the private key stays offline
#   BACKUP_DIR            where backups go   (default /var/backups/eve-mcp)
#   BACKUP_KEEP_DAYS      how long they stay (default 30)
#   EVE_MCP_DATA          data directory     (default: the compose volume)
set -eu
umask 077

: "${BACKUP_AGE_RECIPIENT:?set BACKUP_AGE_RECIPIENT to an age public key}"
data=${EVE_MCP_DATA:-/var/lib/docker/volumes/eve-mcp_eve-mcp-data/_data}
dir=${BACKUP_DIR:-/var/backups/eve-mcp}
keep=${BACKUP_KEEP_DAYS:-30}

[ -f "$data/eve-mcp.db" ] || { echo "backup: no database at $data/eve-mcp.db" >&2; exit 1; }
mkdir -p "$dir"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
mkdir -p "$tmp/data/users"

# mode=rw: without it sqlite3 would create a file that is gone by now.
copy() { sqlite3 "file:$data/$1?mode=rw" ".backup '$tmp/data/$1'"; }

copy eve-mcp.db
for f in "$data"/users/*.db; do
  [ -f "$f" ] || continue
  name=users/${f##*/}
  copy "$name" || [ ! -e "$f" ] || { echo "backup: $name could not be copied" >&2; exit 1; }
done

out="$dir/eve-mcp-$(date -u +%Y%m%dT%H%M%SZ).tar.age"
tar -cf "$tmp/data.tar" -C "$tmp/data" .
age -r "$BACKUP_AGE_RECIPIENT" -o "$out.partial" "$tmp/data.tar"
mv "$out.partial" "$out"
find "$dir" -name 'eve-mcp-*.tar.age' -mtime "+$keep" -exec rm -f {} +
echo "backup: $out"
