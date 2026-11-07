#!/bin/bash
# Deploy the host-built KopiaBrowser.app and the host's kopia CLI to the VM
# guest (prompts/123 Tasks 4 and 5). Builds first (build.sh) unless
# NOBUILD=1. The guest never builds.
#
#   tools/vm/deploy.sh            build on the host, then deploy
#   NOBUILD=1 tools/vm/deploy.sh  deploy the existing build/vm app
set -euo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard

if [ "${NOBUILD:-0}" != 1 ]; then
  bash tools/vm/build.sh
fi
[ -d "$LOCAL_APP" ] || die "no $LOCAL_APP; run tools/vm/build.sh (make vm-build) first"
REV=$(app_revision "$LOCAL_APP")

echo "== check the guest is in the build's provisioning profiles =="
# keychain-access-groups is a restricted entitlement, so the Development
# profile is device-locked. An unregistered guest fails late and cryptically
# (`open` reports "Launchd job spawn failed"; only the guest's amfid log says
# "No matching profile found"). kopiaserver hit this 2026-09-23. Register the
# Provisioning UDID, not the Hardware UUID (fskit-vm-debugging skill).
GUEST_UDID="$(ssh "$SSH_HOST" "system_profiler SPHardwareDataType" | awk -F': ' '/Provisioning UDID/ {print $2}')"
[ -n "$GUEST_UDID" ] || die "could not read the guest's Provisioning UDID"
for p in "$LOCAL_APP/Contents/embedded.provisionprofile" \
  "$LOCAL_APP/Contents/PlugIns/Provider.appex/Contents/embedded.provisionprofile"; do
  XML="$(security cms -D -i "$p" 2>/dev/null)" || die "can't decode $p"
  [ "$(echo "$XML" | plutil -extract ProvisionsAllDevices raw -o - - 2>/dev/null)" = true ] && continue
  echo "$XML" | plutil -extract ProvisionedDevices json -o - - | grep -q "\"$GUEST_UDID\"" || {
    echo "Guest $SSH_HOST (Provisioning UDID $GUEST_UDID) is not in $p." >&2
    echo "Register that UDID as a Mac device at developer.apple.com/account/resources/devices," >&2
    echo "delete the cached profiles in ~/Library/Developer/Xcode/UserData/Provisioning Profiles/," >&2
    echo "rebuild (make vm-build) and deploy again." >&2
    exit 1
  }
done
echo "guest UDID $GUEST_UDID is provisioned"

echo "== stop the guest's KopiaWriter (prompts/124) =="
# It's a process of the old build. Stopping it here flushes its pending
# edits while the old build is still in place. This alone isn't enough: a
# connected Provider gets it relaunched at once, on the old files
# (prompts/130), so it is stopped again after the rsync.
guest "$GUEST_STOP_WRITER"

echo "== quit KopiaBrowser on the guest =="
# Quitting the UI doesn't stop a Provider serving a domain, and rsync below
# replaces its binary: on the guest that costs at most a stream reset of a
# throwaway test domain. Say so rather than hide it.
guest "$GUEST_QUIT_APP; sleep 1
  if pgrep -f 'KopiaBrowser\.app/Contents/PlugIns/Provider\.appex' >/dev/null; then
    echo 'note: a guest Provider is running; replacing it may stream-reset the guest test domain'
  fi; true"

echo "== rsync $LOCAL_APP -> $SSH_HOST:$DEPLOY_DIR/ =="
guest "mkdir -p $DEPLOY_DIR/bin"
rsync -a --delete "$LOCAL_APP" "$SSH_HOST:Deploy/"
# Guest clock. Any writer that starts after this runs the new files.
DEPLOYED_AT=$(guest "date +%s")

echo "== set the bundle's mtime an hour back =="
# LaunchServices re-registers an app on launch until ~5 minutes after its
# bundle directory's mtime, and each re-registration has PlugInKit uninstall
# the extension (kopiaserver prompts/102). rsync keeps the build's fresh
# mtime. The directory mtime isn't part of the signature.
guest "touch -t \$(date -v-1H +%Y%m%d%H%M) $DEPLOY_DIR/$APP_NAME && xattr -cr $DEPLOY_DIR/$APP_NAME"

echo "== register it, unregister every other KopiaBrowser.app on the guest =="
# runbook §7 / feedback_launchservices_stale_appex_registration: a competing
# registration can keep serving an old Provider.
guest "LSR=$LSREGISTER; mine=\$HOME/Deploy/$APP_NAME
  \$LSR -dump 2>/dev/null | sed -n 's/^path: *\\(.*KopiaBrowser\\.app\\) (0x[0-9a-f]*)\$/\\1/p' | sort -u |
  while read -r p; do
    [ \"\$p\" = \"\$mine\" ] && continue
    echo \"unregistering \$p\"; \$LSR -u \"\$p\"
  done
  \$LSR -f -R -trusted \"\$mine\""

echo "== stop the guest's KopiaWriter again (prompts/130) =="
# A writer relaunched between the first stop and the rsync maps the old
# files and would keep running them. Stop it now that the new build is in
# place and registered; the next one launchd starts is the new build.
guest "$GUEST_STOP_WRITER"

echo "== kopia CLI -> $SSH_HOST:$DEPLOY_DIR/bin/kopia =="
rsync -a "$HOST_KOPIA" "$SSH_HOST:Deploy/bin/kopia"
KV=$("$HOST_KOPIA" --version | head -1)
guest "echo $(printf '%q' "$KV") >$DEPLOY_DIR/bin/kopia.version"
echo "kopia $KV"

echo "== result =="
GUEST_REV=$(guest "/usr/libexec/PlistBuddy -c 'Print :KopiaGitRevision' $DEPLOY_DIR/$APP_NAME/Contents/Info.plist")
echo "guest revision: $GUEST_REV (host build: $REV)"
[ "$GUEST_REV" = "$REV" ] || die "FAIL: guest revision doesn't match the host build"
sleep 2
guest "pluginkit -m -v -A -i $PROVIDER_ID"
# A connected Provider has likely relaunched the writer by now. If so, it
# must have started after the rsync, map the deployed files and carry the
# build's Go revision (build.sh stamps it). If none runs, the next start
# loads the deployed files.
writer_check --since "$DEPLOYED_AT" --go-rev "$REV" ||
  die "FAIL: the guest's KopiaWriter isn't the deployed build (see above)"
