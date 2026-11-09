#!/bin/bash
# Live package round trip on the guest (prompts/074, 139): a package written
# into the r/w KopiaTest mount is snapshotted correctly, and a fresh mount
# materializes it back intact. Goes through the real KopiaWriter and its
# sandbox, which XCTest can't.
#
#   1. needs the fixture repo and the KopiaTest mount (make vm-fixture)
#   2. builds a package (an .rtfd with nested folders, an executable, a
#      binary file) in a scratch dir on the guest and ditto's it into the mount
#   3. waits for the debounced snapshot to include it
#   4. kopia restore's it from that snapshot and compares it with the source
#   5. unmounts and remounts (attach.sh --reset: a new domain, empty store)
#   6. copies the package out of the new mount, which fetches it whole
#      (fetchContents → package.materialize)
#   7. compares that copy with the source, and checks the log for
#      fetchContents failures and KopiaWriter sandbox denials
#
#   tools/vm/package-roundtrip.sh
#
# Adds a snapshot to the fixture source, like testsnap.sh write-accept;
# make vm-fixture restores it.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

SRC="test@kopiabrowser:$GUEST_TESTREPO/source"
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
NAME="Roundtrip-$(date +%s).rtfd"
WORK="$GUEST_TESTREPO/roundtrip"
# perl alarm: a dead domain makes file access in the mount hang (runbook §0).
T="perl -e 'alarm 120; exec @ARGV'"

fail() { echo "PACKAGE-ROUNDTRIP: FAIL: $*" >&2; exit 1; }

# The newest snapshot of the fixture source, or empty.
latest() {
  tools/vm/vkopia.sh snapshot list "$SRC" --json |
    /usr/bin/python3 -c 'import json,sys; m=json.load(sys.stdin); print(m[-1]["id"] if m else "")'
}

# A listing of tree $1 on the guest that covers what must survive: the
# relative paths, types, permission bits, file sizes and mtimes, and a hash
# of every file's contents. Directory sizes and mtimes are left out.
TREE='tree() { (cd "$1" && find . -mindepth 1 | LC_ALL=C sort | while read -r p; do
    if [ -d "$p" ]; then stat -f "%Sp - - $p" "$p"
    else stat -f "%Sp %z %m $p $(shasum -a 256 <"$p" | cut -c1-16)" "$p"; fi; done); }'

guest "[ -f $GUEST_TESTREPO/.complete ]" || fail "no test repo on the guest; run make vm-fixture"
guest "$T ls $MNT/README.txt >/dev/null" || fail "KopiaTest isn't mounted; run make vm-fixture"
# A Provider connects to the writer within 30 s of starting (prompts/124);
# without it the mount is read-only.
guest "for i in \$(seq 40); do pgrep -x KopiaWriter >/dev/null && exit 0; sleep 1; done; exit 1" ||
  fail "KopiaWriter isn't running: the mount would be read-only"

SINCE=$(guest "date '+%Y-%m-%d %H:%M:%S'")

echo "== 2. build $NAME and copy it into the mount =="
guest "rm -rf $WORK && mkdir -p $WORK/src/$NAME/Pictures/deeper && cd $WORK/src/$NAME &&
  printf '{\\\\rtf1 round trip}\\n' >TXT.rtf &&
  head -c 300000 /dev/urandom >Pictures/one.png &&
  echo two >Pictures/deeper/two.txt &&
  printf '#!/bin/sh\\necho hi\\n' >tool.sh && chmod 755 tool.sh &&
  touch -t 202001020304.05 TXT.rtf"
BEFORE=$(latest)
guest "$T ditto $WORK/src/$NAME $MNT/$NAME"
guest "$TREE; tree $WORK/src/$NAME" >"${TMPDIR:-/tmp}/rt-src.$$"
trap 'rm -f "${TMPDIR:-/tmp}"/rt-*.$$' EXIT
cat "${TMPDIR:-/tmp}/rt-src.$$"

echo "== 3. wait for the snapshot that has it =="
ID=
for i in $(seq 36); do
  sleep 5
  cur=$(latest)
  if [ -n "$cur" ] && [ "$cur" != "$BEFORE" ] &&
     tools/vm/vkopia.sh ls "$cur" 2>/dev/null | grep -qx "$NAME"; then
    ID=$cur
    break
  fi
done
[ -n "$ID" ] || fail "no snapshot containing $NAME within 180s (latest: $(latest))"
echo "snapshot $ID"
tools/vm/vkopia.sh ls -l "$ID/$NAME"

echo "== 4. kopia restore it and compare =="
tools/vm/vkopia.sh restore "$ID/$NAME" "$WORK/kopia-restored" >/dev/null
guest "$TREE; tree $WORK/kopia-restored" >"${TMPDIR:-/tmp}/rt-kopia.$$"
diff "${TMPDIR:-/tmp}/rt-src.$$" "${TMPDIR:-/tmp}/rt-kopia.$$" ||
  fail "the snapshot's copy of $NAME differs from the source (< source, > kopia restore)"
echo "snapshot matches the source"

echo "== 5. unmount and remount =="
tools/vm/attach.sh --reset

echo "== 6. copy it out of the new mount (fetchContents) =="
guest "$T ls -ld $MNT/$NAME" || fail "$NAME isn't in the remounted domain"
guest "rm -rf $WORK/mount-copy; $T ditto $MNT/$NAME $WORK/mount-copy" ||
  fail "copying $NAME out of the mount failed (materialize)"
guest "$TREE; tree $WORK/mount-copy" >"${TMPDIR:-/tmp}/rt-mount.$$"

echo "== 7. compare, and check the log =="
LOGS=$(guest "/usr/bin/log show --style compact --start '$SINCE' --predicate \
  'process != \"log\" AND ((eventMessage CONTAINS \"fetchContents failed\") OR (process == \"kernel\" AND eventMessage CONTAINS \"KopiaWriter\" AND eventMessage CONTAINS \"deny\"))' \
  2>/dev/null | grep -v '^Timestamp' || true")
if [ -n "$LOGS" ]; then
  echo "$LOGS"
  fail "fetchContents failures or KopiaWriter sandbox denials since $SINCE (above)"
fi
diff "${TMPDIR:-/tmp}/rt-src.$$" "${TMPDIR:-/tmp}/rt-mount.$$" ||
  fail "the remounted copy of $NAME differs from the source (< source, > mount)"

echo "PACKAGE-ROUNDTRIP: PASS ($NAME, snapshot $ID)"
