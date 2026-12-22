#!/bin/sh
# Tests backup.sh and restore.sh with a stand-in for docker. Run it in a
# throwaway container:
#   docker run --rm -v "$PWD/scripts:/s:ro" alpine:3.24 sh /s/restore_test.sh
set -eu
apk add -q age
fail() { echo "FAIL: $1" >&2; [ ! -f "$w/said" ] || cat "$w/said" >&2; exit 1; }
w=$(mktemp -d); mkdir "$w/bin" "$w/tmp"
cat > "$w/bin/docker" <<'STUB'
#!/bin/sh
echo "$*" >> "$LOG"
case "$*" in
  "exec $NAME /eve-mcp backup") [ "$BREAK" = empty ] || cat "$DATA"; [ "$BREAK" != lacks ] || exit 3; [ -z "$BREAK" ] || { echo "it broke" >&2; exit 1; } ;;
  "exec $NAME /eve-mcp backup-stored") ls "$BACKUP_DIR"/*.age > /dev/null || exit 1; [ -z "$BREAK_NOTE" ] || exit 1 ;;
  "exec -i $NAME /eve-mcp restore") cat > "$DATA.restored"; [ -z "$BREAK" ] || exit 1; echo "laid ready" ;;
  "restart -t 45 $NAME") [ -z "$BREAK_RESTART" ] || exit 1 ;;
  *) echo "unexpected: docker $*" >&2; exit 99 ;;
esac
STUB
chmod +x "$w/bin/docker"
export PATH="$w/bin:$PATH" TMPDIR="$w/tmp" LOG="$w/log" DATA="$w/data" NAME=eve-mcp-app BREAK='' BREAK_NOTE='' BREAK_RESTART='' BACKUP_DIR="$w/backups"
head -c 300000 /dev/urandom > "$DATA"
age-keygen -o "$w/key.txt" 2>/dev/null; age-keygen -o "$w/other.txt" 2>/dev/null
BACKUP_AGE_RECIPIENT=$(age-keygen -y "$w/key.txt"); export BACKUP_AGE_RECIPIENT
run() { s=$1; shift; : > "$LOG"; rm -f "$DATA.restored"; sh "/s/$s" "$@" > "$w/said" 2>&1; }
says() { grep -q "$1" "$w/said" || fail "does not say: $1"; }
files() { find "$BACKUP_DIR" -type f | sort; }

# A good backup: private, complete, and the old ones go.
mkdir "$BACKUP_DIR"; chmod 755 "$BACKUP_DIR"
old="$BACKUP_DIR/eve-mcp-20200101T000000Z.tar.age"; recent="$BACKUP_DIR/eve-mcp-20200102T000000Z.tar.age"
touch -d '2020-01-01 00:00' "$old" "$BACKUP_DIR/other.txt"; touch "$recent"
run backup.sh || fail "no backup"
[ ! -e "$old" ] && [ -e "$recent" ] && [ -e "$BACKUP_DIR/other.txt" ] || fail "deleted the wrong ones: $(files)"
rm "$recent" "$BACKUP_DIR/other.txt"
b=$(files); [ -f "$b" ] || fail "not one file: $b"
says "$b"
[ "$(stat -c %a "$b")" = 600 ] || fail "others can read it"
age -d -i "$w/key.txt" "$b" | cmp - "$DATA" || fail "not what the server gave"
stored() { grep -q backup-stored "$LOG"; }
stored || fail "the server was not told"

# A failed one leaves no file and deletes no old one.
touch -d '2020-01-01 00:00' "$old"; before=$(files)
for BREAK in late empty; do run backup.sh && fail "a failed backup counts ($BREAK)"; says "No backup was made"; stored && fail "told the server of a failed one"; [ "$(files)" = "$before" ] || fail "left: $(files)"; done
BREAK=''
(BACKUP_AGE_RECIPIENT=age1wrong; run backup.sh) && fail "went on without a good key"
[ "$(files)" = "$before" ] || fail "left: $(files)"
(unset BACKUP_AGE_RECIPIENT; run backup.sh) && fail "went on without a key"
[ ! -s "$LOG" ] || fail "asked for a backup without a key"

# One that lacks somebody is kept, but so are the old ones, and it is no success.
rm "$b"; BREAK=lacks; run backup.sh && fail "an incomplete backup counts as a complete one"; BREAK=''
says "lacks somebody"; stored && fail "told the server of an incomplete one"
[ -e "$old" ] && [ "$(files | wc -l)" = 2 ] || fail "not kept: $(files)"
rm "$BACKUP_DIR"/*.age

# If only telling the server fails, there is a backup all the same.
BREAK_NOTE=yes; run backup.sh || fail "no backup"; BREAK_NOTE=''
b=$(files); [ -f "$b" ] || fail "not one file: $b"
says "will not show it"

# Restore: what was in the backup goes in, then the restart.
run restore.sh "$w/key.txt" "$b" || fail "no restore"
cmp "$DATA.restored" "$DATA" || fail "not what was backed up"
printf '%s\n' "exec -i $NAME /eve-mcp restore" "restart -t 45 $NAME" | cmp - "$LOG" || fail "order: $(cat "$LOG")"
says "cut off"

# Nothing reaches the server unless the whole file could be decrypted.
head -c 200000 "$b" > "$w/short.age"; echo junk > "$w/junk.age"
for f in "$w/short.age" "$w/junk.age" "$w/missing.age"; do run restore.sh "$w/key.txt" "$f" && fail "accepted $f"; [ ! -s "$LOG" ] || fail "$f reached the server"; says "Nothing was changed"; done
run restore.sh "$w/other.txt" "$b" && fail "accepted the wrong key"
[ ! -s "$LOG" ] || fail "the wrong key reached the server"

# A backup the server refuses is no reason to restart it.
BREAK=yes; run restore.sh "$w/key.txt" "$b" && fail "went on after a refusal"
grep -q restart "$LOG" && fail "restarted after a refusal"
says "Nothing was changed"
BREAK=''; BREAK_RESTART=yes; run restore.sh "$w/key.txt" "$b" && fail "a failed restart counts"
says "lies ready"; BREAK_RESTART=''
run restore.sh "$b" && fail "accepted one argument"

# Another container name, and nothing decrypted stays behind.
NAME=other; export EVE_MCP_CONTAINER=other
run backup.sh || fail "backup under another name"
run restore.sh "$w/key.txt" "$b" || fail "restore under another name"
[ -z "$(ls -A "$TMPDIR")" ] || fail "left in the temporary directory: $(ls -A "$TMPDIR")"
echo PASS
