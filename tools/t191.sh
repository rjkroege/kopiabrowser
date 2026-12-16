#!/bin/zsh
# t191.sh — host checks for prompts/191 (retry a failed commit, report a
# slow one, stop / try again, follow the network state). Run with no
# arguments for the list of stages.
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

Guided stages (each starts the recording if it isn't running, tells you
when to switch Wi-Fi or click, waits, and prints PASS/FAIL):
  a FILE    edit FILE, you go offline ~1 min, back online; expects the
            commit to wait, then go through ~60 s after the network returns
  b FILE    send the upload host to a local listener that never answers
            (IPv4 and IPv6), edit FILE, watch ~20
            min: expect upload.state slow 2-3.5 min after the commit starts, then
            the attempt ended as failed ("upload made no progress") about
            6 min in, upload.state failing, and the retry 4 min later
  c         after b, still blocked: you click "Stop trying for now?"
            (expects upload.state stopped and no more attempts); then it
            unblocks, you click "Try again now", and it expects the commit
  d PATH    PATH = a file never downloaded (cloud icon), or a folder holding
            one directly; you go offline, it reads 1 MiB (should fail at
            once), you go online, it reads again (should work)
  FILE is a scratch file in a read-write mount, e.g.
  ~/Library/CloudStorage/KopiaBrowser-a/pupu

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
  event snapshot.waiting, flag networkUnavailable set while offline;
  network: available=true, then event snapshot.completed ~60 s later, the
  flag cleared.

State:
  status               network, the /etc/hosts block, the app flags, and the
                       writer's 191 events in the last 20 min (log show)
  flags                the app flags only (networkUnavailable, uploadState)

B — a commit that makes no progress while the network is up (~15 min):
  block                start a listener on 127.0.0.1 and ::1 port 443 that
                       accepts and never answers (sudo), and add
                       "127.0.0.1 $ENDPOINT" and "::1 $ENDPOINT" to
                       /etc/hosts (sudo), flush the DS cache (mDNSResponder
                       is not restarted), and check the writer holds no open
                       connection to the endpoint (a keep-alive would bypass
                       the block)
  edit FILE            append a timestamped line to FILE (a scratch file in a
                       read-write mount); the debounce commit fires ~30 s later
  (then watch: upload.state slow, snapshot.failed, upload.state failing,
   a retry 4 min later)

C — the buttons:
  (click "Stop trying for now?" while still blocked: upload.state stopped)
  unblock              remove the /etc/hosts lines (sudo) and flush the DS
                       cache
  (click "Try again now": the commit should go through)

D — offline reads:
  read FILE            FILE must be dataless (never downloaded): time a cat
                       of it. Offline it should fail at once ("Operation timed
                       out"); online, succeed.
  (turn Wi-Fi off, "read FILE"; turn it on, "read FILE" again)

Environment: T191_ENDPOINT, T191_DIR.
EOF
}

# mDNSResponder reads /etc/hosts itself; it is not restarted (a HUP was the
# likely cause of the stuck lookups of 2026-12-15).
flush_dns() {
  sudo dscacheutil -flushcache
}

resolved() { dscacheutil -q host -a name "$ENDPOINT" | awk '/^ip_address:/{print $2}' | sort -u }

writer_pid() { pgrep -x KopiaWriter || true }

flags() {
  [[ -f $PLIST ]] || { say "no App Group plist at $PLIST"; return 0 }
  local k
  for k in networkUnavailable uploadState; do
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
    grep -E 'event (snapshot|upload)\.|network: available|staging sweep|fetchContents (failed|cancelled)' | cut -c1-260 | tail -${2:-30} || true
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
  # log stream died once mid-run (2026-12-15 ~05:57); restart it if it exits.
  nohup zsh -c '
    while true; do
      '"$LOG"' stream --info --style compact --predicate "$1" >> "$2" 2>&1
      sleep 1
    done' _ "$PRED" "$DIR/log-$stamp.txt" > /dev/null 2>&1 &!
  print $! > "$DIR/stream.pid"
  nohup zsh -c '
    plist=$1; out=$2
    while true; do
      line="$(date +%T)"
      for k in networkUnavailable uploadState; do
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
    if [[ -f $DIR/$f.pid ]]; then
      kill -STOP "$(<$DIR/$f.pid)" 2>/dev/null || true   # no restart while its child goes
      pkill -P "$(<$DIR/$f.pid)" 2>/dev/null || true
      kill -KILL "$(<$DIR/$f.pid)" 2>/dev/null || true
      rm -f "$DIR/$f.pid"
    fi
  done
  say "recording stopped; files stay in $DIR"
}

