#!/bin/bash
# One snapshot of the four states of a guest File Provider domain
# (prompts/080 W4): FS (the mounted files), FPD (fileproviderd's database),
# store (our store.bbolt) and kopia (the test repository).
#
#   tools/vm/fpstate-probe.sh snap <label> [domain]   capture into $OUT/<label>
#   tools/vm/fpstate-probe.sh diff <label-a> <label-b>  per-table diff of two captures
#   tools/vm/fpstate-probe.sh sql <label> '<sql>'     query a capture's database copy
#   tools/vm/fpstate-probe.sh rows <label>            one line per item, key columns
#   tools/vm/fpstate-probe.sh install                 build + copy fswalk, kvdump, fpstate, fpaudit (+ fp120-scenario.sh)
#
# domain defaults to KopiaTest. $OUT defaults to build/fpstate on the host.
#
# Read-only against everything live:
#   - FPD: clonefile (cp -c) of db-wal, then db, then queries on the clone
#     only; nothing opens fileproviderd's own files (a WAL reader writes
#     -shm). The clones aren't taken at one instant: if fileproviderd
#     checkpoints between them, the copy can be inconsistent, so the script
#     runs `PRAGMA quick_check` and retries.
#   - FS: fswalk (gokopiafp/cmd/fswalk) with the dataless-materialization
#     I/O policy OFF; never descends into a dataless directory.
#   - store: cp -c of store.bbolt, then kvdump on the clone (prompts/122).
#   - kopia: `snapshot list` against the test repo.
# Guest only (runbook §10). Never point it at the host.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

OUT="${OUT:-build/fpstate}"
GBIN='$HOME/Deploy/bin'
GTMP=/tmp/fpstate

install() {
  local t
  for t in fswalk kvdump fpstate fpaudit; do
    (cd gokopiafp && go build -o "../$VM_BUILD/$t" "./cmd/$t")
  done
  guest "mkdir -p $GBIN"
  scp -q "$VM_BUILD/fswalk" "$VM_BUILD/kvdump" "$VM_BUILD/fpstate" "$VM_BUILD/fpaudit" "$SSH_HOST:Deploy/bin/"
  # prompts/151: the scenario and its table, run on the guest.
  scp -q tools/fp120-scenario.sh tools/fp120-expected.tsv "$SSH_HOST:Deploy/"
  echo "installed fswalk, kvdump, fpstate, fpaudit in ~/Deploy/bin and fp120-scenario.sh in ~/Deploy on the guest"
}

snap() {
  local label=$1 dom=${2:-KopiaTest}
  icloud_guard >/dev/null
  # shellcheck disable=SC2087
  ssh -o BatchMode=yes "$SSH_HOST" bash -s -- "$label" "$dom" <<'GUEST'
set -euo pipefail
label=$1 dom=$2
tables="engine_state history FS_snapshot FP_snapshot reconciliation_table tombstone_table jobs FS_item_jobs FP_item_jobs FS_throttle FP_throttle background_downloader"
out=/tmp/fpstate/$label; rm -rf "$out"; mkdir -p "$out/fpd"
mnt="$HOME/Library/CloudStorage/KopiaBrowser-$dom"
did=$(xattr -p com.apple.file-provider-domain-id "$mnt")
inst=
for d in "$HOME/Library/Application Support/FileProvider"/*/; do
  [ "$(xattr -p com.apple.file-provider-domain-id "$d" 2>/dev/null)" = "$did" ] && inst=$d
done
[ -n "$inst" ] || { echo "no instance directory for $did" >&2; exit 1; }
{ echo "label=$label"; echo "time=$(date -u +%FT%T.%NZ 2>/dev/null || date -u +%FT%TZ)"; echo "domain=$did"; echo "instance=$inst"; sw_vers -buildVersion; } > "$out/meta.txt"

# FPD: clone wal then db; check; retry.
for try in 1 2 3 4 5; do
  rm -f "$out/fpd/db" "$out/fpd/db-wal" "$out/fpd/db-shm"
  [ -f "$inst/database/db-wal" ] && cp -c "$inst/database/db-wal" "$out/fpd/db-wal"
  cp -c "$inst/database/db" "$out/fpd/db"
  [ "$(sqlite3 "$out/fpd/db" 'PRAGMA quick_check' 2>&1)" = ok ] && break
  echo "fpd copy inconsistent (try $try), retrying" >&2; sleep 0.2
done
for t in $tables; do
  pk=$(sqlite3 "$out/fpd/db" "SELECT group_concat(name, ',') FROM pragma_table_info('$t') WHERE pk > 0")
  [ -n "$pk" ] || pk=rowid
  # bplist blobs as "bplist:<hex>" (decoded on the host); other blobs are
  # our identifiers or similar text.
  cols=$(sqlite3 "$out/fpd/db" "SELECT group_concat(replace('CASE WHEN typeof(@)=''blob'' AND substr(@,1,6)=X''62706c697374'' THEN ''bplist:''||hex(@) WHEN typeof(@)=''blob'' THEN CAST(@ AS TEXT) ELSE @ END AS @', '@', name), ',') FROM pragma_table_info('$t')")
  sqlite3 -line "$out/fpd/db" "SELECT $cols FROM $t ORDER BY $pk" > "$out/fpd/$t.txt"
  echo "$t $(sqlite3 "$out/fpd/db" "SELECT count(*) FROM $t")" >> "$out/fpd/counts.txt"
done

# FS
"$HOME/Deploy/bin/fswalk" "$mnt" > "$out/fs.txt" 2> "$out/fs.err" || echo "fswalk failed, see fs.err" >&2

# store
store="$HOME/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/domains/${did#*/}/store/store.bbolt"
cp -c "$store" "$out/store.bbolt"
"$HOME/Deploy/bin/kvdump" -store "$out/store.bbolt" > "$out/store.ndjson"
"$HOME/Deploy/bin/kvdump" -store "$out/store.bbolt" -meta > "$out/store-meta.txt"
rm -f "$out/store.bbolt"

