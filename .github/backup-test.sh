#!/bin/sh
#
# Runs the backup job's script, as it is in backup.yaml, against local folders:
#
#   docker run --rm -v "$PWD:/w:ro" --entrypoint sh IMAGE /w/.github/backup-test.sh
#
# with the job's own rclone image. The backup is an encrypted remote, as in real
# use, on a folder in the container. Everything is made up.
set -eu

manifest="${1:-/w/deploy/k8s/base/backup.yaml}"
t=$(mktemp -d)
trap 'rm -rf "$t"' EXIT
sed -n '/^  backup.sh: |/,$p' "$manifest" | tail -n +2 | tr -d '\r' | sed 's/^    //' >"$t/backup.sh"
# The settings the job has in the manifest, not a copy of them here.
setting() { tr -d '\r' <"$manifest" | sed -n "/- name: $1\$/{n;s/.*value: \"\\(.*\\)\"/\\1/p;}"; }

export RCLONE_CONFIG_SRC="$t/secret.conf" RCLONE_CONFIG="$t/rclone.conf" SRC="$t/src" DEST="crypt:" ARCHIVE="crypt:_archive"
ARCHIVE_RETENTION_DAYS=$(setting ARCHIVE_RETENTION_DAYS)
MAX_MISSING_RECEIPTS=$(setting MAX_MISSING_RECEIPTS)
ALLOW_MISSING_RECEIPTS=$(setting ALLOW_MISSING_RECEIPTS)
export ARCHIVE_RETENTION_DAYS MAX_MISSING_RECEIPTS ALLOW_MISSING_RECEIPTS
export RCLONE_CONFIG_CRYPT_TYPE=crypt RCLONE_CONFIG_CRYPT_REMOTE="$t/remote"
RCLONE_CONFIG_CRYPT_PASSWORD=$(rclone obscure not-a-real-password)
export RCLONE_CONFIG_CRYPT_PASSWORD
: >"$RCLONE_CONFIG_SRC"

today=$(date +%Y-%m-%d)
ago() { date -d "@$(($(date +%s) - $1 * 86400))" +%Y-%m-%d; }
failed=0
bad() { echo "FAIL  $name: $1"; sed 's/^/      | /' "$t/log"; failed=1; }

# start NAME: ten receipts from months ago and a snapshot, all backed up.
start() {
    name=$1
    rm -rf "$t/src" "$t/remote"
    mkdir -p "$t/src/unused/2026" "$t/src/used/2026" "$t/src/deleted" "$t/src/_db" "$t/remote"
    for i in 0 1 2 3 4 5 6 7 8 9; do
        echo "receipt $i" >"$t/src/unused/2026/r$i.jpg"
        touch -d "$(ago 100) 12:00:00" "$t/src/unused/2026/r$i.jpg"
    done
    echo "snapshot" >"$t/src/_db/hsa-$(ago 1).db"
    run || bad "the first backup failed"
}
run() { sh -e "$t/backup.sh" >"$t/log" 2>&1; }
stored() { rclone lsf -R --files-only "$DEST" | sort; }
has() { stored | grep -qx "$1" || bad "$1 is not in the backup"; }
hasnt() { if stored | grep -qx "$1"; then bad "$1 is still in the backup"; fi; }
says() { grep -q "$1" "$t/log" || bad "it doesn't say '$1'"; }
refuses() {
    stored >"$t/before"
    if run; then bad "it should stop"; fi
    says "ERROR: .*refusing to sync"
    stored >"$t/after"
    cmp -s "$t/before" "$t/after" || bad "it changed the backup"
}

start "a normal day"
echo "receipt 10" >"$t/src/unused/2026/r10.jpg"
echo "snapshot 2" >"$t/src/_db/hsa-$today.db"
mv "$t/src/unused/2026/r0.jpg" "$t/src/used/2026/"  # marked used
mkdir "$t/src/deleted/2026"
mv "$t/src/unused/2026/r1.jpg" "$t/src/deleted/2026/" # deleted in the app
echo "half an upload" >"$t/src/unused/2026/.upload-1"
run || bad "it failed"
has unused/2026/r10.jpg; has "_db/hsa-$today.db"; has used/2026/r0.jpg; has deleted/2026/r1.jpg; has unused/2026/r2.jpg
hasnt unused/2026/r0.jpg
rm "$t/src/unused/2026/.upload-1"
run || bad "it failed the day after"
if grep -q "no longer in the source" "$t/log"; then bad "moved receipts or a finished upload count as missing"; fi

start "using all receipts at once"
mv "$t"/src/unused/2026/* "$t/src/used/2026/"
run || bad "it failed"
has used/2026/r9.jpg

start "a receipt's file is deleted"
rm "$t/src/unused/2026/r3.jpg"
run || bad "it failed"
hasnt unused/2026/r3.jpg
has "_archive/$today/unused/2026/r3.jpg"
[ "$(rclone cat "$ARCHIVE/$today/unused/2026/r3.jpg")" = "receipt 3" ] || bad "the archived receipt can't be read"
# 30 days later it is still there, one day more and it goes.
rclone moveto "$ARCHIVE/$today" "$ARCHIVE/$(ago 30)" || bad "nothing was archived"
run || bad "it failed"
has "_archive/$(ago 30)/unused/2026/r3.jpg"
rclone moveto "$ARCHIVE/$(ago 30)" "$ARCHIVE/$(ago 31)" || bad "it was removed too early"
echo "keep" | rclone -q rcat "$ARCHIVE/by-hand/note.txt"
run || bad "it failed"
hasnt "_archive/$(ago 31)/unused/2026/r3.jpg"
has _archive/by-hand/note.txt
has unused/2026/r4.jpg

start "an empty volume with a database snapshot"
rm -rf "$t"/src/unused/* "$t"/src/used/* "$t"/src/_db/*
echo "a new, empty database" >"$t/src/_db/hsa-$today.db"
refuses
says "contains no receipts"
ALLOW_MISSING_RECEIPTS=true
refuses
ALLOW_MISSING_RECEIPTS=false

start "a volume that isn't there"
rm -rf "$t/src"
refuses

start "a half-finished restore"
rm "$t"/src/unused/2026/r[0-5].jpg
refuses
says "6 of 10 receipt(s)"
if grep -q "r0.jpg" "$t/log"; then bad "it prints file names"; fi
ALLOW_MISSING_RECEIPTS=true
run || bad "it should run when told the receipts are gone on purpose"
has "_archive/$today/unused/2026/r0.jpg"
ALLOW_MISSING_RECEIPTS=false

start "other receipts than before"
for i in 0 1 2 3 4 5 6 7 8 9; do mv "$t/src/unused/2026/r$i.jpg" "$t/src/unused/2026/new$i.jpg"; done
refuses

[ "$failed" -eq 0 ] && echo "backup.sh: all checks passed"
exit "$failed"
