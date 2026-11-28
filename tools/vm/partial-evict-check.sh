#!/bin/bash
# Does a file that was partly fetched, then evicted, stay readable? (prompts/187)
# On 2026-11-25 a 1 GB file sampled with fetchPartialContents and then
# evicted with its folder failed every read with ETIMEDOUT, and
# fileproviderd logged cannotMaterialize on a content:partial item.
#
#   tools/vm/partial-evict-check.sh prep        put t187/big.bin (1 GB random) in the
#                                               fixture source, snapshot it with the kopia
#                                               CLI, wait for it in the KopiaTest mount
#   tools/vm/partial-evict-check.sh run [WHAT]  sample it (64 KB at 32 MB strides), evict
#                                               WHAT, then read it whole and compare
#
# WHAT: folder  evictUbiquitousItem on t187 (the 2026-11-25 case, default)
#       file    evictUbiquitousItem on big.bin itself
#       race    evict t187 while the sampling is still running
#       none    no evict (control: does the partial file read back?)
# SAMPLE=0 skips the partial reads (control: a fully read file, evicted).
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
# REL/EVDIR: test another file already in the mount instead of t187/big.bin
# (e.g. a member of a package reported as a folder); its checksum comes
# from the same path in the fixture source.
REL=${REL:-t187/big.bin}
DIR=${EVDIR:-t187}
FILE="$MNT/$REL"
STAGE="$GUEST_TESTREPO/source/$DIR"
WORK="$GUEST_TESTREPO/t187work"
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
  guest "rm -rf $STAGE $WORK && mkdir -p $STAGE $WORK &&
    head -c 1073741824 /dev/urandom >$STAGE/big.bin"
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
    guest "$T ls $MNT/$DIR 2>/dev/null | grep -qx big.bin" && { echo "mounted: $(flags)"; return; }
    sleep 5
  done
  fail "$DIR/big.bin didn't show up in the mount within 300 s"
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
  local what=${1:-folder} since sum got
  guest "$T ls -l $FILE" >/dev/null || fail "$FILE missing; run prep"
  guest "mkdir -p $WORK"
  sum=$(guest "shasum -a 256 $GUEST_TESTREPO/source/$REL | cut -d' ' -f1")
  since=$(guest "date '+%Y-%m-%d %H:%M:%S'")
  # Start from a dataless file, so the sampling is a real partial fetch.
  if [ "$(guest "stat -f %Xf $FILE")" != 40000060 ]; then
    evict "$FILE"; sleep 2
  fi
  echo "before: $(flags)"
  local sample="$T /usr/bin/python3 -c '
import os,sys
fd=os.open(sys.argv[1],os.O_RDONLY); n=0
for off in range(0, 1<<30, 32<<20):
    n+=len(os.pread(fd, 65536, off))
print(\"sampled\", n, \"bytes\")' $FILE"
  if [ "$what" = race ]; then
    guest "$sample" & local pid=$!
    sleep 3
    evict "$MNT/$DIR"
    wait $pid || echo "sampling failed"
  elif [ "${SAMPLE:-1}" = 1 ]; then
    # The 2026-11-25 pattern: 64 KB at 32 MB strides.
    guest "$sample"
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
  local t0=$SECONDS
  got=$(guest "$T shasum -a 256 $FILE 2>&1 | cut -d' ' -f1" || true)
  echo "full read: ${got:-<none>} in $((SECONDS - t0)) s"
  echo "after read: $(flags)"

  echo "== log since $since =="
  guest "/usr/bin/log show --info --debug --style compact --start '$since' --predicate \
    '(process == \"fileproviderd\" AND (eventMessage CONTAINS[c] \"cannotMaterialize\" OR eventMessage CONTAINS \"content:partial\" OR eventMessage CONTAINS \"VFSFileError\" OR eventMessage CONTAINS \"evict\" OR eventMessage CONTAINS \"provide item\" OR eventMessage CONTAINS \"demoted\")) OR (subsystem == \"org.liqui.kopiabrowser\" AND (eventMessage CONTAINS \"fetchContents\" OR eventMessage CONTAINS \"fetchPartialContents done\" OR eventMessage CONTAINS \"failed\"))' \
    2>/dev/null | grep -v '^Timestamp' | grep -v -E \"itemPropagationStatusChanged|reconciliation update\" | cut -c1-300 | tail -40" || true

  [ "$got" = "$sum" ] || fail "the full read after $what didn't return the file (want $sum)"
  echo "PARTIAL-EVICT: PASS ($what, SAMPLE=${SAMPLE:-1}, KILL=${KILL:-0})"
}

case ${1:-} in
  prep) prep ;;
  run) run "${2:-folder}" ;;
  *) echo "usage: $0 prep | run [folder|file|race|none]" >&2; exit 2 ;;
esac
