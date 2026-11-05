#!/bin/bash
# Run the deployed kopia CLI on the guest against the throwaway test repo
# (prompts/123 Task 6). The arguments go to kopia unchanged, quoted for the
# guest shell; the config file and password are the P0 fixture's
# (tools/mkrepo.sh), so this can never reach the production repository.
#
#   tools/vm/vkopia.sh snapshot list --all
#   tools/vm/vkopia.sh snapshot delete <manifest-id> --delete
#   tools/vm/vkopia.sh maintenance run --full --safety=none
#
# The guest's /tmp is cleared on reboot; make-repo.sh rebuilds the repo.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

[ $# -gt 0 ] || die "usage: $0 <kopia args...>"
icloud_guard >/dev/null
ARGS=$(printf '%q ' "$@")
ssh -o BatchMode=yes "$SSH_HOST" "
  [ -f $GUEST_TESTREPO/.complete ] || { echo 'vkopia: no test repo on the guest; run make vm-make-repo' >&2; exit 1; }
  KOPIA_PASSWORD=test-password KOPIA_LOG_DIR=$GUEST_TESTREPO/logs KOPIA_CHECK_FOR_UPDATES=false \
    $DEPLOY_DIR/bin/kopia --config-file=$GUEST_TESTREPO/config $ARGS"
