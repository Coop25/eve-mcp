#!/bin/sh
# Backs up everybody's data from the running server into one file, encrypted
# with age (SEC-42). Run it nightly as root on the home server. It never sees
# EVE_MCP_SECRET_KEY: keep that separately, since a backup is useless without it
# (which is the point).
#
#   BACKUP_AGE_RECIPIENT  age public key (required); the private key stays offline
#   BACKUP_DIR            where backups go   (default /var/backups/eve-mcp)
#   BACKUP_KEEP_DAYS      how long they stay (default 30)
#   EVE_MCP_CONTAINER     the app's container (default eve-mcp-app)
set -eu
umask 077

: "${BACKUP_AGE_RECIPIENT:?set BACKUP_AGE_RECIPIENT to an age public key}"
container=${EVE_MCP_CONTAINER:-eve-mcp-app}
dir=${BACKUP_DIR:-/var/backups/eve-mcp}
keep=${BACKUP_KEEP_DAYS:-30}

mkdir -p "$dir"
out="$dir/eve-mcp-$(date -u +%Y%m%dT%H%M%SZ).tar.age"
trap 'rm -f "$out.partial"' EXIT
trap 'exit 1' HUP INT TERM

# A pipe only tells how its last command ended, so docker's result takes a way
# of its own, past age. Without it a backup cut short would look complete.
# 3 means that it is good but lacks somebody whose file is damaged.
if ! result=$({ { docker exec "$container" /eve-mcp backup && echo 0 >&3 || echo $? >&3; } |
    age -r "$BACKUP_AGE_RECIPIENT" -o "$out.partial"; } 3>&1) || { [ "$result" != 0 ] && [ "$result" != 3 ]; }; then
  echo "backup: No backup was made; see the message above. Older backups are still there." >&2
  exit 1
fi
mv "$out.partial" "$out"
if [ "$result" = 3 ]; then
  echo "backup: $out lacks somebody; see the message above. No old backup was deleted, since one of them may have their data." >&2
  exit 3
fi
docker exec "$container" /eve-mcp backup-stored ||
  echo "backup: The backup is fine, but the Server page will not show it." >&2
find "$dir" -name 'eve-mcp-*.tar.age' -mtime "+$keep" -exec rm -f {} +
echo "backup: $out"
