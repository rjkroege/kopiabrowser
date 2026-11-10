#!/bin/bash
# prompts/151 (120 sub-prompt Z): build known state in one fresh directory of
# a mounted read-write KopiaBrowser domain, then collect every view of it
# for gokopiafp/cmd/fpaudit to check against tools/fp120-expected.tsv.
# Plain shell, run ON the machine that has the mount (the guest for a
# KopiaTest dry run). Everything it writes is confined to T=$MOUNT/fp120-<date>.
#
#   tools/fp120-scenario.sh [options] run      the scenario (Z step 1), prints T
#   tools/fp120-scenario.sh [options] collect  Snapshot Now, Audit Subtree, kopia ls,
#                                              fileproviderctl dump/check, fpaudit
#   tools/fp120-scenario.sh [options] all      run, then collect
#
# Options (or the environment variable in brackets):
#   -m MOUNT   the mount root [MOUNT]; default ~/Library/CloudStorage/KopiaBrowser-KopiaTest
#   -t NAME    the scenario directory's name [NAME]; default fp120-<UTC date-time>
#   -o DIR     where collect writes [OUT]; default /tmp/fp120/<NAME>
#   --go-ahead required for any mount other than KopiaTest: those commit into
#              a real kopia lineage (debugexercise is the production /a
#              lineage, prompts/120 "What debugexercise is"). Never the default.
#
# Collect also needs [defaults are the guest's, runbook §10]:
#   APP         KopiaBrowser.app with the --snapshot-now/--audit-subtree hooks
#               (~/Deploy/KopiaBrowser.app)
#   KOPIA       the kopia command line, read-only use (~/Deploy/bin/kopia with
#               the /tmp/kopiabrowser-testrepo fixture config and password)
#   SOURCE      the domain's kopia source (test@kopiabrowser:/tmp/kopiabrowser-testrepo/source)
#   PREFIX      the mount root's path inside SOURCE ("" for a whole-kTLD mount)
#   FPAUDIT     the fpaudit binary (~/Deploy/bin/fpaudit); skipped if missing
#   EXPECTED    the table (tools/fp120-expected.tsv next to this script, or
#               ~/Deploy/fp120-expected.tsv)
#
# Rules it keeps: never find/ls under ~/Library/CloudStorage outside T (it
# only touches paths it made); never signals the Provider; the app is quit
# with SIGTERM between hooks (each hook only acts in a fresh app process).
set -euo pipefail

MOUNT=${MOUNT:-$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest}
NAME=${NAME:-fp120-$(date -u +%Y%m%dT%H%M%SZ)}
OUT=${OUT:-}
GO_AHEAD=0
SETTLE=${SETTLE:-3}

while [ $# -gt 0 ]; do
  case $1 in
    -m) MOUNT=$2; shift 2 ;;
    -t) NAME=$2; shift 2 ;;
    -o) OUT=$2; shift 2 ;;
    --go-ahead) GO_AHEAD=1; shift ;;
    -h|--help) sed -n '2,32p' "$0"; exit 0 ;;
    -*) echo "unknown option $1" >&2; exit 2 ;;
    *) break ;;
  esac
done
[ $# -eq 1 ] || { sed -n '2,32p' "$0" >&2; exit 2; }
STEP=$1

OUT=${OUT:-/tmp/fp120/$NAME}
T=$MOUNT/$NAME
APP=${APP:-$HOME/Deploy/KopiaBrowser.app}
KOPIA=${KOPIA:-env KOPIA_PASSWORD=test-password KOPIA_CHECK_FOR_UPDATES=false KOPIA_LOG_DIR=/tmp/kopiabrowser-testrepo/logs $HOME/Deploy/bin/kopia --config-file=/tmp/kopiabrowser-testrepo/config}
SOURCE=${SOURCE:-test@kopiabrowser:/tmp/kopiabrowser-testrepo/source}
PREFIX=${PREFIX:-}
FPAUDIT=${FPAUDIT:-$HOME/Deploy/bin/fpaudit}
HERE=$(cd "$(dirname "$0")" && pwd)
EXPECTED=${EXPECTED:-}
[ -n "$EXPECTED" ] || for e in "$HERE/fp120-expected.tsv" "$HOME/Deploy/fp120-expected.tsv"; do
  [ -f "$e" ] && { EXPECTED=$e; break; }
done
RESULTS=/tmp/kopiabrowser-testrepo   # where a Debug app writes <hook>-result.txt

die() { echo "fp120: $*" >&2; exit 1; }
say() { echo "== $*"; }
settle() { sleep "${1:-$SETTLE}"; }

case $(basename "$MOUNT") in
  KopiaBrowser-KopiaTest) ;;
  *) [ $GO_AHEAD = 1 ] || die "$MOUNT is not the KopiaTest mount: it commits into a real lineage. Rerun with --go-ahead only with the user's go-ahead for this session." ;;
