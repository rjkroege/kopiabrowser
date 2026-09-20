#!/bin/sh
# prompts/013 A.0 live test: does a *restarted* extension read its repository
# credential while the screen is locked?
#
# Background: CredentialStore.password() is called only from
# DomainSession.open, reached from Extension.session() when there is no cached
# session, i.e. on the first request after the Provider process (re)starts.
# The old .completeFileProtection made that read fail for as long as the
# screen was locked (2026-08-29/09-04 incidents).
#
# Sequence:
#   1. start a log capture
#   2. lock the screen (tools/lock-screen.sh), wait for the lock event in the log
#   3. settle, so Data Protection keys are evicted
#   4. CONTROL: read every credential file directly (old-class vs rewritten)
#   5. copy MATERIALIZED_FILE (already downloaded) out of the domain
#   6. kill -9 the Provider (simulated crash; fileproviderd will reconcile)
#   7. copy DATALESS_FILE (not downloaded) — forces the restarted extension
#      to open a session, i.e. read the credential
#   8. report the log evidence + a verdict
# The screen is left locked. Everything is written to $OUT/report.txt.
#
# Usage:
#   tools/lock-credential-test.sh --yes MATERIALIZED_FILE DATALESS_FILE [SHA256_OF_DATALESS]
#
# Environment: SETTLE (seconds after lock, default 45), COPY_TIMEOUT (default
# 180), OUT (default /tmp/kopia-lock-test.<pid>), CUTOFF (credential files
# older than this are treated as pre-A.0 "old class"; default 2026-09-19 17:17).
#
# Exact paths only: never glob or recurse the mounted domain.

set -u
HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/.." && pwd)
. "$HERE/lock-screen.sh"

SETTLE=${SETTLE:-45}
COPY_TIMEOUT=${COPY_TIMEOUT:-180}
OUT=${OUT:-/tmp/kopia-lock-test.$$}
CUTOFF=${CUTOFF:-202609191717}
GROUP="$HOME/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser"
CREDDIR="$GROUP/credentials"
PROVIDER_PAT="$REPO/app/build/Debug/KopiaBrowser.app/Contents/PlugIns/Provider.appex"

say() { printf '%s  %s\n' "$(date '+%H:%M:%S')" "$*" | tee -a "$OUT/report.txt"; }
die() { say "ABORT: $*"; exit 1; }

run_controls() {
# Returns 0 readable, 1 denied by protection (Operation not permitted /
# Permission denied / Resource deadlock…), 2 any other error such as a missing
# file — which makes the control invalid rather than "unreadable".
read_cred() { # label file
	n=$(basename "$2" | cut -c1-24)
	[ -f "$2" ] || { say "control $1: ERROR      ${n}…  (no such file — control invalid)"; return 2; }
	if out=$(cat "$2" 2>&1 >/dev/null); then say "control $1: READABLE   ${n}…"; return 0; fi
	case $out in
	*"not permitted"*|*"ermission denied"*|*"deadlock"*) say "control $1: DENIED     ${n}…  ($out)"; return 1 ;;
	*) say "control $1: ERROR      ${n}…  ($out)"; return 2 ;;
	esac
}
NEWOK=unknown; OLDOK=unknown; CTRLERR=0
read_cred NEW "$NEWF"; rc=$?
case $rc in 0) NEWOK=yes ;; 1) NEWOK=no ;; *) NEWOK=error; CTRLERR=1 ;; esac
# Paths contain spaces ("Group Containers"): iterate by line, never by word.
# The OLD list is exactly the pre-A.0 files, so at least one must exist.
OLDN=0
while IFS= read -r f; do
	[ -n "$f" ] || continue
	OLDN=$((OLDN+1))
	read_cred OLD "$f"; rc=$?
	case $rc in
	0) OLDOK=yes ;;
	1) [ "$OLDOK" != yes ] && OLDOK=no ;;
	*) CTRLERR=1 ;;
	esac
done <<OLDLIST
$OLDFILES
OLDLIST
[ "$OLDN" -ge 1 ] || CTRLERR=1
}

