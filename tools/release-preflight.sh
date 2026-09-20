#!/bin/bash
# Fail fast, with a plain message, if the release prerequisites are missing
# (prompts/013 item 1) instead of a deep codesign/notarytool error minutes in.
#
#   SIGN=devid|dev  NOTARIZE=1|0  NOTARY_PROFILE=<notarytool keychain profile>
set -u
SIGN=${SIGN:-devid}; NOTARIZE=${NOTARIZE:-1}; NOTARY_PROFILE=${NOTARY_PROFILE:-kopiabrowser-notary}
fail=0
bad() { echo "release preflight: $*" >&2; fail=1; }

if [ "$SIGN" = devid ]; then
	if ! security find-identity -v -p codesigning | grep -q "Developer ID Application"; then
		bad "no 'Developer ID Application' certificate in the keychain."
		echo "  Create one (Xcode > Settings > Accounts > Manage Certificates > + > Developer ID" >&2
		echo "  Application; needs the Account Holder role), then check:" >&2
		echo "    security find-identity -v -p codesigning" >&2
	fi
	# Provisioning profiles for the three bundle IDs are created by Xcode during
	# export (-allowProvisioningUpdates, method developer-id); if that fails the
	# App IDs need App Groups + Keychain Sharing at developer.apple.com.
fi

if [ "$NOTARIZE" = 1 ]; then
	if ! xcrun notarytool history --keychain-profile "$NOTARY_PROFILE" >/dev/null 2>&1; then
		bad "notarytool keychain profile '$NOTARY_PROFILE' is missing or rejected."
		echo "  Create it once (you enter the app-specific password):" >&2
		echo "    xcrun notarytool store-credentials $NOTARY_PROFILE --apple-id <id> --team-id L3UL39T9CD --password <app-specific-password>" >&2
	fi
fi

if [ $fail -ne 0 ]; then
	echo "" >&2
	echo "For a local, NON-distributable build on this Mac: make release SIGN=dev" >&2
	exit 1
fi
