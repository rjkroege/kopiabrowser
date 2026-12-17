#!/bin/bash
# Replica test for prompts/187: partial fetches that leave a 1 GB plain file
# permanently unreadable (every read ETIMEDOUT, fileproviderd
# update-item ... cannotMaterialize, VFSFileError 33). Each case is a new
# file, prepped and run with tools/vm/partial-evict-check.sh:
#
#   down        64 KB at 512 MB, then at 0. No evict: the second read fails.
#   down-mid    64 KB at 700 MB, then at 300 MB.
#   tail-evict  64 KB in the last 32 MB, evict the file, read it whole
#               (the read from 0 fails).
#   forward     64 KB at 0, 32, 64 MB: adjacent 32 MiB replies fail unless
#               each grows the held run by 64 MiB.
#   hole        64 KB at 0, 512, then 256 MB (into the hole between).
#   stride      the 2026-11-25 pattern (64 KB at 32 MB strides), evict the
#               folder, read whole. Fails whenever the cache's last reply
#               didn't reach [0, EOF), so it can pass by luck.
#   control     read whole, evict the file, read whole. Must pass.
#
# Before the fix: down, down-mid, tail-evict FAIL every time (2026-11-28,
# guest build b517b5d5); forward and hole fail with 32 MiB chunk replies
# (prototype). PASS when every case reads back the file.
#
#   tools/vm/partial-range-check.sh [CASE ...]     default: all
#
# Needs KopiaTest mounted (make vm-fixture). Runs make vm-fixture between
# cases to keep 4 GB free, and at the end.
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

# shape CASE: prints "SAMPLE WHAT" for partial-evict-check.sh (bash 3.2: no
# associative arrays).
shape() {
  case $1 in
    down) echo "at:512,0 none" ;;
    down-mid) echo "at:700,300 none" ;;
    tail-evict) echo "tail1 file" ;;
    forward) echo "at:0,32,64 none" ;;
    hole) echo "at:0,512,256 none" ;;
    stride) echo "stride folder" ;;
    control) echo "0 file" ;;
    *) return 1 ;;
  esac
}
CASES=("$@")
[ ${#CASES[@]} = 0 ] && CASES=(down down-mid tail-evict forward hole stride control)

OUT=build/partial-range-check
mkdir -p "$OUT"
pass=() fail=()
n=0
for c in "${CASES[@]}"; do
  read -r sample what <<<"$(shape "$c")" || die "unknown case $c (down down-mid tail-evict forward hole stride control)"
  # Each 1 GB case costs up to 3 GB on the guest; prep wants 4 GB free.
  if [ $n -gt 0 ] && [ $((n % 2)) = 0 ]; then make vm-fixture >"$OUT/fixture.log" 2>&1 || die "make vm-fixture failed"; fi
  n=$((n + 1))
  echo "== $c (SAMPLE=$sample, evict $what)"
  if ! SIZE_MB=1024 tools/vm/partial-evict-check.sh prep >"$OUT/$c.prep.log" 2>&1; then
    tail -3 "$OUT/$c.prep.log"; fail+=("$c(prep)"); continue
  fi
  if SAMPLE=$sample tools/vm/partial-evict-check.sh run "$what" >"$OUT/$c.log" 2>&1; then
    pass+=("$c")
  else
    fail+=("$c")
  fi
  grep -E '^(read at|sampled|full read)' "$OUT/$c.log" | sed 's/^/  /'
  echo "  fileproviderd VFSFileError lines: $(grep -c -E "cannotMaterialize|VFSFileError" "$OUT/$c.log")  $(grep PARTIAL-EVICT "$OUT/$c.log" | cut -c1-70)"
done
make vm-fixture >"$OUT/fixture.log" 2>&1 || echo "warning: final make vm-fixture failed"

echo "passed: ${pass[*]:-none}"
echo "failed: ${fail[*]:-none}"
echo "logs: $OUT/"
[ ${#fail[@]} = 0 ] && echo "PARTIAL-RANGE: PASS" && exit 0
echo "PARTIAL-RANGE: FAIL"
exit 1
