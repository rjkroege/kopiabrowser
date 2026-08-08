#!/bin/bash
# testsnap.sh — drive the P0 test repository and the live KopiaBrowser domain
# during development. Wraps the kopia-CLI and FileProvider incantations used to
# exercise the `.snapshots/` history and polling (documents/design.md P6+).
#
# Usage:
#   testsnap.sh list                 list manifests (manifest-id  time  root)
#   testsnap.sh count                number of snapshot manifests in the repo
#   testsnap.sh add [text]           edit README, take a snapshot; prints new manifest id
#   testsnap.sh delete <manifest-id> delete a manifest (and its content)
#   testsnap.sh delete-newest        delete the most recent manifest
#   testsnap.sh folders              list the domain's .snapshots/<ts> folders
#   testsnap.sh nfolders             count them
#   testsnap.sh refresh              drive the app "Refresh" (working-set poll)
#   testsnap.sh diff <id-a> <id-b>   kopia diff between two manifests
#   testsnap.sh fresh                remove & re-add the KopiaTest domain clean
#   testsnap.sh logs [seconds]       stream the extension's os_log (default 15s)
#   testsnap.sh state                repo manifest count vs domain folder count
#   testsnap.sh debug-add            add a snapshot, refresh, show change-feed log
#   testsnap.sh accept               full add+remove propagation acceptance run
#   testsnap.sh write-accept         edit/create/delete in the mount, verify snapshot
#
# Requires the P0 repo (tools/mkrepo.sh) and, for folders/refresh, an enabled
# KopiaTest domain (see runbook §0).

set -euo pipefail

TESTREPO=/tmp/kopiabrowser-testrepo
export KOPIA_PASSWORD=test-password
K="$TESTREPO/bin/kopia"
KC="$TESTREPO/config"
SRC="$TESTREPO/source"
SOURCE="test@kopiabrowser:$SRC"
APP=/Users/rjkroege/tools/kopiabrowser/app/build/Debug/KopiaBrowser.app
MOUNT="$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest"

kopia() { "$K" --config-file="$KC" "$@"; }

# newest→oldest manifest ids, one per line
manifest_ids() {
    kopia snapshot list "$SOURCE" --json 2>/dev/null |
        python3 -c "import sys,json;print('\n'.join(m['id'] for m in sorted(json.load(sys.stdin),key=lambda m:m['startTime'],reverse=True)))"
}

case "${1:-}" in
list)
    kopia snapshot list "$SOURCE" --json 2>/dev/null |
        python3 -c "import sys,json
for m in sorted(json.load(sys.stdin),key=lambda m:m['startTime']):
    print(m['id'], m['startTime'], m['rootEntry']['obj'])"
    ;;
count)
    manifest_ids | grep -c . || true
    ;;
add)
    # Create a new manifest WITHOUT modifying any fixture file — kopia's
    # "ignore identical snapshots" policy is off, so an identical-content
    # snapshot still gets a fresh manifest id and timestamp. This keeps the P0
    # fixture pristine for the Go unit tests. (The optional arg is ignored;
    # kept for call-site compatibility.)
    kopia snapshot create "$SRC" --no-progress 2>&1 | grep -o 'ID [0-9a-f]*' | awk '{print $2}'
    ;;
delete)
    [ -n "${2:-}" ] || { echo "delete needs a manifest id" >&2; exit 2; }
    kopia snapshot delete "$2" --delete
    echo "deleted $2"
    ;;
delete-newest)
    MID=$(manifest_ids | head -1)
    [ -n "$MID" ] || { echo "no manifests" >&2; exit 1; }
    kopia snapshot delete "$MID" --delete
    echo "deleted $MID"
    ;;
folders)
    find "$MOUNT/.snapshots" -maxdepth 1 -mindepth 1 2>/dev/null | sort || true
    ;;
nfolders)
    find "$MOUNT/.snapshots" -maxdepth 1 -mindepth 1 2>/dev/null | grep -c 'Z' || true
    ;;
refresh)
    # --poll-now only re-runs the app's init hook when the app is not already
    # running, so quit first.
    osascript -e 'tell application "KopiaBrowser" to quit' 2>/dev/null || true
    sleep 2
    open "$APP" --args --poll-now
    echo "refresh triggered; the system's working-set sync applies within a few seconds"
    ;;
