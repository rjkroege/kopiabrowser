#!/bin/bash
# Does a file that was partly fetched, then evicted, stay readable? (prompts/187)
# On 2026-11-25 a 1 GB file sampled with fetchPartialContents and then
# evicted with its folder failed every read with ETIMEDOUT, and
# fileproviderd logged cannotMaterialize on a content:partial item.
#
#   tools/vm/partial-evict-check.sh prep        put t187/big-<stamp>.bin (1 GB random) in the
#                                               fixture source, snapshot it with the kopia
#                                               CLI, wait for it in the KopiaTest mount
#   tools/vm/partial-evict-check.sh run [WHAT]  sample it (64 KB at 32 MB strides), evict
#                                               WHAT, then read it whole and compare
#
# WHAT: folder  evictUbiquitousItem on t187 (the 2026-11-25 case, default)
#       file    evictUbiquitousItem on the file itself
#       race    evict t187 while the sampling is still running
#       none    no evict (control: does the partial file read back?)
# SAMPLE: the partial reads before the evict, 64 KB each.
#   stride (default)  every 32 MB from 0 (the 2026-11-25 pattern). Passes only
#                     when the cache's last reply happens to reach [0, EOF), so
#                     fileproviderd marks the file whole (2026-11-28).
#   head              offset 0 only (passes: no reply below an earlier one)
#   skip0             every 32 MB from 32 MB
#   tail1, tail4      the last 1 or 4 strides only
#   at:A,B,...        at these MB offsets, in this order; at:512,0 fails with
#                     no evict at all (prompts/187 Update 2026-11-28)
#   0                 no partial reads: read the file whole (control)
# PREREAD=tail reads the last 64 KB before the full read.
# POSTREAD=A,B,...: 64 KB reads at these MB offsets right after the evict
#   (with NOFULL=1 the run is judged by them too).
# POSTFAULTS='{...}': Debug only; written to faults.json just before POSTREAD.
# READSZ: bytes per sample read (default 65536). NOCACHE=1 sets F_NOCACHE on
# the reader. NOFULL=1 skips the full read and passes when every sample read
# succeeded (the prompts/187 reply-size runs).
# make vm-partial-range runs the cases that fail before the fix.
# SIZE_MB (prep): size of big.bin, default 1024.
# KILL=1 kills the Provider after the evict, so the read goes to a fresh
# one (on 2026-11-25 the failing read was the first call of a cold start).
#
# PASS when the full read matches the source checksum. Adds a snapshot to
# the fixture source; make vm-fixture restores it.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

SRC="test@kopiabrowser:$GUEST_TESTREPO/source"
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
# REL/EVDIR: test another file already in the mount instead of the prepped one
# (e.g. a member of a package reported as a folder); its checksum comes
# from the same path in the fixture source.
DIR=${EVDIR:-t187}
WORK="$GUEST_TESTREPO/t187work"
# Each prep writes a new name (big-<stamp>.bin), so the file is a new item:
# a reused path keeps the item, and fileproviderd downloads the new content
# of an item it had materialized before, by itself (2026-11-28).
REL=${REL:-$(guest "cat $WORK/rel 2>/dev/null" || true)}
REL=${REL:-t187/big.bin}
FILE="$MNT/$REL"
STAGE="$GUEST_TESTREPO/source/$DIR"
T="perl -e 'alarm 120; exec @ARGV'"

fail() { echo "PARTIAL-EVICT: FAIL: $*" >&2; exit 1; }

latest() {
  tools/vm/vkopia.sh snapshot list "$SRC" --json |
    /usr/bin/python3 -c 'import json,sys; m=json.load(sys.stdin); print(m[-1]["id"] if m else "")'
}

flags() { guest "stat -f '0x%Xf size=%z' $FILE"; }

