#!/bin/bash
# prompts/126 live check on the guest: a commit from the KopiaTest mount
# keeps another client's snapshot in the latest tree.
#
#   two-writer   edit README.txt and create ours-126.txt in a fresh mount;
#                before the debounced commit fires, another client (the
#                kopia CLI on the fixture source) adds theirs-126.txt and
#                removes media/photo-01.jpg and commits. The mount's commit
#                must land on top: `kopia diff <theirs> <ours>` is exactly
#                our two changes, so theirs are still in the latest.
#   folder-date  `touch -t` a folder in the mount: no commit follows
#                (decision 4), and the writer logs the date as ignored.
#   readd        delete code/src/file01.go in the mount and let it commit;
#                then the kopia CLI commits the source directory, which still
#                has the file. The file comes back in the mount after a poll:
#                another client added it after our base (stage 3; with 047's
#                lineage tombstones it stayed hidden, as a conflict, because
#                the CLI's manifest has no kb.parent).
#
#   tools/vm/merge126-check.sh [two-writer|folder-date|readd]   default: all
#
# Both change the fixture; make vm-fixture runs on exit, pass or fail.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

SRC_DIR="$GUEST_TESTREPO/source"
SRC="test@kopiabrowser:$SRC_DIR"
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
WLOG='$HOME/Library/Group\ Containers/L3UL39T9CD.org.liqui.kopiabrowser/logs/writer-stderr.log'
# perl alarm: a dead domain makes file access in the mount hang (runbook §0).
T="perl -e 'alarm 60; exec @ARGV'"
PHASES="${1:-two-writer folder-date readd}"

fail() { echo "MERGE126: FAIL: $*" >&2; exit 1; }

restore() {
  local rc=$?
  trap - EXIT
  echo "== restore the fixture (make vm-fixture) =="
  local out="${TMPDIR:-/tmp}/vm-merge126-fixture.$$.log"
  if tools/vm/vm.sh fixture >"$out" 2>&1; then
    rm -f "$out"
  else
    echo "MERGE126: the fixture restore failed (log: $out); run make vm-fixture" >&2
    rc=1
  fi
  exit $rc
}

manifests() {
  tools/vm/vkopia.sh snapshot list "$SRC" --json |
    /usr/bin/python3 -c 'import json,sys; [print(m["id"]) for m in json.load(sys.stdin)]'
}
latest() { manifests | tail -1; }

fresh_mount() {
  tools/vm/attach.sh --reset >/dev/null
  guest "for i in \$(seq 40); do pgrep -x KopiaWriter >/dev/null && exit 0; sleep 1; done; exit 1" ||
    fail "KopiaWriter isn't running: the mount would be read-only"
  guest "$T cat $MNT/README.txt >/dev/null && $T ls $MNT/docs >/dev/null" ||
    fail "README.txt or docs/ missing from the mount"
}

two_writer() {
  echo "== two-writer: a fresh mount =="
  fresh_mount
  guest "$T ls $MNT/media/photo-01.jpg >/dev/null" || fail "media/photo-01.jpg missing from the mount"
  local before theirs ours i diffout lines
  before=$(latest)
  lines=$(guest "wc -l <$WLOG" | tr -d ' ')

  echo "== two-writer: our edits in the mount (debounce: 30 s quiet) =="
  guest "echo 'ours 126' | $T tee -a $MNT/README.txt >/dev/null &&
    echo 'ours 126' | $T tee $MNT/ours-126.txt >/dev/null" || fail "writing into the mount failed"

  echo "== two-writer: their commit from the kopia CLI =="
  guest "cd $SRC_DIR && echo 'theirs 126' >theirs-126.txt && rm media/photo-01.jpg"
  tools/vm/vkopia.sh snapshot create "$SRC_DIR" --no-progress >/dev/null 2>&1 || fail "kopia snapshot create failed"
  theirs=$(latest)
  [ "$theirs" != "$before" ] || fail "kopia snapshot create made no new manifest"
  echo "their snapshot $theirs (was $before)"

  ours=
  for i in $(seq 36); do
    sleep 5
    ours=$(latest)
    [ -n "$ours" ] && [ "$ours" != "$theirs" ] && break
    ours=
  done
  [ -n "$ours" ] || fail "no commit from the mount within 180s (latest: $theirs)"
  echo "our snapshot $ours"

  diffout=$(tools/vm/vkopia.sh diff "$theirs" "$ours")
  printf '%s\n' "$diffout" | grep -v -e 'modification times differ' -e ' sizes differ: ' -e '^{' || true
  printf '%s\n' "$diffout" | /usr/bin/python3 -c '
import re, sys
lines = [l for l in sys.stdin.read().splitlines() if l.strip() and not l.startswith("{")
         and "modification times differ" not in l and " sizes differ: " not in l]
want = [r"^changed \./README\.txt at ", r"^added file \./ours-126\.txt "]
bad = []
for w in want:
    hits = [l for l in lines if re.search(w, l)]
    if len(hits) != 1:
        bad.append("want exactly one line matching %r, got %d" % (w, len(hits)))
    lines = [l for l in lines if not re.search(w, l)]
bad += ["unexpected (their change undone?): " + l for l in lines]
for b in bad:
    print("  " + b, file=sys.stderr)
sys.exit(1 if bad else 0)' || fail "kopia diff $theirs $ours isn't exactly our two changes (above)"

  if guest "tail -n +$((lines + 1)) $WLOG | grep -q 'rebased before commit'"; then
    echo "writer log: the commit rebased onto $theirs itself"
  else
    echo "writer log: no 'rebased before commit' (a poll rebased first); the content check above still holds"
  fi
  audit "$lines"
  echo "TWO-WRITER: PASS"
}

