#!/bin/sh
# Lock the screen from a script, for tests that need the session locked
# (e.g. prompts/013 A.0: a credential read while locked).
#
# `pmset displaysleepnow` sleeps the display; with "require password
# immediately" (check: `sysadminctl -screenLock status` -> "immediate") that
# also locks the session. No Accessibility permission needed.
#
# Usage:
#   tools/lock-screen.sh            lock now
#   tools/lock-screen.sh 10         lock in 10 seconds
#   . tools/lock-screen.sh; lock_screen    (source it; nothing runs on source)

# lock_screen [delay-seconds]
lock_screen() {
	delay=${1:-0}

	if ! sysadminctl -screenLock status 2>&1 | grep -q 'delay is immediate'; then
		echo "lock-screen: screen lock is not set to 'immediate'; the display will" >&2
		echo "             sleep but the session may not lock." >&2
		echo "             (System Settings > Lock Screen > Require password)" >&2
	fi

	[ "$delay" -gt 0 ] && sleep "$delay"
	echo "lock-screen: locking at $(date '+%H:%M:%S')"
	pmset displaysleepnow
}

# Run only when executed, not when sourced.
case "$0" in
*lock-screen.sh) lock_screen "$@" ;;
esac
