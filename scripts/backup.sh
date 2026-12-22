#!/bin/sh
# Backs up the database, encrypted with age (SEC-42). Run nightly as root on
# the home server. It never reads .env: keep EVE_MCP_SECRET_KEY separately,
# or the refresh tokens in a backup cannot be opened (which is the point).
#
#   BACKUP_AGE_RECIPIENT  age public key (required); the private key stays offline
#   BACKUP_DIR            where backups go   (default /var/backups/eve-mcp)
#   BACKUP_KEEP_DAYS      how long they stay (default 30)
#   EVE_MCP_DB            database file      (default: the compose volume)
set -eu
umask 077

: "${BACKUP_AGE_RECIPIENT:?set BACKUP_AGE_RECIPIENT to an age public key}"
db=${EVE_MCP_DB:-/var/lib/docker/volumes/eve-mcp_eve-mcp-data/_data/eve-mcp.db}
dir=${BACKUP_DIR:-/var/backups/eve-mcp}
keep=${BACKUP_KEEP_DAYS:-30}

[ -f "$db" ] || { echo "backup: no database at $db" >&2; exit 1; }
mkdir -p "$dir"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

sqlite3 "$db" ".backup '$tmp/eve-mcp.db'"
out="$dir/eve-mcp-$(date -u +%Y%m%dT%H%M%SZ).db.age"
age -r "$BACKUP_AGE_RECIPIENT" -o "$out.partial" "$tmp/eve-mcp.db"
mv "$out.partial" "$out"
find "$dir" -name 'eve-mcp-*.db.age' -mtime "+$keep" -exec rm -f {} +
echo "backup: $out"