prep() {
  guest "[ -f $GUEST_TESTREPO/.complete ]" || fail "no test repo on the guest; run make vm-fixture"
  guest "$T ls $MNT/README.txt >/dev/null" || fail "KopiaTest isn't mounted; run make vm-fixture"
  guest "[ \$(df -g /System/Volumes/Data | awk 'NR==2 {print \$4}') -ge 4 ]" ||
    fail "under 4 GB free on the guest; run make vm-fixture"
  # stamp tells this prep's snapshot from an earlier one in the mount: an
  # older big.bin is still listed until the new snapshot arrives.
  local stamp size=$((${SIZE_MB:-1024} << 20))
  stamp=$(date +%s)$RANDOM
  REL=$DIR/big-$stamp.bin
  FILE="$MNT/$REL"
  guest "rm -rf $STAGE $WORK && mkdir -p $STAGE $WORK &&
    head -c $size /dev/urandom >$STAGE/big-$stamp.bin && echo $stamp >$STAGE/stamp && echo $REL >$WORK/rel"
  local before id=
  before=$(latest)
  tools/vm/vkopia.sh snapshot create "$GUEST_TESTREPO/source" --no-progress >/dev/null
  guest "$GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now"
  for i in $(seq 60); do
    sleep 5
    id=$(latest)
    [ -n "$id" ] && [ "$id" != "$before" ] && break
    id=
  done
  [ -n "$id" ] || fail "no new snapshot within 300 s"
  echo "snapshot $id"
  for i in $(seq 60); do
    guest "[ \"\$($T cat $MNT/$DIR/stamp 2>/dev/null)\" = $stamp ] &&
      [ \$(stat -f %z $FILE) = $size ]" && { echo "mounted: $(flags)"; return; }
    sleep 5
  done
  fail "$REL didn't show up in the mount within 300 s"
}