esac

# perl alarm: a dead domain makes file access in the mount hang (runbook §0).
alarm() { perl -e 'alarm shift; exec @ARGV' "$@"; }

# hook <name> <target>: run one app scripting hook in a fresh app process and
# wait for its result line ("ok …" / "error …").
hook() {
  local name=$1 target=$2 res=$RESULTS/$1-result.txt i
  rm -f "$res"
  pkill -TERM -f 'KopiaBrowser\.app/Contents/MacOS/KopiaBrowser' 2>/dev/null || true
  for i in $(seq 20); do pgrep -f 'KopiaBrowser\.app/Contents/MacOS/KopiaBrowser' >/dev/null || break; sleep 0.5; done
  local start line
  start=$(date '+%Y-%m-%d %H:%M:%S')
  open -n "$APP" --args "--$name" "$target"
  for i in $(seq 240); do
    if [ -s "$res" ]; then
      cat "$res"
      grep -q '^ok' "$res"
      return
    fi
    # A Release app writes no result file; its result line ("<name>: ok …")
    # is in the unified log (public, info level: needs --info), so read it
    # from there every 5 s. The last ndjson line is a {"count":…} summary.
    if [ $((i % 5)) -eq 0 ]; then
      line=$(/usr/bin/log show --info --start "$start" --style ndjson \
        --predicate "subsystem == \"org.liqui.kopiabrowser\" AND category == \"app\" AND eventMessage BEGINSWITH \"$name: \"" 2>/dev/null |
        /usr/bin/python3 -c 'import json,sys
p=sys.argv[1]+": "
for l in sys.stdin:
    try: m=json.loads(l).get("eventMessage","")
    except Exception: continue
    if m.startswith(p): print(m[len(p):]); break' "$name" 2>/dev/null) || line=
      if [ -n "$line" ]; then
        echo "$line"
        case $line in ok*) return 0 ;; *) return 1 ;; esac
      fi
    fi
    sleep 1
  done
  echo "error: no result for $name after 240 s (no $res, nothing in the app log)"
  return 1
}

# evict <file>: FileManager.evictUbiquitousItem, as Finder's Remove Download
# does (prompts/113, tools/vm/readbench).
evict() {
  local src=$WORK/evict.swift
  cat >"$src" <<'SWIFT'
import Foundation
for p in CommandLine.arguments.dropFirst() {
    let u = URL(fileURLWithPath: p)
    var tries = 0
    while true {
        do { try FileManager.default.evictUbiquitousItem(at: u); print("evicted \(p)"); break } catch {
            tries += 1
            if tries >= 60 { print("evict \(p): \(error)"); exit(1) }
            Thread.sleep(forTimeInterval: 1)
        }
    }
}
SWIFT
  swift "$src" "$@"
}

dataless() { [ $(( $(stat -f %Xf "$1") & 0x40000000 )) -ne 0 ]; }

