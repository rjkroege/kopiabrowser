#!/bin/bash
# statsview.sh — common queries over a KopiaBrowser extension log (documents/design.md §9.1).
#
# Stats events are pretty-printed JSON blocks written to the standard Go logger
# (the durable app-group log set by kfp_set_log_path), each preceded by a
# "stats <kind>" header line. This extracts those blocks — injecting "kind" and
# the log "logtime" — into a JSON stream and runs the usual queries. (There is
# no longer a separate size-rotated events.ndjson; logging is optional and off
# by default in release builds — see runbook §5.)
#
# Usage: statsview.sh <extension.log> [snapshots|fetches|conflicts|reconciles|polls|prefetch|opcalls|kinds]

set -euo pipefail

if [ $# -lt 1 ] || [ ! -f "$1" ]; then
    echo "usage: $0 <extension.log> [snapshots|fetches|conflicts|reconciles|polls|prefetch|opcalls|kinds]" >&2
    exit 2
fi

FILE=$1
QUERY=${2:-kinds}

# Emit one JSON value per stats event, with "kind" and "logtime" injected. The
# standard logger prefixes only the header line with a timestamp; the indented
# JSON that follows is raw, so continuation lines are passed through verbatim.
extract() {
    awk '
    /(^|[[:space:]])stats [a-z_]+$/ {
        i = index($0, "stats ")
        logtime = (i > 1) ? substr($0, 1, i - 2) : ""
        kind = substr($0, i + 6)
        cap = 1
        next
    }
    cap && $0 == "{" {
        inobj = 1
        printf "{\"kind\":\"%s\",\"logtime\":\"%s\",", kind, logtime
        next
    }
    inobj && $0 == "}" { print "}"; inobj = 0; cap = 0; next }
    inobj { print }
    ' "$FILE"
}

case "$QUERY" in
snapshots)
    # when, why triggered, what was hashed vs reused
    extract | jq -r 'select(.kind=="snapshot")
        | [.logtime, .trigger, "hashed:\(.files_hashed // "-")", "reused:\(.files_reused // "-")",
           "ms:\(.duration_ms // "-")", .manifest // .err // ""] | @tsv'
    ;;
fetches)
    extract | jq -r 'select(.kind=="fetch")
        | [.logtime, (if .ranged then "ranged" else "whole" end), "bytes:\(.bytes // 0)", "ms:\(.ms // "-")"] | @tsv'
    ;;
conflicts)
    extract | jq 'select(.kind=="conflict")'
    ;;
reconciles)
    extract | jq -r 'select(.kind=="reconcile") | [.logtime, .result, .item // .content] | @tsv'
    ;;
polls)
    extract | jq -r 'select(.kind=="poll") | [.logtime, "count:\(.count)", "added:\(.added)", "removed:\(.removed)"] | @tsv'
    ;;
prefetch)
    # content.ensure activity: hit/new/extend/invalidate/evict/reconcile-reset
    # per item (documents/fetchPartialContents.md). A sequential read should show mostly
    # "hit" after the first few requests.
    extract | jq -r 'select(.kind=="prefetch")
        | [.logtime, .op, .item // "", "region:[\(.region_start // 0),\(.region_end // 0))",
           "fetched:\(.fetched_bytes // 0)", "ms:\(.ms // "-")", .err // ""] | @tsv'
    ;;
opcalls)
    # item.get vs dir.enumerate call volume, and (for dir.enumerate)
    # repo-vs-cache split — documents/kopia-repo-backed-index.md Step 0/4. During a
    # reconciliation replay, "repo" hits should be rare and "cache" should
    # dominate; if item.get outnumbers dir.enumerate, that op is driving the
    # storm instead (Step 0's decision gate — the cache here doesn't help it).
    extract | jq -r 'select(.kind=="op") | [.op, .source // "-"] | @tsv' \
        | sort | uniq -c | sort -rn
    ;;
kinds)
    extract | jq -r '.kind' | sort | uniq -c | sort -rn
    ;;
*)
    echo "unknown query: $QUERY" >&2
    exit 2
    ;;
esac
