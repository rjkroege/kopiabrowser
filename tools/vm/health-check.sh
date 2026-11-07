#!/bin/bash
# Guest health check (prompts/123 Task 2). Prints one VERDICT line.
#
# Exit status: 0 healthy; 1 unhealthy (the reason is in the VERDICT);
# 3 unreachable; 4 signed in to iCloud (or that can't be ruled out).
#
# Checks, in order: utmctl status, ssh, the iCloud rule, the deployed app's
# KopiaGitRevision against the host's build/vm build, that a running
# KopiaWriter maps the deployed files and Go revision, the Provider's
# PlugInKit registration, and, if the guest has a KopiaTest domain, that it
# serves a file (which also shows the extension is enabled).
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

echo "utmctl status($VM_NAME): $("$UTMCTL" status "$VM_NAME" 2>&1)"

if ! ssh -o BatchMode=yes -o ConnectTimeout=5 "$SSH_HOST" true 2>/dev/null; then
  echo "VERDICT: unreachable -- make vm-start (or make vm-restart)"
  exit 3
fi
echo "guest: $(guest 'echo "$(scutil --get LocalHostName) macOS $(sw_vers -productVersion) ($(sw_vers -buildVersion)), up since $(date -r $(sysctl -n kern.boottime | sed -n "s/{ sec = \([0-9]*\).*/\1/p") "+%F %T")"')"

if ! ssh -o BatchMode=yes "$SSH_HOST" bash -s <tools/vm/guest-icloud-check.sh; then
  echo "VERDICT: icloud -- the guest must not be signed in to iCloud; nothing may run on it until it is signed out"
  exit 4
fi

PROBLEMS=()

GUEST_REV=$(guest "/usr/libexec/PlistBuddy -c 'Print :KopiaGitRevision' $DEPLOY_DIR/$APP_NAME/Contents/Info.plist 2>/dev/null")
HOST_REV=$(app_revision "$LOCAL_APP")
echo "deployed revision: ${GUEST_REV:-<none>}; host build/vm: ${HOST_REV:-<none>}; host HEAD: $(git describe --always --dirty --abbrev=12)"
if [ -z "$GUEST_REV" ]; then
  PROBLEMS+=("no app deployed (make vm-deploy)")
elif [ -n "$HOST_REV" ] && [ "$GUEST_REV" != "$HOST_REV" ]; then
  PROBLEMS+=("deployed revision $GUEST_REV != host build $HOST_REV (make vm-deploy)")
fi
if [ -n "$GUEST_REV" ] && ! writer_check --go-rev "$GUEST_REV"; then
  PROBLEMS+=("KopiaWriter isn't running the deployed build (make vm-deploy stops it)")
fi
echo "kopia CLI:$(guest "cat $DEPLOY_DIR/bin/kopia.version 2>/dev/null || echo '<not deployed>'")"

REG=$(guest "pluginkit -m -v -A -i $PROVIDER_ID" 2>&1)
echo "registration: ${REG:-<not registered>}"
if ! echo "$REG" | grep -q '/Deploy/KopiaBrowser.app/Contents/PlugIns/Provider.appex'; then
  PROBLEMS+=("the Provider isn't registered from $DEPLOY_DIR (make vm-deploy)")
elif [ "$(echo "$REG" | grep -c 'Provider.appex')" -gt 1 ]; then
  PROBLEMS+=("more than one Provider registered (make vm-deploy unregisters the others)")
fi

REPO=no
guest "[ -f $GUEST_TESTREPO/.complete ]" && REPO=yes
echo "test repo: $([ $REPO = yes ] && echo present || echo '<none> (make vm-make-repo; /tmp is cleared on reboot)')"

if guest "[ -d \$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest ]"; then
  if [ $REPO = no ]; then
    # A file read can still succeed here: materialized content stays on the
    # guest after the repo behind it is gone (seen after a reboot).
    PROBLEMS+=("a KopiaTest domain exists but its test repo is gone (make vm-fixture rebuilds both)")
  elif guest "perl -e 'alarm 10; exec @ARGV' ls \$HOME/Library/CloudStorage/KopiaBrowser-KopiaTest/README.txt" >/dev/null 2>&1; then
    echo "KopiaTest domain: serving"
  else
    STATE=$(guest "fileproviderctl dump $PROVIDER_ID 2>/dev/null | grep -iE 'user-disabled|-2011' | head -2")
    if [ -n "$STATE" ]; then
      PROBLEMS+=("the File Provider extension is disabled (make vm-enable-extension): $STATE")
    else
      PROBLEMS+=("the KopiaTest domain doesn't list README.txt")
    fi
  fi
else
  echo "KopiaTest domain: <none> (make vm-attach)"
fi

if [ ${#PROBLEMS[@]} -gt 0 ]; then
  printf 'problem: %s\n' "${PROBLEMS[@]}"
  echo "VERDICT: unhealthy"
  exit 1
fi
echo "VERDICT: healthy"
