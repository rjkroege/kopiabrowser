#!/bin/bash
# Guest check for prompts/162: the W2 and W3 detectors fire on a forced
# Provider death, and gokopiafp/cmd/feedloss counts them. Run on the deployed
# Debug build (make vm-deploy first); it changes the fixture and runs
# make vm-fixture on exit.
#
#   w2   a write in the KopiaTest mount; the debounce commits it, and the
#        Provider exits (Debug fault exitAfterFeedReply, faults.json) after
#        the clean-transition reply arrives, before finishEnumeratingChanges.
#        Expect "FEED GAP W2" when fileproviderd asks again from the old
#        anchor. The writer session survives: nothing is lost at a crash.
#   w3   the KopiaWriter is turned off, so KopiaTest opens read-only in the
#        Provider (147's W3: the r/o appex). Another client's snapshot adds
#        and deletes files; the feed pages its rebase by 2
#        (feedBatchSize) and the Provider exits after the first page. Expect
#        "FEED LOST AT CRASH W3" (the pages still pending died with the
#        in-process session) and "FEED GAP W2 W3" (the first page).
#   quiet a paged run with no fault (feedBatchSize 2): expect no hit.
#
#   tools/vm/feedloss-check.sh [w2|w3|quiet]...   default: quiet w2 w3
#
# Then feedloss over the whole run, on the guest (copied to ~/Deploy/bin).
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

# Guest only: this kills the Provider and turns the writer off. Refuse unless
# SSH_HOST is a virtual machine (kern.hv_vmm_present=1) that isn't this Mac.
host_uuid=$(ioreg -rd1 -c IOPlatformExpertDevice | awk -F'"' '/IOPlatformUUID/ {print $4}')
read -r vmm guest_uuid < <(ssh -o BatchMode=yes "$SSH_HOST" \
  "echo \$(sysctl -n kern.hv_vmm_present 2>/dev/null || echo 0) \$(ioreg -rd1 -c IOPlatformExpertDevice | awk -F'\"' '/IOPlatformUUID/ {print \$4}')") ||
  die "STOP: can't reach $SSH_HOST"
[ "$vmm" = 1 ] || die "STOP: $SSH_HOST is not a virtual machine (kern.hv_vmm_present=$vmm); this check runs on the guest only"
[ -n "$guest_uuid" ] && [ "$guest_uuid" != "$host_uuid" ] || die "STOP: $SSH_HOST looks like this Mac; refusing"

icloud_guard

SRC_DIR="$GUEST_TESTREPO/source"
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
GC='$HOME/Library/Group\ Containers/L3UL39T9CD.org.liqui.kopiabrowser'
T="perl -e 'alarm 60; exec @ARGV'"
PHASES="${*:-quiet w2 w3}"
PRED='subsystem == "org.liqui.kopiabrowser" AND (eventMessage BEGINSWITH "FEED " OR eventMessage BEGINSWITH "FAULT exitAfterFeedReply" OR eventMessage BEGINSWITH "workingSet.finished" OR eventMessage CONTAINS "via in-process (read-only)")'

fail() { echo "FEEDLOSS-CHECK: FAIL: $*" >&2; exit 1; }

restore() {
  local rc=$?
  trap - EXIT
  echo "== restore: no faults, writer on, fresh fixture =="
  guest "rm -f $GC/faults.json" || true
  guest "$GUEST_QUIT_APP; open -n $DEPLOY_DIR/$APP_NAME --args --writer-register" || true
  sleep 5
  tools/vm/vm.sh fixture >/dev/null 2>&1 || { echo "run make vm-fixture" >&2; rc=1; }
  exit $rc
}

faults() { guest "printf '%s' '$1' >$GC/faults.json"; }
now() { guest "date +%s"; }
phase_start() { guest "date '+%Y-%m-%d %H:%M:%S'"; }
# app_hook <args>: a scripting hook in a fresh app process (runbook §7).
app_hook() { guest "$GUEST_QUIT_APP; open -n $DEPLOY_DIR/$APP_NAME --args $*"; }

# seen <start> <fixed string>: a matching line in the guest's unified log.
seen() {
  guest "/usr/bin/log show --start '$1' --info --predicate '$PRED' | grep -qF -- '$2'"
}

# wait_seen <seconds> <start> <string> [<hook args> to run every 30 s]
wait_seen() {
  local n=$(( $1 / 5 )) i
  for ((i = 1; i <= n; i++)); do
    seen "$2" "$3" && return 0
    if [ -n "${4:-}" ] && (( i % 6 == 0 )); then app_hook "$4"; fi
    sleep 5
  done
  return 1
}