# audit LINES: actionaudit (runbook §9) on the writer log after line LINES,
# against a clone of the domain's store. Needs build/vm/actionaudit
# (cd gokopiafp && go build -o ../build/vm/actionaudit ./cmd/actionaudit).
audit() {
  [ -x build/vm/actionaudit ] || { echo "actionaudit: not built, skipped"; return 0; }
  scp -q build/vm/actionaudit "$SSH_HOST:Deploy/bin/" || fail "copying actionaudit to the guest failed"
  local gc='$HOME/Library/Group\ Containers/L3UL39T9CD.org.liqui.kopiabrowser'
  if guest "set -e; d=\$(mktemp -d); tail -n +$(($1 + 1)) $WLOG >\$d/w.log
    s=\$(ls $gc/domains/*/store/store.bbolt | head -1); cp -c \"\$s\" \$d/store.bbolt
    ~/Deploy/bin/actionaudit -log \$d/w.log -config $GUEST_TESTREPO/config -password test-password \
      -store \$d/store.bbolt -source '$SRC'"; then
    echo "actionaudit: clean"
  else
    fail "actionaudit found problems (above)"
  fi
}

folder_date() {
  echo "== folder-date: touch a folder in a fresh mount =="
  fresh_mount
  local before lines i
  before=$(latest)
  lines=$(guest "wc -l <$WLOG" | tr -d ' ')
  guest "$T touch -t 202001010000 $MNT/docs" || fail "touch -t on docs failed"

  for i in $(seq 12); do
    sleep 5
    [ "$(latest)" = "$before" ] || fail "a commit followed a folder's date change: $(latest)"
  done

  if guest "tail -n +$((lines + 1)) $WLOG | grep -q 'modTime ignored for folder'"; then
    echo "writer log: the folder's date was ignored"
  else
    echo "writer log: no date-only modify reached the writer for the folder"
  fi
  echo "FOLDER-DATE: PASS (no commit within 60 s)"
}

poll_now() {
  guest "$GUEST_QUIT_APP; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now"
}

wait_for() {
  local n=$(($1 / 3)) i
  for ((i = 0; i < n; i++)); do
    guest "$2" >/dev/null 2>&1 && return 0
    sleep 3
  done
  return 1
}

readd() {
  echo "== readd: delete a file in a fresh mount =="
  fresh_mount
  local f=code/src/file01.go before ours theirs lines i
  guest "$T ls $MNT/$f >/dev/null" || fail "$f missing from the mount"
  guest "[ -f $SRC_DIR/$f ]" || fail "$f missing from the source directory"
  before=$(latest)
  lines=$(guest "wc -l <$WLOG" | tr -d ' ')
  guest "$T rm $MNT/$f" || fail "rm $f in the mount failed"

  ours=
  for i in $(seq 36); do
    sleep 5
    ours=$(latest)
    [ "$ours" != "$before" ] && break
    ours=
  done
  [ -n "$ours" ] || fail "no commit of the delete within 180s"
  echo "our delete committed as $ours"

  echo "== readd: the kopia CLI commits the source directory, which still has $f =="
  tools/vm/vkopia.sh snapshot create "$SRC_DIR" --no-progress >/dev/null 2>&1 || fail "kopia snapshot create failed"
  theirs=$(latest)
  [ "$theirs" != "$ours" ] || fail "kopia snapshot create made no new manifest"
  echo "their snapshot $theirs; --poll-now"
  poll_now
  wait_for 90 "$T ls $MNT/$f" || fail "$f didn't come back in the mount within 90s of --poll-now"
  if guest "tail -n +$((lines + 1)) $WLOG | grep -qE 'conflict\.detected|\"conflicts\":[1-9]'"; then
    guest "tail -n +$((lines + 1)) $WLOG | grep -E 'conflict\.detected|\"conflicts\":[1-9]' | head -5" >&2
    fail "the writer logged a conflict for the re-add"
  fi
  audit "$lines"
  echo "READD: PASS"
}

guest "[ -f $GUEST_TESTREPO/.complete ]" || fail "no test repo on the guest; run make vm-fixture"
trap restore EXIT

for p in $PHASES; do
  case "$p" in
  two-writer) two_writer ;;
  folder-date) folder_date ;;
  readd) readd ;;
  *) fail "unknown phase $p (two-writer, folder-date, readd)" ;;
  esac
done

echo "MERGE126: PASS ($PHASES)"
