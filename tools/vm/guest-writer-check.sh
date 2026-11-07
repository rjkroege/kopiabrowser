#!/bin/bash
# Runs ON THE GUEST (piped over ssh by lib.sh's writer_check; prompts/130).
# Says whether the running KopiaWriter is the build in ~/Deploy.
#
#   bash -s -- [--since EPOCH] [--go-rev REV] <guest-writer-check.sh
#
#   --since EPOCH  fail if the writer started before EPOCH (guest clock)
#   --go-rev REV   fail if the writer's Go archive revision isn't REV
#
# Exit status: 0 the writer runs the deployed build, or isn't running;
# 1 it runs something else, or a check failed.
#
# Why: a connected Provider makes launchd relaunch the writer as soon as it
# is stopped. 050's VM run (2026-11-07) had it relaunch before the rsync, on
# the old framework, and keep running that after the deploy. `strings` on
# the file can't show this: it reads the new file, not what the process
# mapped. So compare inodes: rsync renames a new file over the old one, and
# a process started earlier still maps the old inode.
set -uo pipefail

since="" gorev=""
while [ $# -gt 0 ]; do
  case "$1" in
  --since) since="$2"; shift 2 ;;
  --go-rev) gorev="$2"; shift 2 ;;
  *) echo "usage: guest-writer-check.sh [--since EPOCH] [--go-rev REV]" >&2; exit 2 ;;
  esac
done

APP="$HOME/Deploy/KopiaBrowser.app"
EXE="$APP/Contents/Library/LoginItems/KopiaWriter.app/Contents/MacOS/KopiaWriter"
FW="$APP/Contents/Frameworks/KopiaExtension.framework/Versions/A/KopiaExtension"
LOG="$HOME/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/logs/writer-stderr.log"

pids=$(pgrep -x KopiaWriter)
if [ -z "$pids" ]; then
  echo "KopiaWriter: not running (launchd starts the deployed build on the next connection)"
  exit 0
fi
if [ "$(echo "$pids" | wc -l)" -gt 1 ]; then
  echo "KopiaWriter: FAIL: more than one running: $(echo $pids)"
  exit 1
fi
pid=$pids
fail=0

# Start time: now minus ps's elapsed time ([[dd-]hh:]mm:ss).
et=$(ps -o etime= -p "$pid" | tr -d ' ')
d=0
case "$et" in *-*) d=${et%%-*}; et=${et#*-} ;; esac
IFS=: read -r a b c <<<"$et"
if [ -n "$c" ]; then secs=$((10#$a * 3600 + 10#$b * 60 + 10#$c)); else secs=$((10#$a * 60 + 10#$b)); fi
start=$(($(date +%s) - d * 86400 - secs))
echo "KopiaWriter: pid $pid, started $(date -r "$start" '+%F %T')"
if [ -n "$since" ]; then
  if [ "$start" -lt "$since" ]; then
    echo "  FAIL: started before the deploy ($(date -r "$since" '+%F %T'))"
    fail=1
  else
    echo "  started after the deploy ($(date -r "$since" '+%F %T'))"
  fi
fi

# What it mapped vs what's on disk. lsof -F prints one field per line:
# i<inode> comes before n<name> within each file.
maps=$(lsof -a -p "$pid" -d txt -Fin 2>/dev/null | awk '/^i/ {i = substr($0, 2)} /^n/ {print i " " substr($0, 2)}')
for f in "$EXE" "$FW"; do
  base=${f#"$APP"/}
  want=$(stat -f %i "$f" 2>/dev/null)
  got=$(echo "$maps" | awk -v s="/${f##*/}" '{n = substr($0, index($0, " "))} substr(n, length(n) - length(s) + 1) == s {print $1; exit}')
  if [ -z "$want" ]; then
    echo "  FAIL: $base is not deployed"
    fail=1
  elif [ -z "$got" ]; then
    echo "  note: can't see $base in lsof's mappings; inode not checked"
  elif [ "$got" = "$want" ]; then
    echo "  maps the deployed $base (inode $got)"
  else
    echo "  FAIL: maps inode $got for $base, not the deployed $want (a stale build)"
    fail=1
  fi
done

# Go archive revision: Writer/main.swift's setLogPath writes it at start.
line=$(grep 'go archive revision' "$LOG" 2>/dev/null | tail -1)
if [ -z "$line" ]; then
  echo "  note: no 'go archive revision' line in writer-stderr.log"
  [ -n "$gorev" ] && fail=1
else
  logrev=${line##* }
  lt=$(date -j -f '%Y/%m/%d %H:%M:%S' "$(echo "$line" | cut -c1-19)" +%s 2>/dev/null || echo 0)
  if [ "$lt" -lt $((start - 2)) ]; then
    echo "  note: the last revision line ($logrev, $(echo "$line" | cut -c1-19)) is older than this writer"
    [ -n "$gorev" ] && fail=1
  elif [ -z "$gorev" ]; then
    echo "  go archive revision $logrev"
  elif [ "$logrev" = "$gorev" ]; then
    echo "  go archive revision $logrev (matches)"
  else
    echo "  FAIL: go archive revision $logrev, want $gorev"
    fail=1
  fi
fi

exit $fail
