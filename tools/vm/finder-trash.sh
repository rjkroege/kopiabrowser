#!/bin/bash
# Finder Move to Trash on the guest (prompts/185): make a file and a
# directory in the KopiaTest mount, select each in Finder, press Cmd-Delete
# (Finder's own Move to Trash), and check that each one left the mount and
# landed in ~/.Trash with no "Delete Immediately" dialog. It also prints what
# the extension got (deleteItem, or a modifyItem into the trash).
# FileManager.trashItem skips Finder's capability check (that is how 172 passed
# while Finder still refused), so this drives Finder itself.
# UI automation is allowed on the guest only; never run this on the host.
#
#   tools/vm/finder-trash.sh
#
# Exit status: 0 pass; 1 fail; 2 UI scripting isn't permitted on the guest.
# Same one-time TCC setup as ui-smoke.sh (Accessibility + Automation for
# /usr/libexec/sshd-keygen-wrapper).
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

MOUNT='~/Library/CloudStorage/KopiaBrowser-KopiaTest'
TAG="t185-$(date +%H%M%S)"

icloud_guard >/dev/null || exit 1
if guest "ioreg -n Root -d1 -a | grep -A1 CGSSessionScreenIsLocked | grep -q true"; then
  die "the guest's screen is locked: unlock it in the UTM window, then rerun"
fi
if ! guest "perl -e 'alarm 15; exec @ARGV' osascript -e 'tell application \"System Events\" to count (windows of process \"Finder\")'" >/dev/null 2>&1; then
  echo "UI scripting isn't permitted over ssh on $SSH_HOST (see ui-smoke.sh's one-time setup)." >&2
  exit 2
fi
guest "test -d $MOUNT" || die "no KopiaTest mount on the guest (make vm-attach)"

START=$(guest "date '+%Y-%m-%d %H:%M:%S'")
FAIL=0

# trash_one <name-in-mount>: select it in Finder, Cmd-Delete, report.
trash_one() {
  local name="$1" caps i
  # Wait until fileproviderd has the item with its capabilities (0x10 =
  # allowsTrashing) so Finder sees what the extension reports.
  for ((i = 0; i < 30; i++)); do
    caps=$(guest "fileproviderctl evaluate $MOUNT/$name 2>/dev/null | sed -n 's/.*capabilities = \([0-9]*\);.*/\1/p' | head -1")
    [ -n "$caps" ] && break
    sleep 1
  done
  echo "-- $name: capabilities=${caps:-?} allowsTrashing=$(( ${caps:-0} & 16 ? 1 : 0 ))"

  guest "open -R $MOUNT/$name"
  sleep 2
  local out
  out=$(ssh -o BatchMode=yes "$SSH_HOST" "perl -e 'alarm 40; exec @ARGV' osascript" <<'APPLESCRIPT'
tell application "System Events"
  tell process "Finder"
    set frontmost to true
    delay 0.5
    key code 51 using command down
    delay 3
    -- "Delete Immediately" comes up as a sheet on the Finder window or as
    -- its own dialog window.
    set seen to ""
    repeat with w in windows
      try
        if (count of sheets of w) > 0 then set seen to seen & "sheet;"
      end try
      try
        if subrole of w is "AXDialog" then set seen to seen & "dialog;"
      end try
    end repeat
    if seen is not "" then
      key code 53 -- Escape: cancel, never confirm a delete
      return "DIALOG " & seen
    end if
    return "no-dialog"
  end tell
end tell
APPLESCRIPT
)
  echo "   finder: $out"
  sleep 3
  local inmount intrash
  inmount=$(guest "test -e $MOUNT/$name && echo yes || echo no")
  intrash=$(guest "ls -d ~/.Trash/$name* 2>/dev/null | head -1")
  echo "   still in mount: $inmount; in ~/.Trash: ${intrash:-no}"
  if [ "$out" != no-dialog ] || [ "$inmount" != no ] || [ -z "$intrash" ]; then
    echo "   FAIL: $name"
    FAIL=1
  fi
}

echo "== make $TAG.txt and $TAG.d/ in the KopiaTest mount =="
guest "echo $TAG > $MOUNT/$TAG.txt && mkdir $MOUNT/$TAG.d && echo inner > $MOUNT/$TAG.d/inner.txt"
sleep 5

trash_one "$TAG.txt"
trash_one "$TAG.d"

echo "== what the extension got since $START =="
guest "/usr/bin/log show --start '$START' --info --style compact --predicate 'subsystem == \"org.liqui.kopiabrowser\" AND (eventMessage BEGINSWITH \"deleteItem\" OR eventMessage BEGINSWITH \"modifyItem\" OR eventMessage CONTAINS \"Trash\")' 2>/dev/null | grep -v '^Timestamp'"
echo "== ~/.Trash content check =="
guest "cat ~/.Trash/$TAG.txt* 2>/dev/null; cat ~/.Trash/$TAG.d*/inner.txt 2>/dev/null"

if [ "$FAIL" -eq 0 ]; then
  echo "PASS: Finder moved both to ~/.Trash, no dialog"
  exit 0
fi
echo "FAIL" >&2
exit 1
