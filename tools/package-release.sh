#!/bin/bash
# Package (and, for a distributable build, sign + notarize + staple) a built
# KopiaBrowser.app into dist/KopiaBrowser-<rev>.dmg (prompts/013 item 1).
#
#   tools/package-release.sh APP DMG SIGN NOTARIZE NOTARY_PROFILE
#
# SIGN=devid : the app is already Developer ID signed (xcodebuild -exportArchive).
#              Notarize + staple the app, build the dmg, sign it, notarize +
#              staple the dmg, then verify with spctl.
# SIGN=dev   : just build the dmg. NOT distributable: Apple Development signed,
#              not notarized; will be blocked by Gatekeeper on other Macs.
#
# DRY_RUN=1 prints the signing/notarization commands instead of running them.
set -eu
APP=$1; DMG=$2; SIGN=$3; NOTARIZE=$4; PROFILE=$5
DRY=${DRY_RUN:-0}

run() { if [ "$DRY" = 1 ]; then echo "+ $*"; else "$@"; fi; }

[ -d "$APP" ] || { echo "package-release: no app at $APP" >&2; exit 1; }
mkdir -p "$(dirname "$DMG")"

notarize() { # file
	if [ "$DRY" = 1 ]; then echo "+ xcrun notarytool submit $1 --keychain-profile $PROFILE --wait"; return; fi
	out=$(xcrun notarytool submit "$1" --keychain-profile "$PROFILE" --wait 2>&1) || { echo "$out" >&2; echo "package-release: notarization of $1 failed" >&2; exit 1; }
	echo "$out"
	echo "$out" | grep -q "status: Accepted" || { echo "package-release: notarization of $1 was not Accepted" >&2; exit 1; }
}

if [ "$SIGN" = devid ] && [ "$NOTARIZE" = 1 ]; then
	zip="$(dirname "$DMG")/KopiaBrowser-notarize.zip"
	run ditto -c -k --keepParent "$APP" "$zip"
	notarize "$zip"
	run xcrun stapler staple "$APP"
	rm -f "$zip"
fi

# The certificate that signed the app, by SHA-1. Its name isn't enough: a
# keychain can hold two Developer ID certificates with the same name, and
# codesign refuses to choose between them.
app_identity() {
	certs=$(mktemp -d)
	codesign -d --extract-certificates="$certs/cert" "$APP" 2>/dev/null || true
	[ ! -f "$certs/cert0" ] || openssl x509 -inform der -in "$certs/cert0" -noout -fingerprint -sha1 | sed 's/.*=//; s/://g'
	rm -f "$certs"/cert*; rmdir "$certs"
}
if [ "$SIGN" = devid ]; then
	IDENTITY=$(app_identity)
	[ -n "$IDENTITY" ] || { echo "package-release: can't read the certificate that signed $APP" >&2; exit 1; }
fi

stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT
cp -R "$APP" "$stage/"
ln -s /Applications "$stage/Applications"
rm -f "$DMG"
hdiutil create -volname "KopiaBrowser" -srcfolder "$stage" -ov -format UDZO "$DMG" >/dev/null
echo "package-release: built $DMG"

if [ "$SIGN" = devid ]; then
	run codesign --sign "$IDENTITY" --timestamp "$DMG"
	if [ "$NOTARIZE" = 1 ]; then
		notarize "$DMG"
		run xcrun stapler staple "$DMG"
		run spctl -a -t open --context context:primary-signature -v "$DMG"
		run spctl -a -vv "$APP"
		echo "package-release: expect 'accepted, source=Notarized Developer ID' from both spctl checks above"
	else
		echo "package-release: signed but NOT notarized; not distributable."
	fi
else
	echo "package-release: SIGN=dev — this dmg is NOT distributable (not Developer ID signed, not notarized)."
fi
