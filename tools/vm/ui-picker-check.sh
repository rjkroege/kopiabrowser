#!/bin/bash
# prompts/186: the subpath picker must not block the app's main thread while
# the repository is slow or unreachable. On the guest only (UI automation;
# see ui-smoke.sh for the one-time Accessibility/Automation setup).
#
#   tools/vm/ui-picker-check.sh
#
# Steps: launch the deployed app, open "Mount a subpath" for the KopiaTest
# source (the root level lists while the repo is readable), make the test
# repo stall, expand the first directory so source.listDir hangs, then
# require that
#   1. the app answers Accessibility queries within 20 s and the sheet shows
#      "Loading…" (a blocked main thread answers nothing), and
#   2. Cancel closes the sheet.
# The stall: repo/.shards (read on every storage open, never cached)
# becomes a FIFO, so open(2) blocks until a writer appears. chmod 000 (075's
# check G) doesn't do: kopia fails at once with "permission denied". The
# original .shards comes back on every exit path, after the blocked readers
# are released (a non-blocking open for write wakes each one with EOF).
#
# Exit status: 0 pass; 1 fail; 2 setup problem.
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard >/dev/null || exit 2
if guest "ioreg -n Root -d1 -a | grep -A1 CGSSessionScreenIsLocked | grep -q true"; then
  die "the guest's screen is locked: unlock it in the UTM window, then rerun"
fi

osa() { # osa <alarm seconds>: run the AppleScript on stdin on the guest
  ssh -o BatchMode=yes -o ConnectTimeout=10 "$SSH_HOST" "perl -e 'alarm $1; exec @ARGV' osascript"
}

SHARDS=$GUEST_TESTREPO/repo/.shards
guest "test -f $SHARDS" || die "no $SHARDS (make vm-fixture)"
restore() {
  guest "if test -p $SHARDS; then
           perl -MFcntl -e 'for (1..200) { sysopen(my \$f, \$ARGV[0], O_WRONLY|O_NONBLOCK) or last; close \$f; select(undef,undef,undef,0.05) }' $SHARDS
           rm -f $SHARDS && mv $SHARDS.orig $SHARDS
         fi" && echo "== repo/.shards restored =="
}
trap restore EXIT

echo "== launch $APP_NAME and open the subpath picker for KopiaTest =="
guest "open $DEPLOY_DIR/$APP_NAME"
OUT=$(osa 60 <<'APPLESCRIPT'
tell application "System Events"
  repeat 40 times
    if exists process "KopiaBrowser" then
      if (count of windows of process "KopiaBrowser") > 0 then exit repeat
    end if
    delay 0.25
  end repeat
  tell process "KopiaBrowser"
    set frontmost to true
    -- a sheet left open by an earlier failed run: Cancel it
    if (count of sheets of window 1) > 0 then
      click button 1 of group 1 of sheet 1 of window 1
      delay 1
      if (count of sheets of window 1) > 0 then return "leftover-sheet-wont-close"
    end if
    set els to entire contents of window 1
    set clicked to false
    repeat with e in els
      set h to ""
      try
        set h to help of e as text
      end try
      if h starts with "Mount a subpath" then
        click e
        set clicked to true
        exit repeat
      end if
    end repeat
    if not clicked then return "no-subpath-button"
    repeat 80 times
      if (count of sheets of window 1) > 0 then
        if (count of rows of outline 1 of scroll area 1 of group 1 of sheet 1 of window 1) > 0 then return "rows"
      end if
      delay 0.25
    end repeat
    return "no-rows"
  end tell
end tell
APPLESCRIPT
)
[ "$OUT" = rows ] || { echo "FAIL: opening the picker: $OUT" >&2; exit 1; }
echo "root level listed"

echo "== make the repo stall, expand the first directory =="
guest "mv $SHARDS $SHARDS.orig && mkfifo -m 600 $SHARDS"
OUT=$(osa 30 <<'APPLESCRIPT'
tell application "System Events"
  tell process "KopiaBrowser"
    set r to row 1 of outline 1 of scroll area 1 of group 1 of sheet 1 of window 1
    click button 1 of UI element 1 of r
    return "clicked"
  end tell
end tell
APPLESCRIPT
)
[ "$OUT" = clicked ] || { echo "FAIL: expanding a directory: $OUT" >&2; exit 1; }
sleep 3

echo "== is the app still answering? =="
START=$(date +%s)
OUT=$(osa 20 <<'APPLESCRIPT'
tell application "System Events"
  tell process "KopiaBrowser"
    set els to entire contents of sheet 1 of window 1
    set out to ""
    repeat with e in els
      try
        if role of e is "AXStaticText" then set out to out & (value of e as text) & linefeed
      end try
    end repeat
    return out
  end tell
end tell
APPLESCRIPT
)
RC=$?
echo "answered in $(( $(date +%s) - START )) s (rc $RC)"
[ "$RC" -eq 0 ] || { echo "FAIL: the app didn't answer while listDir was pending (main thread blocked)" >&2; exit 1; }
echo "$OUT" | grep -q "Loading…" || { echo "FAIL: no \"Loading…\" in the sheet:" >&2; echo "$OUT" >&2; exit 1; }
echo "sheet shows Loading… while listDir is pending"

echo "== Cancel closes the sheet =="
OUT=$(osa 20 <<'APPLESCRIPT'
tell application "System Events"
  tell process "KopiaBrowser"
    set frontmost to true
    -- SwiftUI exposes no title for it: Cancel is the first button of the group
    -- (the header's; the footer's Mount is the last).
    click button 1 of group 1 of sheet 1 of window 1
    repeat 40 times
      if (count of sheets of window 1) is 0 then return "closed"
      delay 0.25
    end repeat
    return "still-open"
  end tell
end tell
APPLESCRIPT
)
[ "$OUT" = closed ] || { echo "FAIL: Cancel: $OUT" >&2; exit 1; }
echo "PASS: the picker stayed responsive with the repo stalled, and Cancel closed it"