cmd_watch_show() {
  local n=${1:-40}
  [[ -e $DIR/log-current.txt ]] || die "nothing recorded yet (watch-start)"
  print "== log ($DIR/log-current.txt)"
  grep -E 'event (snapshot|upload)\.|network: available|staging sweep|fetchContents (failed|cancelled)' "$DIR/log-current.txt" | cut -c1-260 | tail -$n || true
  print "== flags ($DIR/flags-current.txt)"
  tail -8 "$DIR/flags-current.txt" 2>/dev/null || true
}

# tarpit_start / tarpit_stop: a root listener on 127.0.0.1:443 and
# [::1]:443 that accepts connections and never writes (binding 443 on
# loopback needs root).
TARPIT='import os, resource, select, socket, sys
# kopia retries open many connections: hold at most 2000, dropping the
# oldest (a dropped one gets a reset, i.e. a fast failure, so keep the cap
# well above what one attempt opens). EMFILE killed it at 256 (2026-12-16).
resource.setrlimit(resource.RLIMIT_NOFILE, (4096, 4096))
ls = []
for fam, addr in ((socket.AF_INET, "127.0.0.1"), (socket.AF_INET6, "::1")):
    s = socket.socket(fam); s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind((addr, 443)); s.listen(512); ls.append(s)
open(sys.argv[1], "w").write(str(os.getpid()))
held = []
while True:
    r, _, _ = select.select(ls, [], [])
    for s in r:
        held.append(s.accept()[0])
        if len(held) > 2000:
            held.pop(0).close()'

tarpit_pid() { [[ -s $DIR/tarpit.pid ]] && print -r -- "$(<$DIR/tarpit.pid)" }

tarpit_start() {
  [[ -n $(tarpit_pid) ]] && nc -z -G 2 127.0.0.1 443 2>/dev/null && return 0
  rm -f "$DIR/tarpit.pid"
  # sudo -b backgrounds it without the shell's job control (a plain
  # "sudo ... &" never came up, 2026-12-16); the listener writes its own pid
  # once both ports are bound.
  sudo -b /usr/bin/python3 -I -c "$TARPIT" "$DIR/tarpit.pid" > "$DIR/tarpit.log" 2>&1 || {
    say "tarpit: sudo failed"; return 1 }
  local i
  for i in {1..15}; do
    [[ -s $DIR/tarpit.pid ]] && nc -z -G 2 127.0.0.1 443 2>/dev/null && break
    sleep 1
  done
  if [[ ! -s $DIR/tarpit.pid ]]; then
    say "tarpit did not start within 15 s: $(<$DIR/tarpit.log)"; return 1
  fi
  say "tarpit listening on 127.0.0.1:443 and [::1]:443 (pid $(tarpit_pid))"
}

tarpit_stop() {
  local pid=$(tarpit_pid)
  [[ -n $pid ]] || return 0
  sudo kill "$pid" 2>/dev/null || true
  rm -f "$DIR/tarpit.pid"
  say "tarpit stopped"
}

