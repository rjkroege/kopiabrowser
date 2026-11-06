#!/bin/sh
# Quit the running KopiaBrowser before a build replaces its binaries, and
# refuse to proceed if a Provider.appex is still alive. Called by the Makefile
# as a prerequisite of every target that writes app/build (see
# .claude/skills/kopiabrowser-deployment, rules 1 and 4).
#
# Why: replacing the on-disk Provider under a live fileproviderd looks like an
# unannounced crash and triggers a full stream reset. Quitting the UI app does
# NOT stop a Provider that is serving a domain; only unmounting/disconnecting
# does, so a surviving Provider is a hard stop, not something to kill.
#
# FORCE=1 skips the Provider check (never with a real domain mounted).

BUNDLE_ID=org.liqui.kopiabrowser
PAT='KopiaBrowser\.app/Contents/(MacOS/KopiaBrowser|PlugIns/Provider\.appex)'

running() { pgrep -f "$PAT" >/dev/null 2>&1; }

if running; then
	echo "quit-app: asking KopiaBrowser to quit..."
	osascript -e "tell application id \"$BUNDLE_ID\" to quit" >/dev/null 2>&1
	i=0
	while pgrep -f 'KopiaBrowser\.app/Contents/MacOS/KopiaBrowser' >/dev/null 2>&1 && [ $i -lt 20 ]; do
		sleep 0.5; i=$((i+1))
	done
	# Give an idle Provider a moment to exit on its own.
	i=0
	while pgrep -f 'Provider\.appex' >/dev/null 2>&1 && [ $i -lt 6 ]; do
		sleep 0.5; i=$((i+1))
	done
fi

if pgrep -f 'KopiaBrowser\.app/Contents/MacOS/KopiaBrowser' >/dev/null 2>&1; then
	echo "quit-app: KopiaBrowser did not quit (unsaved dialog?). Quit it, then re-run." >&2
	exit 1
fi

if pgrep -f 'KopiaBrowser.*Provider\.appex' >/dev/null 2>&1; then
	echo "quit-app: a Provider.appex is still running:" >&2
	pgrep -fl 'KopiaBrowser.*Provider\.appex' >&2
	if [ "$FORCE" = 1 ]; then
		echo "quit-app: FORCE=1, continuing anyway." >&2
	else
		echo "quit-app: refusing to build under it. Unmount/disconnect every domain first" >&2
		echo "          (never kill it), or re-run with FORCE=1 if nothing is mounted." >&2
		exit 1
	fi
fi

# prompts/124: the KopiaWriter launch agent is a process of the old build too.
# With no Provider left it serves nobody; SIGTERM closes its sessions (which
# flushes pending edits) and launchd starts the new binary on the next
# connection.
if pgrep -x KopiaWriter >/dev/null 2>&1; then
	echo "quit-app: stopping KopiaWriter..."
	pkill -TERM -x KopiaWriter
	i=0
	while pgrep -x KopiaWriter >/dev/null 2>&1 && [ $i -lt 240 ]; do
		sleep 0.5; i=$((i+1))
	done
fi
