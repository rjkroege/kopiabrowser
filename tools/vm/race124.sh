#!/bin/bash
# prompts/124 action A2: live test of overlapping commits from several r/w
# subdomains of one kTLD, on the guest, against a repo stored on the slow
# storage server (prompts/127: gofakes3 with -latency / -bandwidth.*).
#
#   tools/vm/race124.sh setup            fresh S3 repo on gofakes3 with one snapshot of
#                                        the fixture tree; the guest app attached to it with
#                                        one r/w subdomain per top-level directory
#   tools/vm/race124.sh slow [FLAGS…]    restart gofakes3 with shaping FLAGS
#                                        (default: $SLOW_DEFAULT); no FLAGS = unshaped
#   tools/vm/race124.sh mutate [ARGS…]   race124 mutate on the guest (e.g. -rounds 5 -gap 45s)
#   tools/vm/race124.sh analyze          race124 analyze on the guest (exit 1 on losses)
#   tools/vm/race124.sh status           server log tail, mounts, snapshot count
#
# Needs: make vm-deploy (app with the subpaths descriptor hook, kopia CLI) and
# make vm-make-repo (the fixture source tree). gofakes3 comes from the host's
# /usr/local/bin (127; built from ~/tools/_builds/gofakes3). gofakes3 has no
# runtime control endpoint: changing the shaping restarts it, which kopia's
# S3 client rides out with retries.
#
# Everything lives under $GUEST_TESTREPO/s3 (the Debug sandbox exception
# covers $GUEST_TESTREPO), so make vm-make-repo --fresh wipes it too.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

S3DIR=$GUEST_TESTREPO/s3
S3CFG=$S3DIR/config
ENDPOINT=127.0.0.1:9000
BUCKET=kb124
SOURCE="test@kopiabrowser:$GUEST_TESTREPO/source"
SUBS=docs,code,media,meta
PREFIX=R124
# Slow enough that one commit takes far longer than the debounce gap between
# subdomains, so commits overlap as a matter of course (124 A2 step 5).
SLOW_DEFAULT="-latency 400ms -latency.jitter 100ms -bandwidth.up 256Kbit -bandwidth.down 4Mbit -bandwidth.shared"
GKOPIA="KOPIA_PASSWORD=test-password KOPIA_CHECK_FOR_UPDATES=false KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false \$HOME/Deploy/bin/kopia --config-file=$S3CFG"

icloud_guard

start_server() {
  guest "pkill -x gofakes3 || true; sleep 1; mkdir -p $S3DIR/data
    nohup \$HOME/Deploy/bin/gofakes3 -backend fs -fs.path $S3DIR/data -fs.create -initialbucket $BUCKET \
      -host $ENDPOINT $* >>$S3DIR/server.log 2>&1 </dev/null &
    sleep 1; pgrep -x gofakes3 >/dev/null || { tail -5 $S3DIR/server.log; exit 1; }
    echo \"gofakes3 running: $*\""
}

push_bins() {
  rsync -a /usr/local/bin/gofakes3 "$SSH_HOST:Deploy/bin/gofakes3"
  (cd gokopiafp && GOOS=darwin GOARCH=arm64 go build -o ../build/vm/race124 ./cmd/race124)
  rsync -a build/vm/race124 "$SSH_HOST:Deploy/bin/race124"
}

case "${1:-}" in
setup)
  guest "[ -d $GUEST_TESTREPO/source ]" || die "no fixture tree on the guest; run make vm-make-repo first"
  push_bins

  echo "== reset the guest app's domains and repository record =="
  guest "$GUEST_QUIT_APP; open -n $DEPLOY_DIR/$APP_NAME --args --reset-domains --reset-repository; sleep 5; $GUEST_QUIT_APP"

  echo "== fresh S3 repo on gofakes3 (unshaped while it's built) =="
  guest "pkill -x gofakes3 || true; rm -rf $S3DIR; mkdir -p $S3DIR"
  start_server
  guest "$GKOPIA repository create s3 --bucket=$BUCKET --endpoint=$ENDPOINT --disable-tls \
      --access-key=test --secret-access-key=test --region=us-east-1 \
      --override-username=test --override-hostname=kopiabrowser --cache-directory=$S3DIR/cache"
  # Keep every snapshot, so the analyzer sees the whole history.
  guest "$GKOPIA policy set $GUEST_TESTREPO/source --keep-latest=10000"
  guest "$GKOPIA snapshot create $GUEST_TESTREPO/source --no-progress && $GKOPIA snapshot list $GUEST_TESTREPO/source"

  echo "== attach the app, one r/w subdomain per directory: $SUBS =="
  SUBS_JSON=$(printf '"%s",' ${SUBS//,/ }); SUBS_JSON="[${SUBS_JSON%,}]"
  guest "cat >$S3DIR/descriptor.json <<EOF
{\"configPath\": \"$S3CFG\", \"source\": \"$SOURCE\", \"password\": \"test-password\",
 \"name\": \"$PREFIX\", \"subpaths\": $SUBS_JSON}
EOF
    open -n $DEPLOY_DIR/$APP_NAME --args --import-descriptor $S3DIR/descriptor.json"

  echo "== wait for the mounts =="
  for sub in ${SUBS//,/ }; do
    MNT="\$HOME/Library/CloudStorage/KopiaBrowser-$PREFIX-$sub"
    ok=
    for i in $(seq 30); do
      if guest "perl -e 'alarm 10; exec @ARGV' ls $MNT" >/dev/null 2>&1; then ok=1; break; fi
      sleep 2
    done
    [ -n "$ok" ] || die "FAIL: $MNT didn't appear within 60s"
    guest "echo \"mounted: $MNT: \$(perl -e 'alarm 10; exec @ARGV' ls $MNT | tr '\n' ' ')\""
  done
  ;;
slow)
  shift
  if [ $# -eq 0 ]; then set -- $SLOW_DEFAULT; fi
  [ "$*" = none ] && set --
  start_server "$@"
  ;;
mutate)
  shift
  guest "\$HOME/Deploy/bin/race124 mutate -prefix $PREFIX -subs $SUBS -log $S3DIR/race124.log $*"
  ;;
analyze)
  shift
  guest "\$HOME/Deploy/bin/race124 analyze -config $S3CFG -source '$SOURCE' -prefix $PREFIX -subs $SUBS \
    -log $S3DIR/race124.log -mounts \$HOME/Library/CloudStorage $*"
  ;;
status)
  guest "pgrep -lf gofakes3 || echo 'gofakes3 not running'; tail -3 $S3DIR/server.log 2>/dev/null
    ls -d \$HOME/Library/CloudStorage/KopiaBrowser-$PREFIX-* 2>/dev/null
    $GKOPIA snapshot list $GUEST_TESTREPO/source 2>/dev/null | tail -5"
  ;;
*)
  sed -n '2,20p' "$0"
  exit 2
  ;;
esac
