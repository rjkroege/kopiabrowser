#!/bin/bash
# UI-automation smoke test on the guest (prompts/123 Task 7): launch the
# deployed app and check its window lists the mounted KopiaTest domain.
# UI automation is allowed on the guest only; never run this kind of thing
# on the host.
#
#   tools/vm/ui-smoke.sh          check for "KopiaTest" (or $EXPECT)
#   tools/vm/ui-smoke.sh --dump   print the window's UI elements
#
# Exit status: 0 pass; 1 fail; 2 UI scripting isn't permitted on the guest.
#
# One-time setup at the guest's screen (TCC can't be scripted): System
# Settings -> Privacy & Security -> Accessibility: "+", Cmd-Shift-G,
# /usr/libexec/sshd-keygen-wrapper, on; and allow sshd-keygen-wrapper to
# control System Events when the Automation dialog first appears (or under
# Privacy & Security -> Automation).
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

MODE=check
[ "${1:-}" = --dump ] && MODE=dump
EXPECT="${EXPECT:-KopiaTest}"

icloud_guard >/dev/null || exit 1

# A locked screen hides every window from System Events ("opened no
# window"); the guest locks after a few hours idle.
if guest "ioreg -n Root -d1 -a | grep -A1 CGSSessionScreenIsLocked | grep -q true"; then
  die "the guest's screen is locked: unlock it in the UTM window, then rerun"
fi

echo "== may this ssh session UI-script the guest? =="
# Two grants: Automation (sending System Events anything; without it,
# -1743 or a consent dialog that blocks, which perl's alarm turns into a
# failure) and Accessibility (reading another process's UI elements; without
# it, -25211 "osascript is not allowed assistive access"). Counting Finder's
# windows needs both.
if ! guest "perl -e 'alarm 15; exec @ARGV' osascript -e 'tell application \"System Events\" to count (windows of process \"Finder\")'" >/dev/null 2>&1; then
  sed -n '/^# One-time setup/,/^set -uo/p' "$0" | sed '$d; s/^# \{0,1\}//' >&2
  echo "UI scripting isn't permitted over ssh on $SSH_HOST (or it's waiting on a consent dialog there)." >&2
  exit 2
fi

echo "== launch $APP_NAME on the guest =="
guest "open $DEPLOY_DIR/$APP_NAME"

echo "== read its window =="
# Prints one "role | value" line per element of the app's front window
# (the domain list is AXStaticText rows: name, mode, source), or "no-window".
OUT=$(ssh -o BatchMode=yes "$SSH_HOST" "perl -e 'alarm 60; exec @ARGV' osascript" <<'APPLESCRIPT'
tell application "System Events"
  repeat 40 times
    if exists process "KopiaBrowser" then
      if (count of windows of process "KopiaBrowser") > 0 then exit repeat
    end if
    delay 0.25
  end repeat
  if not (exists process "KopiaBrowser") then return "no-window"
  tell process "KopiaBrowser"
    if (count of windows) is 0 then return "no-window"
    delay 1
    set els to entire contents of window 1
    set out to ""
    repeat with e in els
      try
        set out to out & (role of e) & " | " & (value of e as text) & linefeed
      on error
        try
          set out to out & (role of e) & " | ?" & linefeed
        end try
      end try
    end repeat
    return out
  end tell
end tell
APPLESCRIPT
)
RC=$?
if [ "$MODE" = dump ]; then
  echo "$OUT"
  exit $((RC == 0 ? 0 : 1))
fi
[ "$RC" -eq 0 ] || { echo "FAIL: osascript rc $RC: $OUT" >&2; exit 1; }
[ "$OUT" = no-window ] && { echo "FAIL: KopiaBrowser opened no window" >&2; exit 1; }
if echo "$OUT" | grep -q "$EXPECT"; then
  echo "found: $(echo "$OUT" | grep "$EXPECT" | head -3)"
  echo "PASS: the app's window lists $EXPECT"
  exit 0
fi
echo "FAIL: no \"$EXPECT\" in the app's window ($(echo "$OUT" | grep -c .) elements; --dump shows them)" >&2
exit 1
