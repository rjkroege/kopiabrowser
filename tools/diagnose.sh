#!/bin/bash
# diagnose.sh — stop the app + File Provider extension, (re)build, relaunch, and
# read our unified-log output so a failed connect/open can be diagnosed without
# hand-assembling `osascript`/`pkill`/`log show` each time. All app and
# extension logging goes to subsystem org.liqui.kopiabrowser (app / extension /
# credentials categories).
#
# Usage:
#   tools/diagnose.sh stop              quit the app and kill the appex
#   tools/diagnose.sh start             launch the built app
#   tools/diagnose.sh restart           stop, then start (no rebuild)
#   tools/diagnose.sh rebuild           stop, `make app`, start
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
PRED='subsystem == "org.liqui.kopiabrowser"'
GROUP="L3UL39T9CD.org.liqui.kopiabrowser"
STDERR_LOG="$HOME/Library/Group Containers/$GROUP/logs/extension-stderr.log"

stop() {
    osascript -e 'quit app "KopiaBrowser"' 2>/dev/null && echo "quit KopiaBrowser" || echo "app not running"
    if pkill -f "Provider.appex" 2>/dev/null; then echo "killed Provider.appex"; else echo "no Provider.appex running"; fi
}

start() {
    [ -d "$APP" ] || { echo "not built: $APP — run 'tools/diagnose.sh rebuild'"; exit 1; }
    open "$APP"
    echo "launched $APP"
}

logs() {
    local window="${1:-5m}"
    echo "=== org.liqui.kopiabrowser, last $window ==="
    log show --last "$window" --info --debug --predicate "$PRED" \
        --style compact 2>/dev/null || true
}

errors() {
    local window="${1:-2m}"
    echo "=== errors/failures, last $window ==="
    log show --last "$window" --info --debug --predicate "$PRED" \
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
    restart) stop; start ;;
    rebuild) stop; ( cd "$ROOT" && make app ); start ;;
    logs)    logs "${2:-}" ;;
    errors)  errors "${2:-}" ;;
    watch)   echo "streaming (Ctrl-C to stop)…"; log stream --level debug --predicate "$PRED" --style compact ;;
    "")      stop; start; echo; echo "reproduce the failure in Finder, then: tools/diagnose.sh errors"; ;;
    *)       echo "unknown: $1"; sed -n '2,20p' "$0"; exit 2 ;;
esac
