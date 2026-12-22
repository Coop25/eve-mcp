#!/bin/sh
# Restores a backup made by backup.sh. Run it as root on the home server while
# the app is running, a new and empty one too:
#   scripts/restore.sh KEY_FILE BACKUP.tar.age
# The app checks the backup before anything changes, and keeps the data from
# before. It comes up cut off, because a backup brings back removed users: check
# the users, then let everyone back in on the People page.
#
#   EVE_MCP_CONTAINER  the app's container (default eve-mcp-app)
set -eu
umask 077
[ $# -eq 2 ] || { echo "usage: restore.sh KEY_FILE BACKUP.tar.age" >&2; exit 1; }
container=${EVE_MCP_CONTAINER:-eve-mcp-app}

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
trap 'exit 1' HUP INT TERM
# To a file first: age only knows at the end whether the backup is complete.
age -d -i "$1" -o "$tmp/data.tar" "$2" || {
  echo "restore: The backup could not be decrypted with this key. Nothing was changed." >&2; exit 1; }
docker exec -i "$container" /eve-mcp restore < "$tmp/data.tar" || {
  echo "restore: The app did not take the backup; see the message above. Nothing was changed. The container $container must be running." >&2; exit 1; }
docker restart -t 45 "$container" >/dev/null || {
  echo "restore: The backup lies ready, but $container did not restart. Restart it yourself to start using the backup." >&2; exit 1; }
echo "restore: Done. Everybody is cut off until you let them back in on the People page."
echo "The data from before is in the volume, in before-restore-<time>. Delete it once all is well."