evict() {
  local target=$1
  guest "cat >$WORK/evict.swift <<'SWIFT'
import Foundation
let u = URL(fileURLWithPath: CommandLine.arguments[1])
for tries in 1...60 {
    do { try FileManager.default.evictUbiquitousItem(at: u); print(\"evicted \\(u.lastPathComponent)\"); exit(0) } catch {
        if tries == 60 { print(\"evict: \\(error)\"); exit(1) }
        Thread.sleep(forTimeInterval: 1)
    }
}
SWIFT
swift $WORK/evict.swift $target"
}

run() {
  local what=${1:-folder} since sum got sample_out=
  guest "$T ls -l $FILE" >/dev/null || fail "$FILE missing; run prep"
  guest "mkdir -p $WORK"
  sum=$(guest "shasum -a 256 $GUEST_TESTREPO/source/$REL | cut -d' ' -f1")
  since=$(guest "date '+%Y-%m-%d %H:%M:%S'")
  # Start from a dataless file, so the sampling is a real partial fetch.
  if [ "$(guest "stat -f %Xf $FILE")" != 40000060 ]; then
    evict "$FILE"; sleep 2
  fi
  echo "before: $(flags)"
  local stride=$((32 << 20)) first=0
  [ "${SAMPLE:-stride}" = head ] && stride=$((1 << 62))
  [ "${SAMPLE:-stride}" = skip0 ] && first=$stride
  # tail1 / tail4: the last 1 or 4 strides only, far from offset 0
  [ "${SAMPLE:-stride}" = tail1 ] && first=$(( $(guest "stat -f %z $FILE") - stride ))
  [ "${SAMPLE:-stride}" = tail4 ] && first=$(( $(guest "stat -f %z $FILE") - 4 * stride ))
  # at:A,B,...: 64 KB reads at these MB offsets, in this order.
  local at=-
  case ${SAMPLE:-stride} in at:*) at=${SAMPLE#at:} ;; esac
  local sample="$T /usr/bin/python3 -c '
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); n=0; rsz=int(sys.argv[5])
if sys.argv[6] == \"1\":
    import fcntl; fcntl.fcntl(fd, 48, 1)  # F_NOCACHE
offs=range(int(sys.argv[3]), os.fstat(fd).st_size, int(sys.argv[2]))
if sys.argv[4] != \"-\": offs=[int(m) << 20 for m in sys.argv[4].split(\",\")]
for off in offs:
    try: n+=len(os.pread(fd, rsz, off)); print(\"read at\", off >> 20, \"MB\")
    except OSError as e: print(\"read at\", off >> 20, \"MB:\", e)
print(\"sampled\", n, \"bytes\")' $FILE $stride $first $at ${READSZ:-65536} ${NOCACHE:-0}"
  if [ "$what" = race ]; then
    guest "$sample" & local pid=$!
    sleep 3
    evict "$MNT/$DIR"
    wait $pid || echo "sampling failed"
  elif [ "${SAMPLE:-stride}" != 0 ]; then
    # stride: 64 KB at 32 MB strides (2026-11-25); head: the first 64 KB only.
    sample_out=$(guest "$sample" 2>&1 || true); echo "$sample_out"
  else
    guest "$T cat $FILE >/dev/null && echo 'read whole'"
  fi
  echo "after sampling: $(flags)"
  case $what in
    folder) evict "$MNT/$DIR" ;;
    file) evict "$FILE" ;;
    none|race) ;;
    *) fail "unknown target $what" ;;
  esac
  sleep 2
  echo "after evict ($what): $(flags)"
  if [ "${KILL:-0}" = 1 ]; then
    guest "pkill -KILL -x Provider && echo 'killed Provider'" || echo "no Provider to kill"
    sleep 2
  fi
  if [ "${PREREAD:-}" = tail ]; then
    # Read the last 64 KB first: a range that covers what the tail
    # samplings materialized before the evict.
    guest "$T /usr/bin/python3 -c '
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); sz=os.fstat(fd).st_size
try: print(\"preread tail:\", len(os.pread(fd, 65536, sz-65536)))
except OSError as e: print(\"preread tail:\", e)' $FILE"
  fi
  if [ -n "${POSTFAULTS:-}" ]; then
    # Debug builds: switch faults.json before the post-evict reads.
    guest "printf '%s' '$POSTFAULTS' >\$HOME/Library/Group\\ Containers/L3UL39T9CD.org.liqui.kopiabrowser/faults.json"
  fi
  if [ -n "${POSTREAD:-}" ]; then
    # 64 KB reads at these MB offsets after the evict, before anything else.
    sample_out=$(guest "$T /usr/bin/python3 -c '
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY)
for m in sys.argv[2].split(\",\"):
    try: os.pread(fd, 65536, int(m) << 20); print(\"postread at\", m, \"MB\")
    except OSError as e: print(\"postread at\", m, \"MB:\", e)' $FILE $POSTREAD" 2>&1 || true)
    echo "$sample_out"
  fi
  if [ "${NOFULL:-0}" = 1 ]; then
    # Judge by the sample reads alone (prompts/187 reply-shape runs).
    echo "== log since $since =="
    guest "/usr/bin/log show --info --style compact --start '$since' --predicate \
      '(process == \"fileproviderd\" AND eventMessage CONTAINS \"VFSFileError\") OR eventMessage BEGINSWITH \"PROTO187\" OR eventMessage BEGINSWITH \"fetchPartialContents start\" OR (process == \"fileproviderd\" AND eventMessage CONTAINS \"to provide item\")' \
      2>/dev/null | grep -v '^Timestamp' | cut -c1-400 | tail -20" || true
    [ -n "$sample_out" ] && ! grep -q 'timed out\|Error' <<<"$sample_out" ||
      fail "a sample read failed"
    echo "PARTIAL-EVICT: PASS (samples only, SAMPLE=${SAMPLE:-stride} READSZ=${READSZ:-65536} NOCACHE=${NOCACHE:-0})"
    return
  fi
  local t0=$SECONDS
  got=$(guest "$T shasum -a 256 $FILE 2>&1 | cut -d' ' -f1" || true)
  echo "full read: ${got:-<none>} in $((SECONDS - t0)) s"
  echo "after read: $(flags)"

  echo "== log since $since =="
  guest "/usr/bin/log show --info --debug --style compact --start '$since' --predicate \
    '(process == \"fileproviderd\" AND (eventMessage CONTAINS[c] \"cannotMaterialize\" OR eventMessage CONTAINS \"content:partial\" OR eventMessage CONTAINS \"VFSFileError\" OR eventMessage CONTAINS \"evict\" OR eventMessage CONTAINS \"provide item\" OR eventMessage CONTAINS \"demoted\")) OR (subsystem == \"org.liqui.kopiabrowser\" AND (eventMessage CONTAINS \"fetchContents\" OR eventMessage CONTAINS \"fetchPartialContents done\" OR eventMessage CONTAINS \"failed\"))' \
    2>/dev/null | grep -v '^Timestamp' | grep -v -E \"itemPropagationStatusChanged|reconciliation update\" | cut -c1-300 | tail -40" || true

  [ "$got" = "$sum" ] || fail "the full read after $what didn't return the file (want $sum)"
  echo "PARTIAL-EVICT: PASS ($what, SAMPLE=${SAMPLE:-stride}, KILL=${KILL:-0})"
}

case ${1:-} in
  prep) prep ;;
  run) run "${2:-folder}" ;;
  *) echo "usage: $0 prep | run [folder|file|race|none]" >&2; exit 2 ;;
esac
