#!/bin/bash
# The live phases of tools/e2e.sh, run on the guest against the deployed
# build and the KopiaTest mount (prompts/141). Replaces testsnap.sh's
# accept and write-accept, which drove the host's own domains.
#
#   accept        another kopia client's snapshot reaches the live mount:
#                 add, edit and delete files in the fixture source on disk,
#                 `kopia snapshot create` it, trigger a poll (--poll-now),
#                 and wait for all three in the mount (rebaseToLatest +
#                 the touched-container signal). Then delete that manifest,
#                 poll again, and check the writer saw the shrunken list and
#                 left the mount alone (rebase never goes backwards,
#                 prompts/034). Before prompts/054 this counted .snapshots
#                 folders; that subtree no longer exists.
#   write-accept  the write path: append to README.txt, create newfile.txt,
#                 delete empty.txt in a fresh mount, wait for the debounced
#                 snapshot (30 s quiet, gokopiafp/session/debounce.go), and
#                 assert its `kopia diff` against the previous one holds
#                 exactly those three changes.
#
#   tools/vm/e2e.sh [accept|write-accept]   default: both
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
PHASES="${1:-accept write-accept}"

fail() { echo "VM-E2E: FAIL: $*" >&2; exit 1; }

restore() {
  local rc=$?
  trap - EXIT
  echo "== restore the fixture (make vm-fixture) =="
  local out="${TMPDIR:-/tmp}/vm-e2e-fixture.$$.log"
  if tools/vm/vm.sh fixture >"$out" 2>&1; then
    rm -f "$out"
  else
    echo "VM-E2E: the fixture restore failed (log: $out); run make vm-fixture" >&2
    rc=1
  fi
  exit $rc
}

# Manifest ids of the fixture source, oldest first.
manifests() {
  tools/vm/vkopia.sh snapshot list "$SRC" --json |
    /usr/bin/python3 -c 'import json,sys; [print(m["id"]) for m in json.load(sys.stdin)]'
}
latest() { manifests | tail -1; }

# poll_now: --poll-now only acts in a fresh app process (runbook §7).
poll_now() {
  guest "$GUEST_QUIT_APP; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now"
}

# wait_for <seconds> <guest condition>: true once the condition holds.
wait_for() {
  local n=$(( $1 / 3 )) i
  for ((i = 0; i < n; i++)); do
    guest "$2" >/dev/null 2>&1 && return 0
    sleep 3
  done
  return 1
}

preflight() {
  guest "[ -f $GUEST_TESTREPO/.complete ]" || fail "no test repo on the guest; run make vm-fixture"
  guest "$T ls $MNT/README.txt >/dev/null" || fail "KopiaTest isn't mounted; run make vm-fixture"
}

accept() {
  echo "== accept: an external snapshot reaches the mount =="
  local tag base before new lines
  tag="accept-$(date +%s)"
  base=$(manifests | wc -l | tr -d ' ')
  before=$(latest)
  # Prime what the checks read, so a stale cached copy can't pass them.
  guest "$T ls $MNT/docs/archive >/dev/null && $T cat $MNT/docs/notes/meeting-01.md >/dev/null" ||
    fail "can't read docs/ in the mount"

  guest "cd $SRC_DIR && echo $tag >$tag.txt && echo $tag >>docs/notes/meeting-01.md && rm docs/archive/old.txt"
  tools/vm/vkopia.sh snapshot create "$SRC_DIR" --no-progress >/dev/null 2>&1 || fail "kopia snapshot create failed"
  new=$(latest)
  [ "$new" != "$before" ] || fail "kopia snapshot create made no new manifest"
  echo "external snapshot $new (was $before); --poll-now"
  poll_now
  wait_for 90 "$T ls $MNT/$tag.txt && $T grep -q $tag $MNT/docs/notes/meeting-01.md &&
      ! $T ls $MNT/docs/archive/old.txt" ||
    fail "the mount didn't show $tag.txt, the meeting-01.md edit and old.txt's removal within 90s of --poll-now"
  echo "mount shows the add, edit and delete"

  echo "== accept: the newest manifest is deleted =="
  lines=$(guest "wc -l <$WLOG" | tr -d ' ')
  tools/vm/vkopia.sh snapshot delete "$new" --delete >/dev/null 2>&1 || fail "kopia snapshot delete $new failed"
  [ "$(manifests | wc -l | tr -d ' ')" = "$base" ] || fail "manifest count isn't back to $base"
  poll_now
  wait_for 60 "tail -n +$((lines + 1)) $WLOG | grep -F 'rebase] skip' | grep -qF '\"$before\"'" ||
    fail "no '[rebase] skip' for $before in the writer log within 60s of --poll-now"
  guest "$T ls $MNT/$tag.txt >/dev/null" || fail "$tag.txt vanished: the rebase went backwards"
  echo "writer saw $before as latest and kept the mount"
  echo "ACCEPT: PASS"
}

