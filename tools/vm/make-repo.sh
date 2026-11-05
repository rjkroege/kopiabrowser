#!/bin/bash
# Build the P0 throwaway repository and fixture on the guest (prompts/123
# Task 6): tools/mkrepo.sh run there with the deployed kopia CLI
# (KOPIA_BIN), at the same /tmp/kopiabrowser-testrepo path the Debug
# build's sandbox exception and --add-test-domain expect.
#
#   tools/vm/make-repo.sh          idempotent: keeps a complete repo
#   tools/vm/make-repo.sh --fresh  remove it first (any attached domain
#                                  should be removed first: make vm-attach --reset)
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard
guest "[ -x $DEPLOY_DIR/bin/kopia ]" || die "no kopia CLI on the guest; run make vm-deploy first"
if [ "${1:-}" = --fresh ]; then
  guest "rm -rf $GUEST_TESTREPO && echo 'removed $GUEST_TESTREPO'"
fi
rsync -a tools/mkrepo.sh "$SSH_HOST:Deploy/bin/mkrepo.sh"
# Over ssh the guest's login keychain is locked, so kopia's default of saving
# the password there fails ("error saving password in OS keyring: exit status
# 36"). Every caller passes KOPIA_PASSWORD anyway.
guest "KOPIA_BIN=\$HOME/Deploy/bin/kopia KOPIA_PERSIST_CREDENTIALS_ON_CONNECT=false bash $DEPLOY_DIR/bin/mkrepo.sh"
