#!/bin/bash
# Publish the notarized dmg that `make release` built as a GitHub Release
# (prompts/192).
#
#   tools/publish-release.sh NOTES.md        check everything, then publish
#   DRY_RUN=1 tools/publish-release.sh ...   check everything, publish nothing
#
# The tag is v<version>.<build number>, e.g. v1.0.3825. It is a lightweight
# tag, which `git describe` ignores, so the revision stamp in later builds
# stays a plain commit hash.
#
# Refuses unless: the tree is clean, HEAD is GitHub's main, the dmg for HEAD
# exists, the app inside carries HEAD's revision, and both the dmg and the app
# are notarized, stapled and accepted by Gatekeeper.
set -euo pipefail
cd "$(dirname "$0")/.."

REPO=rjkroege/kopiabrowser
NOTES=${1:-}
die() { echo "publish-release: $*" >&2; exit 1; }

[ -n "$NOTES" ] || die "usage: tools/publish-release.sh NOTES.md"
[ -s "$NOTES" ] || die "no release notes at $NOTES"
[ -z "$(git status --porcelain)" ] || die "the working tree has uncommitted changes"

HEAD=$(git rev-parse HEAD)
REV=$(git describe --always --dirty --abbrev=12)
DMG=releases/KopiaBrowser-$REV.dmg
[ -f "$DMG" ] || die "no $DMG: run 'make release' first"
REMOTE=$(gh api "repos/$REPO/commits/main" --jq .sha) || die "can't read GitHub's main"
[ "$REMOTE" = "$HEAD" ] || die "GitHub's main is ${REMOTE:0:12}, not HEAD ($REV): push first"

echo "publish-release: checking $DMG"
xcrun stapler validate -q "$DMG" || die "the dmg has no notarization ticket"
spctl -a -t open --context context:primary-signature "$DMG" || die "Gatekeeper rejects the dmg"

tmp=$(mktemp -d)
MNT=$tmp/mnt
cleanup() {
	[ ! -d "$MNT" ] || hdiutil detach -quiet "$MNT" 2>/dev/null || true
	rm -f "$tmp/notes.md" "$tmp"/*.dmg
	rmdir "$MNT" "$tmp" 2>/dev/null || true
}
trap cleanup EXIT
mkdir "$MNT"
hdiutil attach -quiet -readonly -nobrowse -noautoopen -mountpoint "$MNT" "$DMG"
APP=$MNT/KopiaBrowser.app
plist() { /usr/libexec/PlistBuddy -c "Print :$1" "$APP/Contents/Info.plist"; }
[ "$(plist KopiaGitRevision)" = "$REV" ] || die "the app in the dmg is revision $(plist KopiaGitRevision), not $REV"
xcrun stapler validate -q "$APP" || die "the app has no notarization ticket"
spctl -a "$APP" || die "Gatekeeper rejects the app"
TAG=v$(plist CFBundleShortVersionString).$(plist CFBundleVersion)
MINOS=$(plist LSMinimumSystemVersion)
ARCHS=$(lipo -archs "$APP/Contents/MacOS/KopiaBrowser")
hdiutil detach -quiet "$MNT"

SHA=$(shasum -a 256 "$DMG" | cut -d' ' -f1)
{
	cat "$NOTES"
	printf '\n---\nRequires macOS %s or later (%s). Revision `%s`.\nSHA-256 of the dmg: `%s`\n' "$MINOS" "$ARCHS" "$REV" "$SHA"
} > "$tmp/notes.md"

if gh release view "$TAG" --repo "$REPO" >/dev/null 2>&1; then die "$TAG is already released"; fi
if [ "${DRY_RUN:-0}" = 1 ]; then
	echo "publish-release: all checks pass; would publish $TAG from $DMG with:"
	cat "$tmp/notes.md"
	exit 0
fi

# A draft first, so nothing is public until the upload has been checked.
gh release create "$TAG" "$DMG" --repo "$REPO" --target "$HEAD" --draft \
	--title "KopiaBrowser ${TAG#v}" --notes-file "$tmp/notes.md" >/dev/null
gh release download "$TAG" --repo "$REPO" --pattern '*.dmg' --dir "$tmp"
GOT=$(shasum -a 256 "$tmp/$(basename "$DMG")" | cut -d' ' -f1)
[ "$GOT" = "$SHA" ] || die "the uploaded dmg differs from $DMG; $TAG is left as a draft"
gh release edit "$TAG" --repo "$REPO" --draft=false --latest >/dev/null
echo "publish-release: published $(gh release view "$TAG" --repo "$REPO" --json url --jq .url)"
