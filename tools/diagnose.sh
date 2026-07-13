#!/bin/bash
# diagnose.sh — stop the app + File Provider extension, (re)build, relaunch, and
# read our unified-log output so a failed connect/open can be diagnosed without
# hand-assembling `osascript`/`pkill`/`log show` each time. All app and
# extension logging goes to subsystem org.liqui.kopiabrowser (app / extension /
# credentials categories).
#
# Usage:
#   tools/diagnose.sh stop              quit the app and force-kill the appex
#   tools/diagnose.sh start             launch the built app
#   tools/diagnose.sh restart           force the NEWEST build to run: stop,
#                                       re-register, bounce Finder, start, and
#                                       print a freshness readout (no rebuild)
#   tools/diagnose.sh rebuild           stop, `make app`, then restart-force
#   tools/diagnose.sh logs [window]     print our subsystem logs (default 5m)
#   tools/diagnose.sh errors [window]   only error/fail/"not registered" lines
#   tools/diagnose.sh watch             live stream (Ctrl-C to stop)
#   tools/diagnose.sh crash             newest appex crash + Go stderr log
#   tools/diagnose.sh                    = stop + start + errors 2m
#
# Typical loop: reproduce the failure in Finder, then `tools/diagnose.sh errors`.

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export GOMODCACHE="${GOMODCACHE:-/Users/rjkroege/.go-mod}"
APP="$ROOT/app/build/Debug/KopiaBrowser.app"
APPEX="$APP/Contents/PlugIns/Provider.appex"
FRAMEWORK_BIN="$APP/Contents/Frameworks/KopiaExtension.framework/Versions/A/KopiaExtension"
PRED='subsystem == "org.liqui.kopiabrowser"'
GROUP="L3UL39T9CD.org.liqui.kopiabrowser"
STDERR_LOG="$HOME/Library/Group Containers/$GROUP/logs/extension-stderr.log"
# Use absolute log path: an interactive shell may alias/shadow `log`.
LOG=/usr/bin/log
LSREGISTER=/System/Library/Frameworks/CoreServices.framework/Versions/Current/Frameworks/LaunchServices.framework/Versions/Current/Support/lsregister

# stop quits the app and FORCE-kills our extension, scoped to this build's
# appex path so it never touches another provider. Waits for the process to
# actually exit — a lingering old process is the usual "it still runs old code".
stop() {
    osascript -e 'quit app "KopiaBrowser"' >/dev/null 2>&1 && echo "quit KopiaBrowser" || echo "app not running"

    local pids
    pids="$(pgrep -f "$APPEX" || true)"
    if [ -n "$pids" ]; then
        kill -9 $pids 2>/dev/null || true
        echo "killed Provider.appex ($(echo $pids | tr '\n' ' '))"
        local i
        for i in 1 2 3 4 5 6 7 8; do
            pgrep -f "$APPEX" >/dev/null 2>&1 || break
            sleep 0.25
        done
        pgrep -f "$APPEX" >/dev/null 2>&1 && echo "WARNING: appex still alive after SIGKILL" || true
    else
        echo "no Provider.appex running"
    fi
}

# reload_extension forces macOS to run THIS build's extension: re-register the
# bundle so LaunchServices/fileproviderd resolve it (not a stale copy), then
# bounce Finder so the domain reconnects and fileproviderd re-execs the appex
# from the freshly built binary. Re-kills any appex Finder respawns mid-bounce.
reload_extension() {
    "$LSREGISTER" -f -R -trusted "$APP" >/dev/null 2>&1 \
        && echo "re-registered $APP" || echo "lsregister failed (continuing)"
    killall Finder >/dev/null 2>&1 && echo "restarted Finder" || echo "Finder not running"
    local pids
    pids="$(pgrep -f "$APPEX" || true)"
    [ -n "$pids" ] && { kill -9 $pids 2>/dev/null || true; echo "re-killed respawned appex"; } || true
}

