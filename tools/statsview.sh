#!/bin/bash
# statsview.sh — common queries over a KopiaBrowser extension log (prompts/design.md §9.1).
#
# Stats events are pretty-printed JSON blocks written to the standard Go logger
# (the durable app-group log set by kfp_set_log_path), each preceded by a
# "stats <kind>" header line. This extracts those blocks — injecting "kind" and
# the log "logtime" — into a JSON stream and runs the usual queries. (There is
# no longer a separate size-rotated events.ndjson; logging is optional and off
# by default in release builds — see runbook §5.)
#
# Usage: statsview.sh <extension.log> [snapshots|fetches|conflicts|reconciles|polls|prefetch|opcalls|dispatch|lock|kinds]

set -euo pipefail

if [ $# -lt 1 ] || [ ! -f "$1" ]; then
    echo "usage: $0 <extension.log> [snapshots|fetches|conflicts|reconciles|polls|prefetch|opcalls|dispatch|lock|kinds]" >&2
    exit 2
fi

FILE=$1
QUERY=${2:-kinds}

# Emit one JSON value per stats event, with "kind" and "logtime" injected.
# Two on-disk formats both occur in the wild and are both handled here:
#   - compact, single-line: "TIMESTAMP stats KIND {...}" (what the running
#     extension actually emits in production, confirmed 2026-09-13 against a
#     live log — despite design.md §9.1's pretty-printed example);
#   - pretty-printed, multi-line: a "TIMESTAMP stats KIND" header line, a
#     bare "{" line, indented fields, a bare "}" line. Kept in case a build
#     or logging mode ever produces this form again.
extract() {
    awk '
    # Compact single-line form.
    /(^|[[:space:]])stats [a-z_]+ \{.*\}[[:space:]]*$/ {
        line = $0
        si = index(line, "stats ")
        logtime = (si > 1) ? substr(line, 1, si - 2) : ""
        rest = substr(line, si + 6)
        sp = index(rest, " ")
        kind = substr(rest, 1, sp - 1)
        json = substr(rest, sp + 1)
        inner = substr(json, 2, length(json) - 2)
        if (inner == "") {
            printf "{\"kind\":\"%s\",\"logtime\":\"%s\"}\n", kind, logtime
        } else {
            printf "{\"kind\":\"%s\",\"logtime\":\"%s\",%s}\n", kind, logtime, inner
        }
        next
    }
    # Pretty-printed multi-line form: header line ends right after the kind.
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
    # per item (prompts/018-prefetch-cache.md). A sequential read should show mostly
    # "hit" after the first few requests.
    extract | jq -r 'select(.kind=="prefetch")
        | [.logtime, .op, .item // "", "region:[\(.region_start // 0),\(.region_end // 0))",
           "fetched:\(.fetched_bytes // 0)", "ms:\(.ms // "-")", .err // ""] | @tsv'
    ;;
opcalls)
    # item.get vs dir.enumerate call volume, and (for dir.enumerate)
    # repo-vs-cache split — prompts/005-dir-enumerate-cache.md Step 0/4. During a
    # reconciliation replay, "repo" hits should be rare and "cache" should
    # dominate; if item.get outnumbers dir.enumerate, that op is driving the
    # storm instead (Step 0's decision gate — the cache here doesn't help it).
    extract | jq -r 'select(.kind=="op") | [.op, .source // "-"] | @tsv' \
        | sort | uniq -c | sort -rn
    ;;
dispatch)
    # Request inter-arrival cadence per op kind (prompts/090). A floor that
    # stays flat across storms regardless of how fast the op itself answers
    # is the signature of fileproviderd's own pacing, not our own code.
    extract | jq -r 'select(.kind=="dispatch")
        | [.logtime, .op, "n:\(.count)", "min_ms:\(.min_ms)", "p50_ms:\(.p50_ms)", "p99_ms:\(.p99_ms)", "max_ms:\(.max_ms)"] | @tsv'
    ;;
lock)
    # store.Store.mu wait times on the Get/ChildrenOf hot paths (prompts/090,
    # closing prompts/006's "profile store.Store.mu contention" task).
    # Sub-millisecond p99/max even under load rules out our own locking as a
    # storm bottleneck.
    extract | jq -r 'select(.kind=="lock")
        | [.logtime, "n:\(.count)", "min_us:\(.min_us)", "p50_us:\(.p50_us)", "p99_us:\(.p99_us)", "max_us:\(.max_us)"] | @tsv'
    ;;
kinds)
    extract | jq -r '.kind' | sort | uniq -c | sort -rn
    ;;
*)
    echo "unknown query: $QUERY" >&2
    exit 2
    ;;
esac
