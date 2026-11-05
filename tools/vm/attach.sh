#!/bin/bash
# Attach the guest's throwaway repo to the deployed app and mount the
# "KopiaTest" domain (prompts/123 Task 6), through the --add-test-domain
# scripting hook. This writes the repository record into the GUEST's
# Keychain only; icloud_guard makes sure that record can't sync anywhere.
#
#   tools/vm/attach.sh          attach (keeps an existing KopiaTest domain)
#   tools/vm/attach.sh --reset  first remove every guest domain and wipe the
#                               guest's repository record (--reset-domains
#                               --reset-repository), then attach
#
# NEVER run --add-test-domain on the host: it replaces the one
# iCloud-synced repository record (prompts/075, runbook §8.1).
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard
guest "[ -f $GUEST_TESTREPO/.complete ]" || die "no test repo on the guest; run make vm-make-repo first"

# A scripting hook only runs in a fresh process (runbook §7): quit first,
# then `open -n`.
QUIT="$GUEST_QUIT_APP"

if [ "${1:-}" = --reset ]; then
  echo "== reset the guest's domains and repository record =="
  guest "$QUIT; open -n $DEPLOY_DIR/$APP_NAME --args --reset-domains --reset-repository; sleep 5; $QUIT"
fi

echo "== --add-test-domain on the guest =="
guest "$QUIT; open -n $DEPLOY_DIR/$APP_NAME --args --add-test-domain"

echo "== wait for the mount =="
# perl alarm: a dead domain makes ls of the CloudStorage dir hang (runbook §0).
MNT='$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest'
for i in $(seq 30); do
  if guest "perl -e 'alarm 10; exec @ARGV' ls $MNT/README.txt" >/dev/null 2>&1; then
    guest "echo \"mounted: $MNT\"; perl -e 'alarm 10; exec @ARGV' ls $MNT"
    exit 0
  fi
  sleep 2
done
echo "FAIL: $MNT didn't appear within 60s." >&2
echo "If fileproviderctl dump on the guest says user-disabled / FP -2011, enable the" >&2
echo "extension: make vm-enable-extension (or System Settings -> General -> Login" >&2
echo "Items & Extensions -> File Providers on the guest)." >&2
guest "fileproviderctl dump 2>/dev/null | grep -iE 'user-disabled|-2011|stream reset' | head -5" >&2 || true
exit 1
