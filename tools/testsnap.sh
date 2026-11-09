#!/bin/bash
# testsnap.sh — drive the P0 test repository (tools/mkrepo.sh) with the
# kopia CLI. Host repo only: nothing here touches a mounted domain.
#
# Usage:
#   testsnap.sh list                 list manifests (manifest-id  time  root)
#   testsnap.sh count                number of snapshot manifests in the repo
#   testsnap.sh add                  take a snapshot; prints new manifest id
#   testsnap.sh delete <manifest-id> delete a manifest (and its content)
#   testsnap.sh delete-newest        delete the most recent manifest
#   testsnap.sh diff <id-a> <id-b>   kopia diff between two manifests
#   testsnap.sh logs [seconds]       stream the extension's os_log (default 15s)
#
# The live acceptances that used to live here (accept, write-accept, and the
# fresh/refresh helpers they used) quit the host app, pkill'd its Provider and
# replaced its domains and repository record. They run on the guest now:
# make vm-e2e (tools/vm/e2e.sh, prompts/141). The .snapshots folder commands
# went with prompts/054, which removed that subtree.

set -euo pipefail

TESTREPO=/tmp/kopiabrowser-testrepo
export KOPIA_PASSWORD=test-password
K="$TESTREPO/bin/kopia"
KC="$TESTREPO/config"
SRC="$TESTREPO/source"
SOURCE="test@kopiabrowser:$SRC"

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
logs)
    /usr/bin/log stream --info --debug \
        --predicate 'subsystem == "org.liqui.kopiabrowser"' &
    LP=$!
    sleep "${2:-15}"
    kill $LP 2>/dev/null || true
    ;;
diff)
    kopia diff "${2:?need id-a}" "${3:?need id-b}"
    ;;
*)
    grep '^#' "$0" | sed 's/^# \{0,1\}//'
    exit 2
    ;;
esac
