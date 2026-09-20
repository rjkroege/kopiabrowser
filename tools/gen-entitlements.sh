#!/bin/bash
# Generate the entitlements variants from the two base files, so there is one
# source of truth (prompts/013). The base files are the Debug configuration:
# keychain-access-groups plus the /tmp test-repository exception.
#
#   X.entitlements                 base (Debug)
#   X.nokeychain.entitlements      `make KEYCHAIN=0`: no keychain-access-groups
#   X.release.entitlements         Release: no /tmp exception
#   X.nokeychain.release.entitlements  both removed
#
# CODE_SIGN_ENTITLEMENTS = X$(ENTITLEMENTS_SUFFIX)$(ENTITLEMENTS_CONFIG_SUFFIX).entitlements
# (suffix set by the Makefile, config suffix by the Release configuration).
#
#   tools/gen-entitlements.sh          rewrite the generated files
#   tools/gen-entitlements.sh --check  fail if a committed variant is stale
set -e
cd "$(dirname "$0")/.."

KEYCHAIN_KEY=keychain-access-groups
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

for base in app/KopiaBrowser/KopiaBrowser app/Provider/Provider; do
	gen "$base.entitlements" "$base.nokeychain.entitlements" "$KEYCHAIN_KEY"
	gen "$base.entitlements" "$base.release.entitlements" "$TMP_KEY"
	gen "$base.entitlements" "$base.nokeychain.release.entitlements" "$KEYCHAIN_KEY" "$TMP_KEY"
done

exit $stale
