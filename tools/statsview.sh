#!/bin/bash
# statsview.sh — common queries over a KopiaBrowser stats log (design.md §9.1).
# Usage: statsview.sh <events.ndjson> [snapshots|fetches|conflicts|reconciles|kinds]

set -euo pipefail

if [ $# -lt 1 ] || [ ! -f "$1" ]; then
    echo "usage: $0 <events.ndjson> [snapshots|fetches|conflicts|reconciles|kinds]" >&2
    exit 2
fi

FILE=$1
QUERY=${2:-kinds}

case "$QUERY" in
snapshots)
    # when, why triggered, what was hashed vs reused
    jq -r 'select(.kind=="snapshot")
        | [.time, .trigger, "hashed:\(.files_hashed // "-")", "reused:\(.files_reused // "-")",
           "ms:\(.duration_ms // "-")", .manifest // .err // ""] | @tsv' "$FILE"
    ;;
fetches)
    jq -r 'select(.kind=="fetch")
        | [.time, (if .ranged then "ranged" else "whole" end), "bytes:\(.bytes // 0)", "ms:\(.ms // "-")"] | @tsv' "$FILE"
    ;;
conflicts)
    jq 'select(.kind=="conflict")' "$FILE"
    ;;
reconciles)
    jq -r 'select(.kind=="reconcile") | [.time, .result, .item // .content] | @tsv' "$FILE"
    ;;
kinds)
    jq -r '.kind' "$FILE" | sort | uniq -c | sort -rn
    ;;
*)
    echo "unknown query: $QUERY" >&2
    exit 2
    ;;
esac
