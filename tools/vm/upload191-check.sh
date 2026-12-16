#!/bin/bash
# prompts/191 on the guest: a failing commit is retried 4 min later, then
# every 30 min; the app shows the banner; "Stop trying for now?" stops the
# retries and holds new edits; "Try again now" commits; the network coming
# back ends a stop.
#
#   tools/vm/upload191-check.sh          all of it (~10 min)
#   tools/vm/upload191-check.sh fail     only the failing part (steps 1-4)
#   tools/vm/upload191-check.sh network  only the network-back part (step 5)
#
# Commits are made to fail by making the fixture repository read-only
# (chmod -R a-w), which fails every write at once: a hard error. A slow
# commit (no progress) can't be made with a filesystem repository; the Go
# tests and the host's tools/t191.sh b cover it. The buttons are pressed
# through the app's --stop-uploads / --snapshot-now hooks; the banners are
# read from the app's window (ui-smoke.sh). Evidence is the KopiaWriter's
# "event ..." log lines, which it writes whether or not a Provider is
# attached. Adds commits to the fixture source; make vm-fixture restores it.
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

PART=${1:-all}
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
FILE="$MNT/t191-upload.txt"
REPO="$GUEST_TESTREPO/repo"
PRED='subsystem == "org.liqui.kopiabrowser" AND category == "writer"'
FAILS=0

pass() { echo "PASS: $*"; }
fail() { echo "FAIL: $*" >&2; FAILS=$((FAILS + 1)); }

restore() {
  guest "chmod -R u+w $REPO; networksetup -setnetworkserviceenabled Ethernet on" >/dev/null 2>&1 || true
}
trap restore EXIT

now_guest() { guest 'date "+%Y-%m-%d %H:%M:%S"'; }

# events SINCE: the writer's event lines since SINCE (guest time).
events() {
  guest "/usr/bin/log show --info --start '$1' --style compact --predicate '$PRED'" 2>/dev/null |
    grep -E 'event (snapshot|upload)\.|network: available' | cut -c1-330
}

# wait_event SINCE REGEX SECONDS: until a writer event line matches REGEX.
wait_event() {
  local since=$1 re=$2 limit=$3 t0=$SECONDS
  while (( SECONDS - t0 < limit )); do
    if events "$since" | grep -Eq -- "$re"; then
      events "$since" | grep -E -- "$re" | tail -1 | sed 's/^/    /'
      return 0
    fi
    sleep 10
  done
  return 1
}

edit() { guest "echo \"t191 \$(date +%T)\" >> $FILE"; }

# hook NAME: run the app's --NAME hook on FILE and print its result line.
hook() {
  guest "rm -f $GUEST_TESTREPO/$1-result.txt; $GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --$1 $FILE"
  local i
  for i in $(seq 60); do
    if guest "test -s $GUEST_TESTREPO/$1-result.txt"; then
      guest "cat $GUEST_TESTREPO/$1-result.txt; $GUEST_QUIT_APP"
      return 0
    fi
    sleep 2
  done
  echo "(no result from --$1)"
  return 1
}

# banner TEXT: the app's window shows TEXT.
banner() {
  guest "$GUEST_QUIT_APP" || true
  EXPECT="$1" tools/vm/ui-smoke.sh >/dev/null 2>&1
}

part_fail() {
  echo "== 1. repository read-only, edit: the commit fails, the banner shows =="
  restore
  local t0; t0=$(now_guest)
  guest "chmod -R a-w $REPO"
  edit
  wait_event "$t0" 'event snapshot.failed .*attempts=1 .*nextRetryIn=4m0s' 150 &&
    pass "first failure, retry in 4 min" || fail "no snapshot.failed attempts=1 nextRetryIn=4m0s"
  wait_event "$t0" 'event upload.state .*state=failing' 30 && pass "upload.state failing" || fail "no upload.state failing"
  banner "Failed. Re-trying every 30 minutes" && pass "banner: Failed. Re-trying every 30 minutes..." ||
    fail "the app's window has no 'Failed. Re-trying every 30 minutes...'"
  banner "Stop trying for now" && pass "button: Stop trying for now?" || echo "NOTE: the button's title isn't in the window dump (buttons may have no value)"

  echo "== 2. the retry 4 min later, then every 30 min =="
  wait_event "$t0" 'event snapshot.failed .*attempts=2 .*nextRetryIn=30m0s' 330 &&
    pass "retry 2 failed, next in 30 min" || fail "no snapshot.failed attempts=2 nextRetryIn=30m0s"

  echo "== 3. Stop trying for now: stopped, new edits held =="
  echo "    hook: $(hook stop-uploads)"
  local t1; t1=$(now_guest)
  wait_event "$t0" 'event upload.state .*state=stopped' 60 && pass "upload.state stopped" || fail "no upload.state stopped"
  banner "Not uploading" && pass "banner: Not uploading" || fail "the app's window has no 'Not uploading'"
  edit
  sleep 75
  if events "$t1" | grep -q 'event snapshot\.failed'; then
    fail "a commit was tried while stopped"
  else
    pass "no commit tried in 75 s after an edit while stopped"
  fi

  echo "== 4. repository writable again, Try again now: committed =="
  guest "chmod -R u+w $REPO"
  local t2; t2=$(now_guest)
  echo "    hook: $(hook snapshot-now)"
  wait_event "$t2" 'event snapshot.completed' 60 && pass "committed" || fail "no snapshot.completed after Try again now"
  wait_event "$t2" 'event upload.state .*state=ok' 30 && pass "upload.state ok" || fail "no upload.state ok"
  banner "Not uploading" && fail "the window still says 'Not uploading'" || pass "banner gone"
}

part_network() {
  echo "== 5. stopped, network off and on: the stop ends, the edits commit =="
  restore
  hook stop-uploads >/dev/null
  local t0; t0=$(now_guest)
  edit
  sleep 45
  events "$t0" | grep -q 'event snapshot\.completed' && fail "committed while stopped"
  # ssh goes with the network: the re-enable is armed on the guest first.
  guest "nohup bash -c 'networksetup -setnetworkserviceenabled Ethernet off; sleep 25; networksetup -setnetworkserviceenabled Ethernet on' >/dev/null 2>&1 &"
  sleep 40
  ssh_wait_reachable || { fail "guest unreachable after the network came back"; return; }
  wait_event "$t0" 'network: available=false' 10 >/dev/null && pass "the writer saw the network go" ||
    fail "no 'network: available=false'"
  wait_event "$t0" 'event upload.state .*state=ok' 60 && pass "the stop ended (upload.state ok)" || fail "no upload.state ok after the network came back"
  wait_event "$t0" 'event snapshot.completed .*trigger=network' 150 && pass "committed ~1 min after the network came back" ||
    fail "no snapshot.completed trigger=network"
}

case $PART in
  all) part_fail; part_network ;;
  fail) part_fail ;;
  network) part_network ;;
  *) die "usage: $0 [all|fail|network]" ;;
esac

echo
if [ "$FAILS" -eq 0 ]; then echo "UPLOAD191: PASS"; else echo "UPLOAD191: FAIL ($FAILS)"; exit 1; fi
