#!/bin/zsh
# t191.sh — host checks for prompts/191 (retry a failed debounce commit,
# follow the network state). Run with no arguments for the list of stages.
#
# Nothing here touches the Provider, the writer or fileproviderd. "block"
# and "unblock" edit /etc/hosts (sudo) to make commits fail while the
# network stays up: commits go to B2's S3 endpoint, reads come from the CDN,
# so browsing keeps working while uploads fail.

emulate -L zsh
setopt err_return pipe_fail no_unset
zmodload zsh/datetime

ENDPOINT=${T191_ENDPOINT:-s3.ca-east-006.backblazeb2.com}   # kopia repository status: storage.config.endpoint
GROUP=L3UL39T9CD.org.liqui.kopiabrowser
PLIST="$HOME/Library/Group Containers/$GROUP/Library/Preferences/$GROUP.plist"
DIR=${T191_DIR:-$HOME/Library/Logs/kopiabrowser-t191}
MARK="# t191-block (tools/t191.sh)"
LOG=/usr/bin/log    # bare `log` is shadowed in this shell setup
PRED='subsystem == "org.liqui.kopiabrowser" AND (category == "writer" OR category == "extension")'

say() { print -r -- "t191: $*" }
die() { print -r -- "t191: $*" >&2; return 1 }