quiet() {
  echo "== quiet: a paged commit, no fault =="
  local ps; ps=$(phase_start)
  faults '{"feedBatchSize": 2}'
  guest "for i in 1 2 3 4 5; do echo q\$i | $T tee $MNT/feedloss-quiet-\$i.txt >/dev/null; done"
  # 30 s debounce, then pages of 2 (5 files + root).
  wait_seen 120 "$ps" "workingSet.finished" || fail "no finished reply within 120s"
  sleep 20
  echo "quiet: done"
}

w2() {
  echo "== w2: the Provider dies after a commit's reply arrives =="
  local t0 tag ps; ps=$(phase_start); t0=$(now); tag="w2-$t0"
  faults "{\"exitAfterFeedReplyUntil\": $((t0 + 300))}"
  guest "echo $tag | $T tee $MNT/feedloss-$tag.txt >/dev/null" || fail "write into the mount failed"
  wait_seen 120 "$ps" "FAULT exitAfterFeedReply" || fail "the fault didn't fire within 120s"
  echo "w2: Provider exited before finish"
  wait_seen 120 "$ps" "FEED GAP W2 " "--poll-now" || fail "no FEED GAP W2 within 120s"
  echo "w2: FEED GAP W2 seen"
}

w3() {
  echo "== w3: a read-only in-Provider session dies after a rebase page =="
  local t0 tag ps; ps=$(phase_start)
  app_hook "--writer-unregister"
  guest "for i in \$(seq 30); do pgrep -x KopiaWriter >/dev/null || exit 0; sleep 1; done; exit 1" ||
    fail "KopiaWriter still running after --writer-unregister"
  guest "$T ls $MNT >/dev/null" || true # wake the Provider
  wait_seen 120 "$ps" "via in-process (read-only)" "--writer-unregister --poll-now" ||
    fail "KopiaTest didn't reopen read-only in the Provider within 120s"
  sleep 30 # the capability re-report (prompts/135)

  t0=$(now); tag="w3-$t0"
  faults "{\"feedBatchSize\": 2, \"exitAfterFeedReplyUntil\": $((t0 + 600)), \"exitAfterRebaseFeedReplyOnly\": true}"
  guest "cd $SRC_DIR && for i in 1 2 3; do echo $tag >$tag-\$i.txt; done && rm docs/archive/old.txt"
  tools/vm/vkopia.sh snapshot create "$SRC_DIR" --no-progress >/dev/null 2>&1 || fail "kopia snapshot create failed"
  app_hook "--writer-unregister --poll-now"
  wait_seen 180 "$ps" "FAULT exitAfterFeedReply" "--writer-unregister --poll-now" ||
    fail "the fault didn't fire within 180s"
  echo "w3: Provider exited after the first rebase page"
  wait_seen 180 "$ps" "FEED LOST AT CRASH W3" "--writer-unregister --poll-now" || fail "no FEED LOST AT CRASH W3 within 180s"
  echo "w3: FEED LOST AT CRASH W3 seen"
  wait_seen 120 "$ps" "FEED GAP W2 W3" "--writer-unregister --poll-now" || fail "no FEED GAP W2 W3 within 120s"
  echo "w3: FEED GAP W2 W3 seen"
  # What fileproviderd shows now, for the record (not a check): the lost
  # pages are external changes it never heard of.
  guest "for i in 1 2 3; do $T ls $MNT/$tag-\$i.txt 2>&1; done; $T ls $MNT/docs/archive/old.txt 2>&1" || true
}

guest "[ -f $GUEST_TESTREPO/.complete ] && $T ls $MNT/README.txt >/dev/null" ||
  fail "KopiaTest isn't mounted on the fixture; run make vm-fixture"

(cd gokopiafp && go build -o ../build/vm/feedloss ./cmd/feedloss)
scp -q build/vm/feedloss "$SSH_HOST:Deploy/bin/feedloss"

START=$(guest "date '+%Y-%m-%d %H:%M:%S'")
trap restore EXIT
echo "start (guest clock): $START"

for p in $PHASES; do
  case "$p" in
    quiet) quiet ;;
    w2) w2 ;;
    w3) w3 ;;
    *) fail "unknown phase $p" ;;
  esac
done

guest "rm -f $GC/faults.json"
echo "== feedloss over the run =="
guest "$DEPLOY_DIR/bin/feedloss -start '$START' -golog $GC/logs/writer-stderr.log -golog $GC/logs/extension-stderr.log" || true
echo "FEEDLOSS-CHECK: done ($PHASES)"