write_accept() {
  echo "== write-accept: a fresh mount on the current fixture =="
  tools/vm/attach.sh --reset >/dev/null
  guest "for i in \$(seq 40); do pgrep -x KopiaWriter >/dev/null && exit 0; sleep 1; done; exit 1" ||
    fail "KopiaWriter isn't running: the mount would be read-only"
  local before after i diffout
  before=$(latest)
  guest "$T cat $MNT/README.txt >/dev/null && $T ls $MNT/empty.txt >/dev/null" ||
    fail "README.txt or empty.txt missing from the mount"

  echo "== write-accept: edit, create, delete in the mount =="
  guest "echo 'written by vm-e2e' | $T tee -a $MNT/README.txt >/dev/null &&
    echo 'brand new file' | $T tee $MNT/newfile.txt >/dev/null && $T rm $MNT/empty.txt" ||
    fail "writing into the mount failed"

  after=
  for i in $(seq 36); do
    sleep 5
    after=$(latest)
    [ -n "$after" ] && [ "$after" != "$before" ] && break
    after=
  done
  [ -n "$after" ] || fail "no new snapshot within 180s of the writes (latest: $before)"
  echo "snapshot $after (was $before)"

  diffout=$(tools/vm/vkopia.sh diff "$before" "$after")
  printf '%s\n' "$diffout" | grep -v -e 'modification times differ' -e ' sizes differ: ' -e '^{' || true
  printf '%s\n' "$diffout" | /usr/bin/python3 -c '
import json, re, sys
lines = [l for l in sys.stdin.read().splitlines() if l.strip()]
summary = json.loads(lines[-1]) if lines and lines[-1].startswith("{") else None
rest = [l for l in lines if not l.startswith("{")
        and "modification times differ" not in l and " sizes differ: " not in l]
want = [r"^changed \./README\.txt at ", r"^added file \./newfile\.txt \(15 bytes\)$",
        r"^removed file \./empty\.txt \(0 bytes\)$"]
bad = []
for w in want:
    hits = [l for l in rest if re.search(w, l)]
    if len(hits) != 1:
        bad.append("want exactly one line matching %r, got %d" % (w, len(hits)))
    rest = [l for l in rest if not re.search(w, l)]
bad += ["unexpected: " + l for l in rest]
if summary is None:
    bad.append("no JSON summary line")
else:
    f = summary["fileEntries"]
    # Not "modified": kopia counts more than the changed files there (2 for
    # one changed file, here and in mkrepo.sh snapshot 2 -> 3).
    if (f["added"], f["removed"]) != (1, 1):
        bad.append("fileEntries added/removed = %d/%d, want 1/1" % (f["added"], f["removed"]))
for b in bad:
    print("  " + b, file=sys.stderr)
sys.exit(1 if bad else 0)' || fail "kopia diff $before $after isn't exactly the three changes (above)"
  echo "WRITE-ACCEPT: PASS"
}

preflight
trap restore EXIT
for p in $PHASES; do
  case "$p" in
  accept) accept ;;
  write-accept) write_accept ;;
  *) fail "unknown phase $p (accept, write-accept)" ;;
  esac
done
echo "VM-E2E: PASS ($PHASES)"