mkdir -p "$OUT" || exit 1
: > "$OUT/report.txt"
if [ "${1:-}" = "--control-only" ]; then CONTROL_ONLY=1; else CONTROL_ONLY=0; fi
[ "$CONTROL_ONLY" = 1 ] || [ "${1:-}" = "--yes" ] || die "refusing without --yes (locks the screen and kill -9s the Provider; expect a stream reset)"
shift
MAT=""; DL=""; EXPECT=""
if [ "$CONTROL_ONLY" = 0 ]; then
	[ $# -ge 2 ] || die "usage: $0 --yes MATERIALIZED_FILE DATALESS_FILE [SHA256_OF_DATALESS]"
	MAT=$1; DL=$2; EXPECT=${3:-}
fi

say "output dir: $OUT"

if [ "$CONTROL_ONLY" = 0 ]; then
# ---- preconditions (nothing locked or killed yet) --------------------------
	[ -e "$MAT" ] || die "no such file: $MAT"
	[ -e "$DL" ]  || die "no such file: $DL"
	ls -lO "$DL" | grep -q dataless || die "DATALESS_FILE is already materialized (ls -lO shows no 'dataless'): $DL"
	ls -lO "$MAT" | grep -q dataless && die "MATERIALIZED_FILE is dataless; download it first: $MAT"
	
	PID=$(pgrep -f "$PROVIDER_PAT" || true)
	[ -n "$PID" ] || die "no running Provider from app/build/Debug"
	[ "$(echo "$PID" | wc -l | tr -d ' ')" = 1 ] || die "more than one Provider matches: $PID"
	say "Provider pid before test: $PID"
	
fi

# credential files: NEW = the group-container config account, OLD = the rest
# written before the A.0 build.
NEWNAME=$(printf %s "$GROUP/kopia/config" | base64 | tr -d '\n' | tr / _)
NEWF="$CREDDIR/$NEWNAME"
[ -f "$NEWF" ] || say "note: expected rewritten credential missing: $NEWF"
OLDFILES=""
for f in "$CREDDIR"/*; do
	[ "$f" = "$NEWF" ] && continue
	m=$(stat -f %Sm -t %Y%m%d%H%M "$f")
	[ "$m" -lt "$CUTOFF" ] && OLDFILES="$OLDFILES
$f"
done
say "credential control: NEW=$(stat -f '%Sm' "$NEWF" 2>/dev/null)  OLD files: $(echo "$OLDFILES" | grep -c .)"

if [ "$CONTROL_ONLY" = 1 ]; then
	say "control-only: assuming the screen is ALREADY locked (no lock, no kill, no copy)"
	run_controls
	say "---- verdict (control only) ----"
	say "rewritten credential readable under lock: $NEWOK"
	say "pre-A.0 credentials readable under lock:  $OLDOK  (files checked: $OLDN)"
	if [ "$CTRLERR" -ne 0 ]; then say "INVALID CONTROL: see ERROR lines above."
	elif [ "$NEWOK" = yes ] && [ "$OLDOK" = no ]; then say "old class DENIED, new class readable under lock: A.0 matters on this OS."
	elif [ "$OLDOK" = yes ]; then say "old class ALSO readable under lock: this OS does not enforce the protection class."
	else say "unexpected combination (new=$NEWOK old=$OLDOK)."; fi
	exit 0
fi

# ---- 1. log capture ---------------------------------------------------------
/usr/bin/log stream --style compact --info --predicate \
	'(subsystem == "org.liqui.kopiabrowser") OR (process == "loginwindow" AND eventMessage CONTAINS "startScreenLock")' \
	> "$OUT/log.txt" 2>&1 &
LOGPID=$!
trap 'kill $LOGPID 2>/dev/null' EXIT
sleep 3

# ---- 2. lock, wait for the event -------------------------------------------
say "locking (5s delay)"
lock_screen 5 | tee -a "$OUT/report.txt"
i=0
until grep -q 'startScreenLock' "$OUT/log.txt"; do
	i=$((i+1)); [ $i -gt 60 ] && die "no lock event in log after 60s — screen not locked, nothing else done"
	sleep 1
done
say "lock event seen in log"

# ---- 3. settle ---------------------------------------------------------------
say "settling ${SETTLE}s so protection keys are evicted"
sleep "$SETTLE"

# ---- 4. control: direct credential reads ------------------------------------
run_controls

# ---- 5. copy the materialized file -----------------------------------------
copy_with_timeout() { # src dst
	cp "$1" "$2" 2>"$OUT/cp.err" &
	cpid=$!; t=0
	while kill -0 $cpid 2>/dev/null; do
		t=$((t+1)); [ $t -gt "$COPY_TIMEOUT" ] && { kill $cpid 2>/dev/null; return 124; }
		sleep 1
	done
	wait $cpid
}
say "copying materialized file"
copy_with_timeout "$MAT" "$OUT/materialized.copy"; say "  exit=$? sha256=$(shasum -a 256 "$OUT/materialized.copy" 2>/dev/null | cut -d' ' -f1)"

# ---- 6. kill the Provider ---------------------------------------------------
[ "$(pgrep -f "$PROVIDER_PAT")" = "$PID" ] || die "Provider pid changed before kill; aborting the kill"
say "kill -9 $PID (simulated crash)"
KILLTIME=$(date '+%H:%M:%S')
kill -9 "$PID"

# ---- 7. copy the dataless file ---------------------------------------------
say "copying dataless file (needs a new session => credential read)"
copy_with_timeout "$DL" "$OUT/dataless.copy"; RC=$?
SHA=$(shasum -a 256 "$OUT/dataless.copy" 2>/dev/null | cut -d' ' -f1)
say "  copy exit=$RC sha256=$SHA"
[ -s "$OUT/cp.err" ] && say "  cp stderr: $(cat "$OUT/cp.err")"
sleep 3
NEWPID=$(pgrep -f "$PROVIDER_PAT" || echo none)
say "Provider pid after test: $NEWPID (before: $PID)"

# ---- 8. evidence and verdict --------------------------------------------------
say "---- extension log evidence ----"
grep -E 'opening session|session opened|no stored repository password|no stored credential|FP -1000|not authenticated|notAuthenticated' "$OUT/log.txt" \
	| cut -c1-200 | tee -a "$OUT/report.txt"

OPENED=$(grep -c 'session opened' "$OUT/log.txt")
NOCRED=$(grep -c -E 'no stored (repository password|credential)' "$OUT/log.txt")
SHAOK=unchecked; [ -n "$EXPECT" ] && { [ "$SHA" = "$EXPECT" ] && SHAOK=match || SHAOK=MISMATCH; }

say "---- verdict ----"
say "control: rewritten credential readable under lock: $NEWOK"
say "control: pre-A.0 credential readable under lock:  $OLDOK"
say "restarted extension: session opened=$OPENED, 'no stored credential' errors=$NOCRED, dataless copy exit=$RC, checksum=$SHAOK"
if [ "$CTRLERR" -ne 0 ]; then
	say "INVALID CONTROL: a credential control read failed for a reason other than protection (see 'ERROR' above); no verdict on A.0."
elif [ "$NOCRED" -eq 0 ] && [ "$OPENED" -ge 1 ] && [ "$RC" -eq 0 ]; then
	if [ "$OLDOK" = no ]; then
		say "PASS: old file is unreadable under lock, new file works — A.0 demonstrated on this OS."
	elif [ "$OLDOK" = yes ]; then
		say "INCONCLUSIVE: restart works, but the OLD file was also readable under lock — this OS does not enforce the protection class, so A.0 cannot be shown here."
	else
		say "INCONCLUSIVE: restart works, but no pre-A.0 control file was available."
	fi
else
	say "FAIL/INVESTIGATE: restarted extension did not open a session cleanly; read $OUT/log.txt."
fi
say "screen left locked; kill time $KILLTIME; full log: $OUT/log.txt"