fresh)
    # remove & re-add the KopiaTest domain from a clean slate, so the system
    # drops its cached materialized tree (a plain state wipe is not enough).
    CONTAINER="$HOME/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser"
    osascript -e 'tell application "KopiaBrowser" to quit' 2>/dev/null || true
    sleep 1
    pkill -f 'Provider.appex/Contents/MacOS/Provider' 2>/dev/null || true
    sleep 1
    open "$APP" --args --reset-domains
    sleep 4
    osascript -e 'tell application "KopiaBrowser" to quit' 2>/dev/null || true
    sleep 2
    rm -rf "$CONTAINER/domains" "$CONTAINER/kopia" "$CONTAINER/credentials"
    open "$APP" --args --add-test-domain
    sleep 8
    echo "fresh KopiaTest domain: repo=$("$0" count) folders=$("$0" nfolders)"
    ;;
logs)
    log stream --info --debug \
        --predicate 'subsystem == "org.liqui.kopiabrowser"' &
    LP=$!
    sleep "${2:-15}"
    kill $LP 2>/dev/null || true
    ;;
state)
    echo "repo manifests: $("$0" count)   domain .snapshots folders: $("$0" nfolders)"
    ;;
debug-add)
    # add a snapshot, refresh, and print the working-set change-feed activity
    before=$("$0" nfolders)
    id=$("$0" add)
    echo "added manifest $id (folders before: $before)"
    "$0" refresh >/dev/null
    "$0" logs 12 2>/dev/null | grep -a -E 'workingSet|opened domain' || true
    echo "folders after: $("$0" nfolders) (want $((before + 1)))"
    ;;
accept)
    # end-to-end propagation check: new snapshot appears, thinned one vanishes.
    # The system's working-set sync applies a few seconds after each refresh.
    "$0" fresh
    base=$("$0" nfolders)
    echo "baseline folders: $base"

    "$0" add "accept-run $(date -u +%FT%TZ)" >/dev/null
    "$0" refresh >/dev/null
    sleep 30
    afteradd=$("$0" nfolders)
    echo "after add + refresh: $afteradd (want $((base + 1)))"

    "$0" delete-newest >/dev/null
    "$0" refresh >/dev/null
    sleep 30
    afterdel=$("$0" nfolders)
    echo "after delete + refresh: $afterdel (want $base)"

    if [ "$afteradd" -eq "$((base + 1))" ] && [ "$afterdel" -eq "$base" ]; then
        echo "ACCEPT: PASS"
    else
        echo "ACCEPT: FAIL"
        exit 1
    fi
    ;;
write-accept)
    # Exercise the write path through Finder: edit an existing file, create a
    # new one, delete one — then wait for the debounced snapshot and verify the
    # repo captured exactly those changes. Uses a throwaway source is not
    # possible here (the domain browses the fixture source), so this ADDS a
    # snapshot to the fixture; rebuild with mkrepo.sh afterwards if needed.
    "$0" fresh
    before=$("$0" count)
    latest_before=$(manifest_ids | head -1)

    echo "editing files in the mount..."
    echo "written by write-accept $(date -u +%FT%TZ)" >>"$MOUNT/README.txt"
    echo "brand new file" >"$MOUNT/newfile.txt"
    rm -f "$MOUNT/empty.txt"

    echo "waiting for the debounced snapshot (quiet 30s)..."
    sleep 45
    after=$("$0" count)
    latest_after=$(manifest_ids | head -1)

    echo "manifests: $before -> $after"
    if [ "$after" -le "$before" ] || [ "$latest_after" = "$latest_before" ]; then
        echo "WRITE-ACCEPT: FAIL (no new snapshot)"
        exit 1
    fi

    echo "--- diff base -> new snapshot ---"
    kopia diff "$latest_before" "$latest_after" 2>/dev/null |
        grep -v -i 'modification times differ' || true
    echo "WRITE-ACCEPT: new snapshot $latest_after captured the edits (verify the diff above)"
    ;;
diff)
    kopia diff "${2:?need id-a}" "${3:?need id-b}"
    ;;
*)
    grep '^#' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
