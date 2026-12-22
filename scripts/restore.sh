#!/bin/sh
# Restores a backup made by backup.sh. Run as root on the home server from the
# repository root, with .env in place:
#   scripts/restore.sh KEY_FILE BACKUP.tar.age
# The server comes up cut off, because a backup brings back removed users and
# old MCP tokens: check the users, then let everyone back in on the Admin page.
set -eu
umask 077
[ $# -eq 2 ] || { echo "usage: restore.sh KEY_FILE BACKUP.tar.age" >&2; exit 1; }
[ -f .env ] && [ -f deploy/compose.yml ] || { echo "restore: run this from the repository root, with .env in place" >&2; exit 1; }
compose() { docker compose --env-file .env -f deploy/compose.yml "$@"; }

new=$(mktemp -d)
trap 'rm -rf "$new"' EXIT
trap 'exit 1' HUP INT TERM
age -d -i "$1" -o "$new/data.tar" "$2"
mkdir "$new/data"
tar -xf "$new/data.tar" -C "$new/data"
for f in "$new/data/eve-mcp.db" "$new"/data/users/*.db; do
  [ -f "$f" ] && [ "$(sqlite3 "$f" 'PRAGMA integrity_check')" = ok ] || { echo "restore: ${f##*/} in the backup is not usable; nothing was changed" >&2; exit 1; }
done

compose create app # on a new server this makes the volume
data=$(docker volume inspect -f '{{.Mountpoint}}' eve-mcp_eve-mcp-data)
[ -n "$data" ] && [ "$data" != / ] && [ -d "$data" ] || { echo "restore: the data volume was not found; nothing was changed" >&2; exit 1; }
compose stop app
old=${BACKUP_DIR:-/var/backups/eve-mcp}/before-restore-$(date -u +%Y%m%dT%H%M%SZ)
mkdir -p "$old"
# All of it: a -wal file belongs to its own database.
find "$data" -mindepth 1 -maxdepth 1 -exec mv {} "$old"/ \;
cp -R "$new/data/." "$data/"
chown -R 65532:65532 "$data"
chmod -R u=rwX,go= "$data"
compose run --rm app cut-off
compose up -d
echo "restore: done. The data from before is in $old; delete it once all is well."
