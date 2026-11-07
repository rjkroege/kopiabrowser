# Shared config and helpers for the VM test tooling (prompts/123).
# Adapted from ../kopiaserver/tools/vm/lib.sh; no code is shared across the
# two repos. See tools/vm/README.md and runbook.md §10 "VM-based testing".
#
# The guest is UTM VM "macOS" (macOS 27), reached by its mDNS name
# goldenmac.local. Both are overridable from the environment, e.g.
# `VM_NAME="macOS 2" SSH_HOST=macvm make vm-health`.
#
# Rules this tooling exists to keep (prompts/123):
#   - The guest is never signed in to iCloud (guest-icloud-check.sh runs
#     before anything touches the guest's app, Keychain or test repo).
#   - The guest never builds. The host builds into build/vm (build.sh), which
#     never replaces the host's live dist/export app and never runs quit-app.

UTMCTL="/Applications/UTM.app/Contents/MacOS/utmctl"
VM_NAME="${VM_NAME:-macOS}"
SSH_HOST="${SSH_HOST:-goldenmac.local}"

# Guest layout. DEPLOY_DIR is expanded by the guest shell.
DEPLOY_DIR='~/Deploy'
APP_NAME="KopiaBrowser.app"
APP_BUNDLE_ID="org.liqui.kopiabrowser"
PROVIDER_ID="org.liqui.kopiabrowser.provider"
# The P0 fixture path: the only filesystem repo the Debug build's sandbox
# exception (Provider.entitlements) and --add-test-domain accept.
GUEST_TESTREPO=/tmp/kopiabrowser-testrepo

# Host build output (build.sh). Debug: the only configuration whose
# RepositoryPolicy allows a filesystem repository.
VM_BUILD="build/vm"
LOCAL_APP="$VM_BUILD/Debug/$APP_NAME"
HOST_KOPIA=/usr/local/bin/kopia

LSREGISTER=/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister

die() {
  echo "$*" >&2
  exit 1
}

# utmctl_wait_status <vm-name> <wanted-status> [timeout-seconds, default 30]
utmctl_wait_status() {
  local vm="$1" want="$2" timeout="${3:-30}" i
  for ((i = 0; i < timeout; i++)); do
    [ "$("$UTMCTL" status "$vm" 2>/dev/null)" = "$want" ] && return 0
    sleep 1
  done
  return 1
}

# ssh_wait_reachable [timeout-seconds, default 120]: polls until $SSH_HOST
# accepts a key-based, non-interactive connection.
ssh_wait_reachable() {
  local timeout="${1:-120}" waited=0
  while [ "$waited" -lt "$timeout" ]; do
    if ssh -o BatchMode=yes -o ConnectTimeout=5 "$SSH_HOST" true 2>/dev/null; then
      return 0
    fi
    sleep 3
    waited=$((waited + 3))
  done
  return 1
}

# stop_if_running <vm-name>: powers the guest off (`utmctl stop --force`).
# Not `--request`: on this guest that only raises loginwindow's "Shut
# down?" alert, which waits for a click and doesn't count down (seen
# 2026-11-05). Confirming it over ssh needs sudo or the Automation grant.
# Powering off loses nothing that matters: a guest test domain at most gets
# a stream reset, and /tmp (the test repo) is cleared on boot anyway.
stop_if_running() {
  local vm="$1"
  [ "$("$UTMCTL" status "$vm" 2>/dev/null)" = "started" ] || return 0
  "$UTMCTL" stop "$vm" --force
  utmctl_wait_status "$vm" stopped 30
}

# GUEST_QUIT_APP: guest shell snippet that ends the KopiaBrowser UI app and
# waits for it to exit. SIGTERM, not `osascript ... to quit`: an Apple event
# from an ssh session needs the Automation grant and otherwise blocks on a
# consent dialog. Only the UI app; the Provider is never signalled (it
# exits or keeps serving on its own, as with quit-app on the host).
GUEST_QUIT_APP="pkill -TERM -f 'KopiaBrowser\\.app/Contents/MacOS/KopiaBrowser' 2>/dev/null
  for i in \$(seq 20); do pgrep -f 'KopiaBrowser\\.app/Contents/MacOS/KopiaBrowser' >/dev/null || break; sleep 0.5; done; true"

# GUEST_STOP_WRITER: guest shell snippet that stops KopiaWriter and waits
# for it to exit. SIGTERM closes its sessions, which flushes pending edits
# (launchd's ExitTimeOut is 120 s). A connected Provider makes launchd start
# it again on its next request, from whatever files are in place then. So
# wait for the signalled pids to exit, not for "no KopiaWriter": a
# relaunched one would keep that wait going for the full 120 s (seen
# 2026-11-07).
GUEST_STOP_WRITER="old=\$(pgrep -x KopiaWriter); [ -n \"\$old\" ] && kill -TERM \$old &&
  for i in \$(seq 120); do alive=; for p in \$old; do kill -0 \$p 2>/dev/null && alive=1; done; [ -z \"\$alive\" ] && break; sleep 1; done
  echo \"stopped KopiaWriter \${old:-<none running>}\"; true"

# writer_check [--since EPOCH] [--go-rev REV]: runs guest-writer-check.sh
# on the guest. Fails if the running KopiaWriter isn't the deployed build
# (prompts/130). EPOCH is on the guest's clock.
writer_check() {
  local here
  here="$(dirname "${BASH_SOURCE[0]}")"
  ssh -o BatchMode=yes "$SSH_HOST" bash -s -- "$@" <"$here/guest-writer-check.sh"
}

# icloud_guard: runs guest-icloud-check.sh on the guest. Exits the calling
# script when the guest is signed in to iCloud, or when that can't be read.
# Every script that touches the guest's app, Keychain or test repo calls
# this first.
icloud_guard() {
  local here
  here="$(dirname "${BASH_SOURCE[0]}")"
  ssh -o BatchMode=yes "$SSH_HOST" bash -s <"$here/guest-icloud-check.sh" ||
    die "STOP: the iCloud check failed on $SSH_HOST (see above). Nothing was run."
}

# guest <command>: runs <command> under bash on the guest. ssh joins its
# arguments into one remote command line, so pass a single string.
guest() {
  ssh -o BatchMode=yes "$SSH_HOST" "bash -c $(printf '%q' "$1")"
}

# app_revision <path-to-KopiaBrowser.app>: its KopiaGitRevision (host side).
app_revision() {
  # PlistBuddy reports a missing file on stdout, not stderr.
  [ -f "$1/Contents/Info.plist" ] || return 0
  /usr/libexec/PlistBuddy -c "Print :KopiaGitRevision" "$1/Contents/Info.plist" 2>/dev/null
}

# host_live_state: what the host's FileProvider side looks like right now.
# Printed before and after every host build so a change shows up (prompts/123
# acceptance: the host's live domains stay untouched).
host_live_state() {
  echo "processes:"
  pgrep -fl 'KopiaBrowser\.app/Contents/(MacOS/KopiaBrowser|PlugIns/Provider\.appex)' | sed 's/^/  /' || echo "  <none>"
  echo "pluginkit $PROVIDER_ID:"
  pluginkit -m -v -A -i "$PROVIDER_ID" 2>&1 | sed 's/^/  /'
}

# host_provider_paths: the elected/registered Provider.appex paths on the host.
host_provider_paths() {
  pluginkit -m -v -A -i "$PROVIDER_ID" 2>/dev/null | awk -F'\t' '{print $NF}' | sort -u
}
