#!/bin/sh
# Tests backup.sh and restore.sh with a stand-in for docker. Run it in a
# throwaway container, because restore.sh moves files around as root:
#   docker run --rm -v "$PWD/scripts:/s:ro" alpine:3.24 sh /s/restore_test.sh
set -eu
apk add -q sqlite age
fail() { echo "FAIL: $1" >&2; exit 1; }
w=$(mktemp -d); mkdir -p "$w/bin" "$w/data/users" "$w/repo/deploy"; cd "$w/repo"
touch .env deploy/compose.yml
cat > "$w/bin/docker" <<'STUB'
#!/bin/sh
echo "$*" >> "$LOG"
case "$*" in "volume inspect"*) [ -n "$VOLUME" ] || exit 1; echo "$VOLUME";; esac
STUB
chmod +x "$w/bin/docker"
export PATH="$w/bin:$PATH" LOG="$w/log" VOLUME="$w/data" BACKUP_DIR="$w/backups" EVE_MCP_DATA="$w/data"
put() { sqlite3 "$w/data/$1" "PRAGMA journal_mode=wal; CREATE TABLE IF NOT EXISTS t(v); DELETE FROM t; INSERT INTO t VALUES('$2')" >/dev/null; }
get() { sqlite3 "$w/data/$1" "SELECT v FROM t"; }
put eve-mcp.db shared; put users/a.db anna; put users/b.db bert
age-keygen -o "$w/key.txt" 2>/dev/null
BACKUP_AGE_RECIPIENT=$(age-keygen -y "$w/key.txt") sh /s/backup.sh
b=$(ls "$w"/backups/*.tar.age)

put eve-mcp.db newer; put users/a.db newer; put users/c.db cleo; rm "$w/data/users/b.db"
echo junk > "$w/junk.age"
sh /s/restore.sh "$w/key.txt" "$w/junk.age" 2>/dev/null && fail "accepted junk"
[ "$(get eve-mcp.db)" = newer ] || fail "junk changed the data"
[ ! -e "$LOG" ] || ! grep -q stop "$LOG" || fail "junk stopped the server"

(VOLUME='' sh /s/restore.sh "$w/key.txt" "$b" 2>/dev/null) && fail "went on without a volume"
[ -d /bin ] && [ -d /etc ] || fail "moved the system away"
[ "$(get eve-mcp.db)" = newer ] || fail "changed the data without a volume"

: > "$LOG"
sh /s/restore.sh "$w/key.txt" "$b"
[ "$(get eve-mcp.db) $(get users/a.db) $(get users/b.db)" = "shared anna bert" ] || fail "not restored"
[ ! -e "$w/data/users/c.db" ] || fail "a newer user's file stayed"
[ "$(stat -c '%u %a' "$w/data/users/a.db")" = "65532 600" ] || fail "owner or mode"
[ "$(sqlite3 "$w"/backups/before-restore-*/eve-mcp.db 'SELECT v FROM t')" = newer ] || fail "the replaced data is gone"
grep -v inspect "$LOG" | sed 's/.*compose.yml //' | tr '\n' ',' | grep -q "create app,stop app,run --rm app cut-off,up -d," || fail "order: $(cat "$LOG")"
echo PASS
