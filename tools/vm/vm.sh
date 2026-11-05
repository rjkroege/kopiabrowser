#!/bin/bash
# Start, stop and restart the VM guest through utmctl (prompts/123 Task 2).
#
#   tools/vm/vm.sh start    start if stopped, wait for ssh, run health-check.sh
#   tools/vm/vm.sh stop     power off (utmctl stop --force; see lib.sh)
#   tools/vm/vm.sh restart  stop + start: an in-place reboot. The deployed
#                           app is kept; /tmp (the test repo) is not, so
#                           start rebuilds it and re-attaches the KopiaTest
#                           domain when the domain exists without its repo
#                           (NOFIXTURE=1 skips that).
#   tools/vm/vm.sh fixture  fresh test repo + re-attached KopiaTest domain
#   tools/vm/vm.sh ssh      interactive shell on the guest
#   tools/vm/vm.sh run CMD  run CMD on the guest after the iCloud check
#
# There is one guest, rebooted in place. Clone-based revert doesn't work
# (kopiaserver, 2026-09-06): `utmctl clone` doesn't keep the Provisioning
# UDID the provisioning profile is checked against.
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

# fixture: a fresh test repo and a KopiaTest domain attached to it. The
# fixture is deterministic but its snapshot IDs aren't, so the old domain is
# removed rather than pointed at the new repo.
fixture() {
  bash tools/vm/make-repo.sh --fresh
  bash tools/vm/attach.sh --reset
}

start() {
  if [ "$("$UTMCTL" status "$VM_NAME" 2>/dev/null)" != started ]; then
    echo "== start $VM_NAME =="
    "$UTMCTL" start "$VM_NAME"
    utmctl_wait_status "$VM_NAME" started 30 || die "utmctl: $VM_NAME didn't reach 'started'"
  fi
  echo "== wait for ssh to $SSH_HOST =="
  ssh_wait_reachable 180 || die "$SSH_HOST not reachable after 180s"
  if [ "${NOFIXTURE:-0}" != 1 ] &&
    guest "[ -d \$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest ] && [ ! -f $GUEST_TESTREPO/.complete ]"; then
    echo "== the guest's KopiaTest domain lost its test repo (/tmp cleared at boot): rebuild + re-attach =="
    fixture
  fi
  bash tools/vm/health-check.sh
}

case "${1:-}" in
start) start ;;
stop)
  echo "== stop $VM_NAME =="
  stop_if_running "$VM_NAME"
  echo "utmctl status: $("$UTMCTL" status "$VM_NAME")"
  ;;
restart)
  echo "== stop $VM_NAME =="
  stop_if_running "$VM_NAME"
  start
  ;;
fixture) fixture ;;
ssh) exec ssh "$SSH_HOST" ;;
run)
  shift
  [ $# -gt 0 ] || die "usage: $0 run <command>"
  icloud_guard >/dev/null
  guest "$*"
  ;;
*) die "usage: $0 start|stop|restart|fixture|ssh|run <command>" ;;
esac
