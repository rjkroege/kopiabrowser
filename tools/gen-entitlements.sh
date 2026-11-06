#!/bin/bash
# Generate the entitlements variants from the two base files, so there is one
# source of truth (prompts/013). The base files are the Debug configuration:
# keychain-access-groups plus the /tmp test-repository exception.
#
#   X.entitlements                 base (Debug)
#   X.release.entitlements         Release: no /tmp exception
#
# CODE_SIGN_ENTITLEMENTS = X$(ENTITLEMENTS_CONFIG_SUFFIX).entitlements (the Release
# configuration sets the config suffix). keychain-access-groups stays in both: the
# repository lives only in the Keychain (prompts/095), so the app needs it.
#
#   tools/gen-entitlements.sh          rewrite the generated files
#   tools/gen-entitlements.sh --check  fail if a committed variant is stale
set -e
cd "$(dirname "$0")/.."

TMP_KEY=com.apple.security.temporary-exception.files.absolute-path.read-write
PB=/usr/libexec/PlistBuddy
mode=${1:-write}
stale=0

gen() { # base out [key-to-delete...]
	local src=$1 out=$2 work
	shift 2
	work=$(mktemp)
	cp "$src" "$work"
	for k in "$@"; do "$PB" -c "Delete :$k" "$work"; done
	plutil -convert xml1 -o "$work.xml" "$work"
	if [ "$mode" = --check ]; then
		# plutil-normalised comparison: comments and formatting are irrelevant.
		if ! diff -q <(plutil -convert xml1 -o - "$out" 2>/dev/null) "$work.xml" >/dev/null; then
			echo "gen-entitlements: $out is stale; run tools/gen-entitlements.sh" >&2
			stale=1
		fi
	else
		cp "$work.xml" "$out"
	fi
	rm -f "$work" "$work.xml"
}

for base in app/KopiaBrowser/KopiaBrowser app/Provider/Provider app/Writer/Writer; do
	gen "$base.entitlements" "$base.release.entitlements" "$TMP_KEY"
done

exit $stale
