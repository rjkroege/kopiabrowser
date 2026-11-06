#!/bin/bash
# Download benchmark through a mounted r/w subdomain on the guest, against the
# race124 gofakes3 repo (prompts/124: is the KopiaWriter read path slower than
# the in-process one, and do separate downloads run side by side?).
#
#   tools/vm/readbench.sh prep [N] [MB]   replace media/bench with N fresh random files of
#                                         MB each (default 4 x 256), snapshot, poll, wait
#   tools/vm/readbench.sh run             evict and read them all in parallel; prints MB/s
#   tools/vm/readbench.sh cold [N] [MB]   prep, then run: one uncached measurement
#
# Only a run right after prep is cold: a re-read is served from the kopia
# content cache in whichever process holds the session.
#   tools/vm/readbench.sh who             which process serves reads (writer or Provider),
#                                         with scheduler priorities
#
# WRITER=off: keep the KopiaWriter unregistered (reads run in the Provider,
# mounts read-only), for an in-process baseline. Without it, prep's app
# launch registers the writer again.
#
# Needs tools/vm/race124.sh setup. Run `race124.sh slow none` first to measure
# our own overhead (CPU and disk bound) rather than the shaped link.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

S3CFG=$GUEST_TESTREPO/s3/config
GKOPIA="KOPIA_PASSWORD=test-password KOPIA_CHECK_FOR_UPDATES=false KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false \$HOME/Deploy/bin/kopia --config-file=$S3CFG"
MNT="\$HOME/Library/CloudStorage/KopiaBrowser-R124-media/bench"

icloud_guard

prep() {
  local n=$1 mb=$2 tag
  tag=$(date +%H%M%S)
  guest "mkdir -p $GUEST_TESTREPO/source/media/bench && cd $GUEST_TESTREPO/source/media/bench && rm -f f*.bin
    for i in \$(seq $n); do dd if=/dev/urandom of=f$tag-\$i.bin bs=1m count=$mb 2>/dev/null; done"
  guest "$GKOPIA snapshot create $GUEST_TESTREPO/source --no-progress >/dev/null"
  # Polling runs every 15 min in the Provider; --poll-now asks for it now.
  # Every app launch re-registers the writer unless told otherwise.
  local off=
  [ "${WRITER:-on}" = off ] && off=--writer-unregister
  guest "$GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now $off"
  for i in $(seq 60); do
    if guest "[ \$(perl -e 'alarm 10; exec @ARGV' ls $MNT 2>/dev/null | grep -c '^f$tag-.*\.bin\$') -ge $n ]"; then
      echo "prep: $n x $mb MB (f$tag-*) mounted after $((i * 5)) s"; return
    fi
    sleep 5
  done
  die "FAIL: $MNT doesn't show f$tag-* after 300 s"
}

run() {
  mkdir -p build/vm
  xcrun swiftc -O -o build/vm/readbench tools/vm/readbench/main.swift
  rsync -a build/vm/readbench "$SSH_HOST:Deploy/bin/readbench"
  guest "cd $MNT && \$HOME/Deploy/bin/readbench \$(ls f*.bin)"
}

case "${1:-}" in
prep)
  prep "${2:-4}" "${3:-256}"
  ;;
run)
  run
  ;;
cold)
  prep "${2:-4}" "${3:-256}"
  run
  ;;
who)
  guest "ps -o pid,pri,nice,%cpu,comm -p \$(pgrep -d, -f 'Provider.appex/Contents/MacOS/Provider|MacOS/KopiaWriter') | cut -c1-120
    launchctl print gui/\$(id -u)/org.liqui.kopiabrowser.writer 2>/dev/null | grep -E 'spawn type|jetsam thread limit|jetsamproperties category' | sort -u"
  ;;
*)
  sed -n '2,15p' "$0"
  exit 2
  ;;
esac
