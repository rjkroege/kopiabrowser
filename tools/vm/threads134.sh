#!/bin/bash
# prompts/134: peak KopiaWriter thread count with every r/w subdomain busy.
# Downloads N files in each of the four R124 subdomains at once (readbench,
# one process per subdomain) while race124 mutate commits in all four, and
# samples the writer's thread count (ps -M) every 0.5 s.
#
#   tools/vm/threads134.sh prep [N] [MB]   N fresh random files of MB each in every
#                                          subdomain's bench/ (default 8 x 32), snapshot, poll
#   tools/vm/threads134.sh run [ROUNDS]    evict + read them all, with mutate rounds (default 3)
#
# Needs tools/vm/race124.sh setup (unshaped: race124.sh slow none).
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

S3CFG=$GUEST_TESTREPO/s3/config
GKOPIA="KOPIA_PASSWORD=test-password KOPIA_CHECK_FOR_UPDATES=false KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false \$HOME/Deploy/bin/kopia --config-file=$S3CFG"
SUBS="docs code media meta"
CS="\$HOME/Library/CloudStorage"

icloud_guard

prep() {
  local n=$1 mb=$2 tag sub
  tag=$(date +%H%M%S)
  for sub in $SUBS; do
    guest "mkdir -p $GUEST_TESTREPO/source/$sub/bench && cd $GUEST_TESTREPO/source/$sub/bench && rm -f f*.bin
      for i in \$(seq $n); do dd if=/dev/urandom of=f$tag-\$i.bin bs=1m count=$mb 2>/dev/null; done"
  done
  guest "$GKOPIA snapshot create $GUEST_TESTREPO/source --no-progress >/dev/null"
  guest "$GUEST_QUIT_APP; sleep 1; open -n $DEPLOY_DIR/$APP_NAME --args --poll-now"
  for sub in $SUBS; do
    local mnt="$CS/KopiaBrowser-R124-$sub/bench" ok=
    for i in $(seq 60); do
      if guest "[ \$(perl -e 'alarm 10; exec @ARGV' ls $mnt 2>/dev/null | grep -c '^f$tag-.*\.bin\$') -ge $n ]"; then ok=1; break; fi
      sleep 5
    done
    [ -n "$ok" ] || die "FAIL: $mnt doesn't show f$tag-* after 300 s"
    echo "prep: $sub: $n x $mb MB (f$tag-*)"
  done
}

run() {
  local rounds=$1
  mkdir -p build/vm
  xcrun swiftc -O -o build/vm/readbench tools/vm/readbench/main.swift
  rsync -a build/vm/readbench "$SSH_HOST:Deploy/bin/readbench"
  guest "set -u
    W=\$(pgrep -f MacOS/KopiaWriter) || { echo 'no KopiaWriter'; exit 1; }
    echo \"writer pid \$W, threads at rest \$(ps -M -p \$W | tail -n +2 | wc -l | tr -d ' ')\"
    S=\$(mktemp); (while kill -0 \$W 2>/dev/null; do echo \$(date +%s) \$(ps -M -p \$W | tail -n +2 | wc -l); sleep 0.5; done) >\$S &
    SAMPLER=\$!
    \$HOME/Deploy/bin/race124 mutate -prefix R124 -subs docs,code,media,meta -rounds $rounds -gap 10s -log $GUEST_TESTREPO/s3/race124.log >/tmp/mutate134.log 2>&1 &
    MUT=\$!
    for sub in $SUBS; do (cd $CS/KopiaBrowser-R124-\$sub/bench && \$HOME/Deploy/bin/readbench \$(ls f*.bin) | tail -1 | sed \"s/^/\$sub: /\") & done
    wait \$(jobs -p | grep -v -e \$SAMPLER -e \$MUT) 2>/dev/null || true
    wait \$MUT; echo \"mutate exit \$?: \$(tail -1 /tmp/mutate134.log)\"
    sleep 2; kill \$SAMPLER 2>/dev/null
    W2=\$(pgrep -f MacOS/KopiaWriter || echo none)
    echo \"writer pid after: \$W2 (\$( [ \"\$W2\" = \"\$W\" ] && echo same || echo CHANGED))\"
    sort -k2 -n \$S | tail -1 | awk '{print \"peak threads\", \$2}'
    awk '{print \$2}' \$S | sort -n | uniq -c | sort -k2 -n | tail -6 | sed 's/^/  samples at /'
    cp \$S /tmp/threads134.samples"
}

case "${1:-}" in
prep) prep "${2:-8}" "${3:-32}" ;;
run) run "${2:-3}" ;;
*) sed -n '2,12p' "$0"; exit 2 ;;
esac