start() {
    [ -d "$APP" ] || { echo "not built: $APP — run 'tools/diagnose.sh rebuild'"; exit 1; }
    open "$APP"
    echo "launched $APP"
}

# verify_fresh prints evidence that the RUNNING extension matches the newest
# build — the recurring "I fixed it but it still runs old code" trap. Compare
# "framework built" against the running appex's START time: start must be later.
verify_fresh() {
    echo "=== freshness ==="
    if [ -f "$FRAMEWORK_BIN" ]; then
        stat -f "framework built: %Sm" -t "%Y-%m-%d %H:%M:%S" "$FRAMEWORK_BIN"
    else
        echo "framework MISSING — run 'tools/diagnose.sh rebuild'"
    fi
    sleep 2   # let fileproviderd re-exec the appex after the Finder bounce
    local pid
    pid="$(pgrep -f "$APPEX" | head -1 || true)"
    if [ -n "$pid" ]; then
        ps -o pid,lstart,comm -p "$pid" | sed -n '2p' | awk '{print "appex running: pid "$1" started "$2" "$3" "$4" "$5" "$6}'
    else
        echo "appex not running yet — it relaunches on the first Finder access of the domain (open the mount)"
    fi
    echo "NOTE: content-policy changes only apply to items re-enumerated AFTER"
    echo "      reload. To test eviction, materialize a FRESH file (one not"
    echo "      downloaded before) — already-downloaded files keep their old policy."
}

logs() {
    local window="${1:-5m}"
    echo "=== org.liqui.kopiabrowser, last $window ==="
    "$LOG" show --last "$window" --info --debug --predicate "$PRED" \
        --style compact 2>/dev/null || true
}

errors() {
    local window="${1:-2m}"
    echo "=== errors/failures, last $window ==="
    "$LOG" show --last "$window" --info --debug --predicate "$PRED" \
        --style compact 2>/dev/null \
        | grep -iE 'error|fail|not registered|unreachable|bad-password|repo-not-found' \
        || echo "(no error lines — reproduce the failure, then rerun)"
}

crash() {
    echo "=== Go stderr log (panics/tracebacks): $STDERR_LOG ==="
    if [ -f "$STDERR_LOG" ]; then tail -n 60 "$STDERR_LOG"; else echo "(no stderr log yet — extension has not launched since the logging build)"; fi
    echo
    echo "=== newest Provider.appex crash report ==="
    local latest
    latest="$(ls -t "$HOME/Library/Logs/DiagnosticReports/"Provider-*.ips 2>/dev/null | head -1)"
    if [ -z "$latest" ]; then echo "(no crash reports)"; return; fi
    echo "$latest"
    /usr/bin/python3 - "$latest" <<'PY'
import json,sys
b=json.loads(open(sys.argv[1]).read().split("\n",1)[1])
print("when:", b.get("captureTime"))
print("exception:", b.get("exception"))
print("termination:", b.get("termination"))
PY
    echo "(crash count: $(ls "$HOME/Library/Logs/DiagnosticReports/"Provider-*.ips 2>/dev/null | wc -l | tr -d ' '))"
}

case "${1:-}" in
    stop)    stop ;;
    crash)   crash ;;
    start)   start ;;
    restart) stop; reload_extension; start; verify_fresh ;;
    rebuild) stop; ( cd "$ROOT" && make app ); reload_extension; start; verify_fresh ;;
    logs)    logs "${2:-}" ;;
    errors)  errors "${2:-}" ;;
    watch)   echo "streaming (Ctrl-C to stop)…"; "$LOG" stream --level debug --predicate "$PRED" --style compact ;;
    "")      stop; reload_extension; start; verify_fresh; echo; echo "reproduce the failure in Finder, then: tools/diagnose.sh errors"; ;;
    *)       echo "unknown: $1"; sed -n '2,20p' "$0"; exit 2 ;;
esac