usage() {
  cat <<EOF
usage: tools/t191.sh <stage> [args]

Recording (runs locally, keeps going while the network is off):
  watch-start          record writer+extension logs and the app flags to
                       $DIR (log stream + a 5 s flag sampler)
  watch-stop           stop recording
  watch-show [N]       last N (default 40) recorded log lines with 191 events
                       and the last flag samples

  Start recording before A (and leave it running through B–D): the
  writer's snapshot.completed / snapshot.waiting / "network: available"
  lines are .info, which the persisted unified log does not keep (seen
  2026-12-10), so "log show" afterwards can miss them. Only
  snapshot.failed (.error) is reliably persisted.

A — offline, then back online:
  watch-start; edit FILE; within 30 s turn Wi-Fi off; wait ~1 min; turn it
  back on; wait ~2 min; then watch-show. Expect: network: available=false,
  event snapshot.waiting, flags networkUnavailable/waitingOffline set while
  offline; network: available=true, then event snapshot.completed ~60 s
  later, flags cleared.

State:
  status               network, the /etc/hosts block, the app flags, and the
                       writer's 191 events in the last 20 min (log show)
  flags                the app flags only (networkUnavailable, waitingOffline,
                       commitFailing, lastSaved)

B — failures while the network is up, then giving up (~10 min):
  block                add "0.0.0.0 $ENDPOINT" to /etc/hosts (sudo), flush
                       DNS, and check the writer holds no open connection to
                       the endpoint (an existing keep-alive would bypass it)
  edit FILE            append a timestamped line to FILE (a scratch file in a
                       read-write mount); the debounce commit fires ~30 s later
  (then wait ~9 min; "watch-show" or "status" shows attempts 1..4, gaveUp)

C — the button:
  (click "Network should be fixed, please try again" in the app while
   still blocked: expect "Still failing…" and attempts restarting at 1)
  unblock              remove the /etc/hosts line (sudo) and flush DNS; the
                       next retry (≤ ~2 min) should commit

D — offline reads:
  read FILE            FILE must be dataless (never downloaded): time a cat
                       of it. Offline it should fail at once ("Operation timed
                       out"); online, succeed.
  (turn Wi-Fi off, "read FILE"; turn it on, "read FILE" again)

Environment: T191_ENDPOINT, T191_DIR.
EOF
}

flush_dns() {
  sudo dscacheutil -flushcache
  sudo killall -HUP mDNSResponder
}

resolved() { dscacheutil -q host -a name "$ENDPOINT" | awk '/^ip_address:/{print $2}' | sort -u }

writer_pid() { pgrep -x KopiaWriter || true }

flags() {
  [[ -f $PLIST ]] || { say "no App Group plist at $PLIST"; return 0 }
  local k
  for k in networkUnavailable waitingOffline commitFailing lastSaved; do
    printf '  %-19s %s\n' "$k" "$(plutil -extract $k json -o - "$PLIST" 2>/dev/null || print '(unset)')"
  done
  # The file can lag cfprefsd's cache by a little; the app reads through
  # cfprefsd. Good enough for watching transitions.
}

network() {
  local gw
  gw=$(route -n get default 2>/dev/null | awk '/gateway:/{print $2}') || true
  if [[ -n ${gw:-} ]]; then print "  default route via $gw"; else print "  no default route (offline)"; fi
}

hosts_block() {
  if grep -qF "$MARK" /etc/hosts; then print "  /etc/hosts: $ENDPOINT BLOCKED"; else print "  /etc/hosts: not blocked"; fi
}

events_since() {
  $LOG show --info --last "$1" --style compact --predicate "$PRED" 2>/dev/null |
    grep -E 'event snapshot\.|network: available|staging sweep|fetchContents (failed|cancelled)' | cut -c1-260 | tail -${2:-30} || true
}

cmd_status() {
  say "status at $(date +%T)"
  network; hosts_block
  print "  resolves to: $(resolved | tr '\n' ' ')"
  print "  writer pid: $(writer_pid)"
  flags
  print "writer 191 events, last 20 min:"
  events_since 20m 30
}

cmd_watch_start() {
  mkdir -p "$DIR"
  [[ -f $DIR/stream.pid ]] && kill -0 "$(<$DIR/stream.pid)" 2>/dev/null && die "already recording (watch-stop first)"
  local stamp=$(date +%Y%m%d-%H%M%S)
  nohup $LOG stream --info --style compact --predicate "$PRED" > "$DIR/log-$stamp.txt" 2>&1 &!
  print $! > "$DIR/stream.pid"
  nohup zsh -c '
    plist=$1; out=$2
    while true; do
      line="$(date +%T)"
      for k in networkUnavailable waitingOffline commitFailing lastSaved; do
        v=$(plutil -extract $k json -o - "$plist" 2>/dev/null || echo unset)
        line+=" $k=${v//$'"'"'\n'"'"'/}"
      done
      gw=$(route -n get default 2>/dev/null | awk "/gateway:/{print \$2}")
      line+=" route=${gw:-none}"
      print -r -- "$line" >> "$out"
      sleep 5
    done' _ "$PLIST" "$DIR/flags-$stamp.txt" > /dev/null 2>&1 &!
  print $! > "$DIR/sampler.pid"
  ln -sf "log-$stamp.txt" "$DIR/log-current.txt"
  ln -sf "flags-$stamp.txt" "$DIR/flags-current.txt"
  say "recording to $DIR/{log,flags}-$stamp.txt"
}

cmd_watch_stop() {
  local f
  for f in stream sampler; do
    if [[ -f $DIR/$f.pid ]]; then kill "$(<$DIR/$f.pid)" 2>/dev/null || true; rm -f "$DIR/$f.pid"; fi
  done
  say "recording stopped; files stay in $DIR"
}

cmd_watch_show() {
  local n=${1:-40}
  [[ -e $DIR/log-current.txt ]] || die "nothing recorded yet (watch-start)"
  print "== log ($DIR/log-current.txt)"
  grep -E 'event snapshot\.|network: available|staging sweep|fetchContents (failed|cancelled)' "$DIR/log-current.txt" | cut -c1-260 | tail -$n || true
  print "== flags ($DIR/flags-current.txt)"
  tail -8 "$DIR/flags-current.txt" 2>/dev/null || true
}

cmd_block() {
  grep -qF "$MARK" /etc/hosts && { say "already blocked"; return 0 }
  local ips=($(resolved))
  (( ${#ips} )) && print -l $ips > "$DIR/ips" 2>/dev/null || true
  say "blocking $ENDPOINT (was ${ips[*]:-unresolved})"
  print "0.0.0.0 $ENDPOINT $MARK" | sudo tee -a /etc/hosts > /dev/null
  flush_dns
  say "now resolves to: $(resolved | tr '\n' ' ')"
  local w=$(writer_pid) ip open=0
  if [[ -n $w ]]; then
    for ip in $ips; do
      lsof -a -n -P -i "@$ip" -p "$w" 2>/dev/null | grep -q ESTABLISHED && open=1
    done
  fi
  if (( open )); then
    say "WARNING: the writer still has an open connection to $ENDPOINT; a commit would reuse it."
    say "Wait ~2 min (idle keep-alives close after 90 s) and run 'block' again to recheck before 'edit'."
  else
    say "no open writer connection to it; go ahead with 'edit FILE'"
  fi
}

cmd_unblock() {
  grep -qF "$MARK" /etc/hosts || { say "not blocked"; return 0 }
  # sed -i on /etc/hosts via a temp copy, keeping its owner and mode.
  local tmp=$(mktemp)
  grep -vF "$MARK" /etc/hosts > "$tmp"
  sudo cp "$tmp" /etc/hosts; rm -f "$tmp"
  flush_dns
  say "unblocked; $ENDPOINT resolves to: $(resolved | tr '\n' ' ')"
}

cmd_edit() {
  local f=${1:-}
  [[ -n $f ]] || die "edit needs FILE (a scratch file in a read-write mount)"
  [[ $f == $HOME/Library/CloudStorage/KopiaBrowser-* || $f == */Library/CloudStorage/KopiaBrowser-* ]] ||
    die "$f is not under ~/Library/CloudStorage/KopiaBrowser-*"
  print -r -- "t191 edit $(date '+%Y-%m-%d %H:%M:%S')" >> "$f"
  say "appended to $f at $(date +%T); debounce commit due ~$(date -v+30S +%T)"
}

cmd_read() {
  local f=${1:-}
  [[ -n $f ]] || die "read needs FILE (one never downloaded)"
  local flags=$(ls -lO "$f" 2>/dev/null | awk '{print $5}')
  [[ $flags == *dataless* ]] || say "note: $f is not dataless ($flags); the read will be served locally"
  network
  local t0 rc=0
  t0=$EPOCHREALTIME
  cat "$f" > /dev/null 2> "$DIR/read.err" || rc=$?
  printf 't191: cat exit=%d in %.2f s %s\n' $rc $(( EPOCHREALTIME - t0 )) "$(<$DIR/read.err)"
  rm -f "$DIR/read.err"
}

main() {
  local stage=${1:-}
  (( $# )) && shift
  mkdir -p "$DIR"
  case $stage in
    status)      cmd_status ;;
    flags)       flags ;;
    watch-start) cmd_watch_start ;;
    watch-stop)  cmd_watch_stop ;;
    watch-show)  cmd_watch_show "$@" ;;
    block)       cmd_block ;;
    unblock)     cmd_unblock ;;
    edit)        cmd_edit "$@" ;;
    read)        cmd_read "$@" ;;
    ""|-h|help|--help) usage ;;
    *) usage; return 2 ;;
  esac
}

main "$@"