run_scenario() {
  [ -d "$MOUNT" ] || die "no mount at $MOUNT"
  alarm 30 test -w "$MOUNT" || die "$MOUNT isn't writable (read-only mount?)"
  [ ! -e "$T" ] || die "$T already exists"
  WORK=$(mktemp -d /tmp/fp120-work.XXXXXX)
  trap 'rm -rf "$WORK"' EXIT

  say "T=$T"
  mkdir "$T"
  settle

  say "create"
  : >"$T/empty.txt"
  printf 'hello fp120\n' >"$T/small.txt"
  dd if=/dev/urandom of="$T/big.bin" bs=1m count=20 2>/dev/null
  mkdir "$T/dir"
  mkdir -p "$T/nest/a/b"
  printf 'leaf\n' >"$T/nest/a/b/leaf.txt"
  ln -s small.txt "$T/link"
  # 113's Gap113.nib recipe: an old-style nib bundle, one member hidden, one
  # with an old birth time; ditto'd in whole.
  mkdir -p "$WORK/Gap151.nib"
  printf 'info\n' >"$WORK/Gap151.nib/info.nib"
  printf 'classes\n' >"$WORK/Gap151.nib/classes.nib"
  printf 'objects\n' >"$WORK/Gap151.nib/keyedobjects.nib"
  chflags hidden "$WORK/Gap151.nib/info.nib"
  TZ=UTC SetFile -d '01/02/2020 08:04:00' "$WORK/Gap151.nib/classes.nib"
  ditto "$WORK/Gap151.nib" "$T/Gap151.nib"
  settle

  say "files that must be clean before the hard link and the evictions"
  printf 'hard link\n' >"$T/hl-src.txt"
  printf 'evict me\n' >"$T/evict.txt"
  printf 'evicted\n' >"$T/evicted.txt"
  settle
  say "Snapshot Now"
  hook snapshot-now "$T"
  settle 5

  say "metadata"
  printf 'tagged\n' >"$T/tagged.txt"
  cat >"$WORK/tags.plist" <<'PLIST'
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><array><string>Red
6</string></array></plist>
PLIST
  plutil -convert binary1 -o "$WORK/tags.bin" "$WORK/tags.plist"
  settle 1
  xattr -wx com.apple.metadata:_kMDItemUserTags "$(xxd -p "$WORK/tags.bin" | tr -d '\n')" "$T/tagged.txt"
  printf 'xattr\n' >"$T/xattr.txt"
  settle 1
  xattr -w com.apple.metadata:kMDItemWhereFroms fp120 "$T/xattr.txt"
  printf '#!/bin/sh\necho fp120\n' >"$T/exec.sh"
  settle 1
  chmod 755 "$T/exec.sh"
  printf 'mtime\n' >"$T/mtime.txt"
  printf 'btime\n' >"$T/btime.txt"
  settle
  TZ=UTC touch -m -t 202001020304.05 "$T/mtime.txt"
  TZ=UTC SetFile -d '01/02/2020 03:04:05' "$T/btime.txt"
  settle

  say "structure"
  printf 'renamed\n' >"$T/renamed-old.txt"
  mkdir "$T/src"
  printf 'moved\n' >"$T/src/moved.txt"
  printf 'A\n' >"$T/swapA.txt"
  printf 'BB\n' >"$T/swapB.txt"
  printf 'doomed\n' >"$T/doomed.txt"
  mkdir -p "$T/doomeddir/y"
  printf 'x\n' >"$T/doomeddir/x.txt"
  printf 'z\n' >"$T/doomeddir/y/z.txt"
  settle
  mv "$T/renamed-old.txt" "$T/renamed.txt"
  mv "$T/src/moved.txt" "$T/dir/moved.txt"
  mv "$T/swapA.txt" "$T/swap.tmp"
  mv "$T/swapB.txt" "$T/swapA.txt"
  mv "$T/swap.tmp" "$T/swapB.txt"
  rm "$T/doomed.txt"
  rm -r "$T/doomeddir"
  settle

  say "content"
  printf 'first\n' >"$T/overwrite.txt"
  printf 'one\n' >"$T/append.txt"
  dd if=/dev/urandom of="$T/uploading.bin" bs=1m count=20 2>/dev/null
  settle
  printf 'second version\n' >"$T/overwrite.txt"
  printf 'two\n' >>"$T/append.txt"
  say "edit while a Snapshot Now upload runs"
  ( hook snapshot-now "$T" >"$WORK/snap2.txt" 2>&1 ) &
  local snap=$!
  sleep 1.5
  printf 'tail\n' >>"$T/uploading.bin"
  wait $snap || true
  cat "$WORK/snap2.txt"
  settle

  say "eviction"
  dataless "$T/evict.txt" && echo "evict.txt is already dataless"
  evict "$T/evict.txt" "$T/evicted.txt"
  # evictUbiquitousItem returns before the file is dataless (151 dry run).
  local i
  for i in $(seq 60); do
    dataless "$T/evict.txt" && dataless "$T/evicted.txt" && break
    sleep 1
  done
  dataless "$T/evict.txt" && echo "evict.txt dataless after eviction: ok" || echo "evict.txt NOT dataless after eviction"
  alarm 60 cat "$T/evict.txt" >/dev/null
  dataless "$T/evict.txt" && echo "evict.txt still dataless after the read" || echo "evict.txt materialized again by the read: ok"

  say "known-lossy controls"
  ln "$T/hl-src.txt" "$T/hl-link.txt"
  printf 'chgrp\n' >"$T/chgrp.txt"
  printf 'noxattr\n' >"$T/noxattr.txt"
  settle
  chgrp "$(alt_gid)" "$T/chgrp.txt"
  xattr -w org.example.fp120 x "$T/noxattr.txt"
  settle

  echo "$T"
}

