#!/bin/bash
# Is the KopiaBrowser File Provider extension enabled on the guest? If not,
# open the System Settings pane where it's enabled (prompts/123 Task 7).
#
# A first install, a new bundle ID or a signing/entitlement change starts it
# user-disabled (runbook §0): domains stay dead, fileproviderctl dump says
# user-disabled / FP -2011. pluginkit can't enable a File Provider.
#
# Not automated yet: flipping the toggle by UI scripting (kopiaserver's
# tools/vm/reenable-extension.sh does that for its FSKit module). This guest
# had the extension enabled throughout 123, so a toggle script would have
# shipped untested; port it the next time a guest shows "disabled", using
# tools/vm/ui-smoke.sh --dump-style reading of System Settings' window.
set -uo pipefail
cd "$(dirname "$0")/../.."
source tools/vm/lib.sh

icloud_guard >/dev/null || exit 1

STATE=$(guest "fileproviderctl dump $PROVIDER_ID 2>/dev/null | grep -iE 'user-disabled|-2011' | head -3")
if [ -z "$STATE" ]; then
  echo "VERDICT: enabled (fileproviderctl dump shows no user-disabled / -2011)"
  exit 0
fi
echo "$STATE"
guest "open 'x-apple.systempreferences:com.apple.ExtensionsPreferences'"
cat <<EOF
VERDICT: disabled. System Settings is open on the guest's screen: General ->
Login Items & Extensions -> Extensions -> File Providers (i) -> turn on
KopiaBrowser. It takes effect immediately; then run make vm-health.
EOF
exit 1
