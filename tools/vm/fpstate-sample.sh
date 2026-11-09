#!/bin/bash
# Fast sampler for prompts/080 E6–E13: every INTERVAL seconds, clone the
# guest domain's fileproviderd database (cp -c, as fpstate-probe.sh) and
# print one line per reconciliation row that isn't at rest, plus the queue
# table counts and FP_snapshot upload flags. Runs on the host; the loop
# runs on the guest. Stops after DURATION seconds.
#
#   tools/vm/fpstate-sample.sh [DURATION=60] [INTERVAL=0.5] [domain=KopiaTest] > out.txt
#   AGG=1 tools/vm/fpstate-sample.sh …   histograms instead of rows (large trees)
#
# "At rest" (macOS 27.2, verified E1–E5): is_pending 0, scheduling 4/4,
# conditions 0/0, deletion 0/0, updated fields 0/0, no fp/fs side missing.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh
icloud_guard >/dev/null
ssh -o BatchMode=yes "$SSH_HOST" bash -s -- "${1:-60}" "${2:-0.5}" "${3:-KopiaTest}" "${AGG:-0}" <<'GUEST'
set -uo pipefail
dur=$1 iv=$2 dom=$3 agg=$4
did=$(xattr -p com.apple.file-provider-domain-id "$HOME/Library/CloudStorage/KopiaBrowser-$dom")
for d in "$HOME/Library/Application Support/FileProvider"/*/; do
  [ "$(xattr -p com.apple.file-provider-domain-id "$d" 2>/dev/null)" = "$did" ] && inst=$d
done
s=/tmp/fpsample.$$; mkdir -p $s; trap 'rm -rf $s' EXIT
end=$(( $(date +%s) + dur )); prev=
while [ "$(date +%s)" -lt "$end" ]; do
  rm -f $s/db $s/db-wal $s/db-shm
  cp -c "$inst/database/db-wal" $s/db-wal 2>/dev/null; cp -c "$inst/database/db" $s/db
  if [ "$agg" = 1 ]; then
  cur=$(sqlite3 -separator ' ' $s/db "
    SELECT 'Q', (SELECT count(*) FROM reconciliation_table), 'jobs', (SELECT count(*) FROM jobs), 'fsij', (SELECT count(*) FROM FS_item_jobs),
      'fpij', (SELECT count(*) FROM FP_item_jobs), 'fsthr', (SELECT count(*) FROM FS_throttle), 'fpthr', (SELECT count(*) FROM FP_throttle),
      'tomb', (SELECT count(*) FROM tombstone_table), 'bgdl', (SELECT count(*) FROM background_downloader),
      'uploading', (SELECT count(*) FROM FP_snapshot WHERE decoration_is_uploading), 'notuploaded', (SELECT count(*) FROM FP_snapshot WHERE NOT decoration_is_uploaded);
    SELECT 'H', 'p'||is_pending, 's'||fs_scheduling_state||'/'||fp_scheduling_state, 'c'||fs_scheduling_state_conditions||'/'||fp_scheduling_state_conditions,
      'd'||fs_deletion_status||'/'||fp_deletion_status, CASE WHEN fs_id IS NULL THEN 'noFS' WHEN fp_id IS NULL THEN 'noFP' ELSE 'both' END, count(*)
      FROM reconciliation_table GROUP BY 2,3,4,5,6 ORDER BY 7 DESC;
    SELECT 'JH', 'type'||type, 'side'||side, 'st'||scheduling_state, count(*) FROM jobs GROUP BY 2,3,4;
    SELECT 'FSJH', 'type'||type, 'st'||scheduling_state, 'c'||scheduling_state_conditions, count(*) FROM FS_item_jobs GROUP BY 2,3,4;
    SELECT 'FPJH', 'type'||type, 'st'||scheduling_state, 'c'||scheduling_state_conditions, count(*) FROM FP_item_jobs GROUP BY 2,3,4;
    SELECT 'THRH', 'fs', job_type, state, retry_count, domain_wide_error, count(*) FROM FS_throttle GROUP BY 3,4,5,6 UNION ALL
    SELECT 'THRH', 'fp', job_type, state, retry_count, domain_wide_error, count(*) FROM FP_throttle GROUP BY 3,4,5,6;" 2>&1)
  else
  cur=$(sqlite3 -separator ' ' $s/db "
    SELECT 'Q', (SELECT count(*) FROM reconciliation_table), 'jobs', (SELECT count(*) FROM jobs), 'fsij', (SELECT count(*) FROM FS_item_jobs),
      'fpij', (SELECT count(*) FROM FP_item_jobs), 'fsthr', (SELECT count(*) FROM FS_throttle), 'fpthr', (SELECT count(*) FROM FP_throttle),
      'tomb', (SELECT count(*) FROM tombstone_table), 'bgdl', (SELECT count(*) FROM background_downloader),
      'uploading', (SELECT count(*) FROM FP_snapshot WHERE decoration_is_uploading), 'notuploaded', (SELECT count(*) FROM FP_snapshot WHERE NOT decoration_is_uploaded);
    SELECT 'R', coalesce(CAST(r.fp_id AS TEXT),'-'), coalesce(r.fs_id,'-'), coalesce(r.fs_structural_filename,'?'), 'k'||r.kind, 'p'||r.is_pending,
      's'||r.fs_scheduling_state||'/'||r.fp_scheduling_state, 'c'||r.fs_scheduling_state_conditions||'/'||r.fp_scheduling_state_conditions,
      'cs'||coalesce(r.fs_content_status,'-')||'/'||coalesce(r.fp_content_status,'-'), 'd'||r.fs_deletion_status||'/'||r.fp_deletion_status,
      'u'||r.fs_updated_fields||'/'||r.fp_updated_fields, 'm'||coalesce(r.fs_materialization_status,'-')||'/'||coalesce(r.fp_materialization_status,'-'),
      'cap'||coalesce(r.fs_captured_content_file_id,'-')||'/'||coalesce(r.fp_captured_content_file_id,'-'),
      'fpv'||coalesce(substr(r.fp_content_version,1,8),'-')
    FROM reconciliation_table r
    WHERE NOT (r.is_pending = 0 AND r.fs_scheduling_state = 4 AND r.fp_scheduling_state = 4
      AND r.fs_scheduling_state_conditions = 0 AND r.fp_scheduling_state_conditions = 0
      AND r.fs_deletion_status = 0 AND r.fp_deletion_status = 0 AND r.fs_updated_fields = 0 AND r.fp_updated_fields = 0
      AND r.fs_id IS NOT NULL AND r.fp_id IS NOT NULL)
    ORDER BY 4;
    SELECT 'J', id, type, side, scheduling_state, scheduling_state_conditions, reason, CAST(source_item_id AS TEXT), CAST(target_item_id AS TEXT) FROM jobs;
    SELECT 'FSJ', item_id, type, scheduling_state, scheduling_state_conditions, reason FROM FS_item_jobs;
    SELECT 'FPJ', CAST(item_id AS TEXT), type, scheduling_state, scheduling_state_conditions, reason FROM FP_item_jobs;
    SELECT 'THR', kind, CAST(item_id AS TEXT), job_type, state, retry_count, domain_wide_error FROM FS_throttle UNION ALL
    SELECT 'THR', kind, CAST(item_id AS TEXT), job_type, state, retry_count, domain_wide_error FROM FP_throttle;
    SELECT 'T', coalesce(fs_id,'-'), coalesce(CAST(fp_id AS TEXT),'-'), coalesce(enumeration_anchor,'-'), coalesce(last_change,'-') FROM tombstone_table;" 2>&1)
  fi
  if [ "$cur" != "$prev" ]; then echo "== $(date +%T.%N | cut -c1-12)"; echo "$cur"; prev=$cur; fi
  sleep "$iv"
done
GUEST