# kopia
KOPIA_PASSWORD=test-password KOPIA_LOG_DIR=/tmp/kopiabrowser-testrepo/logs KOPIA_CHECK_FOR_UPDATES=false \
  "$HOME/Deploy/bin/kopia" --config-file=/tmp/kopiabrowser-testrepo/config snapshot list --all > "$out/kopia.txt" 2>&1 || true

# The extension's log since the last capture.
since=$(cat /tmp/fpstate/.last 2>/dev/null || echo "$(date -v-2M '+%Y-%m-%d %H:%M:%S')")
/usr/bin/log show --start "$since" --predicate 'subsystem == "org.liqui.kopiabrowser"' --info --debug --style compact 2>/dev/null > "$out/extlog.txt" || true
date '+%Y-%m-%d %H:%M:%S' > /tmp/fpstate/.last
cat "$out/fpd/counts.txt" | tr '\n' ' '; echo; tail -1 "$out/fs.txt"
GUEST
  mkdir -p "$OUT"
  rsync -a --delete "$SSH_HOST:$GTMP/$label/" "$OUT/$label/"
  python3 tools/vm/fpstate-bplist.py "$OUT/$label"/fpd/*.txt
  echo "captured $OUT/$label"
}

# One line per reconciliation row: both identities, the name, and the
# columns the backlog question turns on (prompts/080 reference section).
ROWS_SQL="SELECT CAST(r.fp_id AS TEXT) AS fp_id, r.fs_id, coalesce(fs.filename, fp.filename, r.fs_structural_filename) AS name,
  r.kind AS k, r.is_pending AS pend, r.fs_scheduling_state||'/'||r.fp_scheduling_state AS sched,
  r.fs_scheduling_state_conditions||'/'||r.fp_scheduling_state_conditions AS cond,
  r.fs_content_status||'/'||r.fp_content_status AS cs, r.fs_deletion_status||'/'||r.fp_deletion_status AS del,
  r.fs_updated_fields||'/'||r.fp_updated_fields AS upd, r.speculative_fulfilled AS spec, r.donation_status AS don,
  r.enumeration_anchor AS anch, fs.metadata_is_dataless AS dl, fs.recursive_dataless_count AS rdc,
  fs.recursive_evictable_count AS rev, fs.vfs_fileid AS ino, substr(fp.content_version,1,10) AS cver
  FROM reconciliation_table r LEFT JOIN FS_snapshot fs ON fs.id = r.fs_id LEFT JOIN FP_snapshot fp ON fp.id = r.fp_id
  ORDER BY name"

diffcap() {
  local a=$OUT/$1 b=$OUT/$2 f
  for f in fpd/counts.txt fs.txt store.ndjson store-meta.txt kopia.txt $(cd "$a" && ls fpd/*.txt | grep -v counts); do
    diff -u "$a/$f" "$b/$f" --label "$1/$f" --label "$2/$f" || true
  done
}

case "${1:-}" in
  install) install ;;
  snap) shift; snap "$@" ;;
  diff) shift; diffcap "$@" ;;
  sql) sqlite3 -header -column "$OUT/$2/fpd/db" "$3" ;;
  rows) sqlite3 -header -column "$OUT/$2/fpd/db" "$ROWS_SQL" ;;
  *) sed -n '2,12p' "$0"; exit 2 ;;
esac