# alt_gid: a group of the user other than the primary one.
alt_gid() {
  local g p
  p=$(id -g)
  for g in $(id -G); do
    [ "$g" != "$p" ] && { echo "$g"; return; }
  done
  die "the user has only one group; can't chgrp"
}

collect() {
  [ -d "$T" ] || die "no $T (run first, or pass -t)"
  mkdir -p "$OUT"
  local rel=$NAME
  [ -n "$PREFIX" ] && rel=${PREFIX%/}/$NAME

  say "final Snapshot Now"
  hook snapshot-now "$T" | tee "$OUT/snapshot-now.txt"
  say "settle 20 s"
  settle 20

  say "Audit Subtree"
  hook audit-subtree "$T" | tee "$OUT/audit-subtree.txt" || true
  local report
  report=$(sed -n 's/^ok //p' "$OUT/audit-subtree.txt")
  if [ -n "$report" ] && [ -f "$report" ]; then
    cp "$report" "$OUT/audit.json"
  else
    echo "no audit report; fpaudit runs without the audit and enum legs"
  fi

  say "kopia ls of $rel in the newest snapshot of $SOURCE"
  local man obj
  man=$($KOPIA snapshot list "$SOURCE" --json 2>/dev/null | /usr/bin/python3 -c 'import json,sys; m=json.load(sys.stdin); print(m[-1]["id"], m[-1]["rootEntry"]["obj"])')
  echo "$man" >"$OUT/manifest.txt"
  obj=${man#* }
  echo "manifest ${man% *}, root $obj"
  TZ=UTC $KOPIA ls -l -r "$obj/$rel" >"$OUT/kopia-ls.txt" 2>"$OUT/kopia-ls.err" || cat "$OUT/kopia-ls.err"
  : >"$OUT/kopia-links.tsv"
  local mode size d tm tz oid name
  while read -r mode size d tm tz oid name; do
    [ "${mode:0:1}" = L ] || continue
    printf '%s\t%s\n' "$name" "$($KOPIA show "$oid" 2>/dev/null)" >>"$OUT/kopia-links.tsv"
  done <"$OUT/kopia-ls.txt"

  say "fileproviderctl dump / check"
  fileproviderctl dump >"$OUT/dump.txt" 2>&1 || true
  fileproviderctl check -a "$T" -v -P >"$OUT/fpck.txt" 2>&1 || true
  grep -E 'stream reset|reconciliation \(|errors:' "$OUT/dump.txt" | head -20 || true
  tail -5 "$OUT/fpck.txt" || true

  # The table's gid is the group the scenario set (alt_gid), not the file's
  # current one, so a reverted chgrp still shows.
  [ -f "$EXPECTED" ] || die "no expected table (EXPECTED)"
  sed "s/@GID@/$(alt_gid)/" "$EXPECTED" >"$OUT/expected.tsv"

  if [ -x "$FPAUDIT" ]; then
    say "fpaudit"
    local args=(-expected "$OUT/expected.tsv" -subtree "$NAME" -mount "$MOUNT" -tmp "$OUT")
    [ -f "$OUT/audit.json" ] && args+=(-audit "$OUT/audit.json")
    [ -s "$OUT/kopia-ls.txt" ] && args+=(-kopia-ls "$OUT/kopia-ls.txt" -kopia-links "$OUT/kopia-links.tsv")
    set +e
    "$FPAUDIT" "${args[@]}" "$(basename "$MOUNT" | sed 's/^KopiaBrowser-//')" | tee "$OUT/fpaudit.txt"
    echo "fpaudit exit ${PIPESTATUS[0]}" | tee -a "$OUT/fpaudit.txt"
    "$FPAUDIT" "${args[@]}" -json "$(basename "$MOUNT" | sed 's/^KopiaBrowser-//')" >"$OUT/fpaudit.json"
    set -e
  else
    echo "no fpaudit at $FPAUDIT; run it by hand on $OUT"
  fi
  echo "collected into $OUT"
}

case $STEP in
  run) run_scenario ;;
  collect) collect ;;
  all) run_scenario; collect ;;
  *) die "unknown step $STEP" ;;
esac