cmd_block() {
  grep -qF "$MARK" /etc/hosts && { say "already blocked"; return 0 }
  local ips=($(resolved))
  (( ${#ips} )) && print -l $ips > "$DIR/ips" 2>/dev/null || true
  say "blocking $ENDPOINT (was ${ips[*]:-unresolved})"
  # 0.0.0.0 / :: are refused at once, so kopia gave up in ~50 s and the
  # attempt never stalled (2026-12-16). A listener that accepts and never
  # answers makes every request hang until its TLS handshake timeout.
  tarpit_start || return 1
  print "127.0.0.1 $ENDPOINT $MARK\n::1 $ENDPOINT $MARK" | sudo tee -a /etc/hosts > /dev/null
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
  tarpit_stop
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

# ---- guided stages ---------------------------------------------------------

recording() { [[ -f $DIR/stream.pid ]] && kill -0 "$(<$DIR/stream.pid)" 2>/dev/null }
ensure_watch() { recording || cmd_watch_start }

# mark: the current length of the recorded log; events after it are new.
mark() { wc -l < "$DIR/log-current.txt" | tr -d ' ' }

# new_events FROM: the snapshot and upload events recorded after line FROM:
# the Provider's "go event" lines (every kind, with its fields) and the
# writer's "event" lines (the ones it logs, also with no Provider attached).
new_events() {
  tail -n +$(( $1 + 1 )) "$DIR/log-current.txt" |
    grep -E 'go event: .*"kind":"(snapshot|upload)\.|event (snapshot|upload)\.[a-z]+ handle=' |
    sed -E 's/^[0-9-]+ ([0-9:]+)\.[0-9]+ .*(go event: |event )/\1 /' || true
}

# has_event FROM KIND [TEXT]: event KIND (e.g. snapshot.completed,
# upload.state) after line FROM, in either form, whose line matches the
# regex TEXT (the writer logs state=X, the Provider "state":"X").
has_event() {
  local k=${2//./\\.}
  new_events $1 | grep -E "\"kind\":\"$k\"|^[0-9:]+ $k " | grep -qE -- "${3:-}"
}

online() { [[ -n $(route -n get default 2>/dev/null | awk '/gateway:/{print $2}') ]] }

# wait_net on|off: until the default route appears or disappears.
wait_net() {
  local want=$1
  until { [[ $want == on ]] && online } || { [[ $want == off ]] && ! online }; do sleep 1; done
  say "$(date +%T) network $want"
}

# wait_for FROM KIND SECONDS [TEXT]: until event KIND (with TEXT) after line
# FROM, or timeout. Prints each new event as it arrives. Returns 1 on
# timeout.
wait_for() {
  local from=$1 kind=$2 limit=$3 text=${4:-} shown=0 t0=$EPOCHSECONDS n
  while (( EPOCHSECONDS - t0 < limit )); do
    n=$(new_events $from | wc -l | tr -d ' ')
    if (( n > shown )); then new_events $from | tail -n +$(( shown + 1 )) | sed 's/^/    /'; shown=$n; fi
    has_event $from $kind "$text" && return 0
    sleep 2
  done
  return 1
}

need_file() {
  [[ -n ${1:-} ]] || die "needs FILE (a scratch file in a read-write mount)"
}

cmd_a() {
  need_file "${1:-}" || return 1
  online || die "start A with the network on"
  ensure_watch; local m=$(mark)
  cmd_edit "$1"
  say ">>> turn Wi-Fi off now (and unplug Ethernet), within 30 s"
  wait_net off
  say "offline. Look at the app: no-network banner, and this domain 'waiting for the network'."
  say "waiting for the debounce to notice (event snapshot.waiting)..."
  wait_for $m snapshot.waiting 90 || say "no snapshot.waiting within 90 s"
  local left=60
  while (( left > 0 )); do printf '\rt191: stay offline %2d s ' $left; sleep 5; left=$(( left - 5 )); done; print
  say ">>> turn Wi-Fi back on now"
  wait_net on
  say "online. The app notes should clear; the commit is due ~60 s after the network came back."
  if wait_for $m snapshot.completed 180; then
    say "A PASS: waited offline, committed after the network returned"
  else
    say "A FAIL: no snapshot.completed within 3 min of the network returning"
  fi
}

cmd_b() {
  setopt local_traps
  need_file "${1:-}" || return 1
  trap 'print; say "interrupted: removing the block"; cmd_unblock; return 130' INT
  online || die "B needs the network on"
  ensure_watch
  cmd_block || return 1
  say "if 'block' warned about an open connection, ^C now, wait 2 min and run 'b' again"
  sleep 5
  local m=$(mark) t0=$EPOCHSECONDS
  cmd_edit "$1"
  say "expect upload.state slow 2-3.5 min after the commit starts (the app: 'In-progress upload now very slow...')"
  if ! wait_for $m upload.state 600 '("state":"|state=)slow'; then
    has_event $m snapshot.completed && say "B FAIL: the commit went through despite the block" ||
      say "B FAIL: no upload.state slow within 10 min"
    cmd_unblock; return 1
  fi
  say "slow at +$(( EPOCHSECONDS - t0 )) s. Expect the attempt to end as failed ~4 min later"
  if ! wait_for $m snapshot.failed 600; then
    say "B FAIL: the slow attempt did not end within 10 min"; cmd_unblock; return 1
  fi
  say "failed at +$(( EPOCHSECONDS - t0 )) s"
  new_events $m | grep -q 'upload made no progress' && say "  (ended by the progress watch)" ||
    say "  NOTE: it failed on its own, not through the progress watch"
  wait_for $m upload.state 30 '("state":"|state=)failing' &&
    say "the app should say 'Failed. Re-trying every 30 minutes...'" || say "NOTE: no upload.state failing"
  say "waiting for the retry (4 min after the failure; up to 2 min later if a rebase holds the slot)..."
  local before=$(new_events $m | grep -c 'snapshot.started' || true)
  local t1=$EPOCHSECONDS
  while (( EPOCHSECONDS - t1 < 480 )); do
    (( $(new_events $m | grep -c 'snapshot.started' || true) > before )) && break
    sleep 5
  done
  if (( $(new_events $m | grep -c 'snapshot.started' || true) > before )); then
    say "B PASS: retry started $(( EPOCHSECONDS - t1 )) s after the failure. Next: 'c' (still blocked)."
  else
    say "B FAIL: no retry within 8 min of the failure"; cmd_unblock; return 1
  fi
}

cmd_c() {
  setopt local_traps
  trap 'print; say "interrupted: removing the block"; cmd_unblock; return 130' INT
  ensure_watch
  grep -qF "$MARK" /etc/hosts || die "C follows B: the upload host must still be blocked"
  local m=$(mark)
  say ">>> in the app, click 'Stop trying for now?' on the domain's row"
  wait_for $m upload.state 600 '("state":"|state=)stopped' || { say "C FAIL: no upload.state stopped within 10 min"; cmd_unblock; return 1 }
  say "stopped: the row should say 'Not uploading' with 'Try again now'. Checking nothing is tried for 60 s..."
  local m2=$(mark); sleep 60
  has_event $m2 snapshot.started && say "C FAIL: a commit started while stopped" || say "nothing tried while stopped"
  cmd_unblock
  m=$(mark)
  say ">>> click 'Try again now'"
  if wait_for $m snapshot.completed 300; then say "C PASS: committed after Try again now"
  else say "C FAIL: no snapshot.completed within 5 min of the click"; fi
}

# d_pick PATH: PATH if it is a dataless file, or the first dataless regular
# file directly inside directory PATH (not recursive: no walks of the mount).
d_pick() {
  local p=$1 f
  if [[ -f $p ]]; then print -r -- "$p"; return; fi
  [[ -d $p ]] || return 1
  for f in "$p"/*(N.); do
    [[ $(ls -lO "$f" | awk '{print $5}') == *dataless* ]] && { print -r -- "$f"; return }
  done
  return 1
}

timed_read() {
  local f=$1 t0 rc=0 err
  t0=$EPOCHREALTIME
  err=$(head -c 1048576 "$f" 2>&1 > /dev/null) || rc=$?
  printf 't191: read of the first 1 MiB: exit=%d in %.2f s %s\n' $rc $(( EPOCHREALTIME - t0 )) "$err"
  return $rc
}

cmd_d() {
  local p=${1:-}
  [[ -n $p ]] || die "d needs a file or folder in a mount, with a file that was never downloaded (cloud icon in Finder)"
  local f; f=$(d_pick "$p") || die "no dataless file at $p (in a folder: none directly inside it)"
  [[ $(ls -lO "$f" | awk '{print $5}') == *dataless* ]] || say "note: $f is already downloaded; the read won't need the network"
  say "using $f"
  online || die "start D with the network on"
  say ">>> turn Wi-Fi off now"
  wait_net off
  sleep 3   # let the writer see the change (NWPathMonitor)
  local rc=0; timed_read "$f" || rc=$?
  (( rc )) && say "offline read failed (expected); it should have taken well under a second" ||
    say "D FAIL? the offline read succeeded: was the file already local?"
  say ">>> turn Wi-Fi back on now"
  wait_net on
  sleep 5
  if timed_read "$f"; then say "D PASS if the offline read failed fast and this one worked"
  else say "D FAIL: the read still fails online"; fi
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
    a)           cmd_a "$@" ;;
    b)           cmd_b "$@" ;;
    c)           cmd_c ;;
    d)           cmd_d "$@" ;;
    ""|-h|help|--help) usage ;;
    *) usage; return 2 ;;
  esac
}

main "$@"
