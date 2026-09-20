#!/bin/bash
# The *.nokeychain.entitlements variants (used by `make KEYCHAIN=0`) must be
# identical to their sibling except for keychain-access-groups. plutil drops
# comments and normalises formatting, so the comparison is on content only.
set -e
cd "$(dirname "$0")/.."

check() { # with-keychain file, variant file
	a=$(plutil -remove keychain-access-groups -o - "$1")
	b=$(plutil -convert xml1 -o - "$2")
	if plutil -extract keychain-access-groups raw -o - "$2" >/dev/null 2>&1; then
		echo "check-entitlements: $2 must not contain keychain-access-groups" >&2; exit 1
	fi
	if [ "$a" != "$b" ]; then
		echo "check-entitlements: $1 and $2 differ by more than keychain-access-groups" >&2
		diff <(echo "$a") <(echo "$b") >&2 || true
		exit 1
	fi
}

check app/KopiaBrowser/KopiaBrowser.entitlements app/KopiaBrowser/KopiaBrowser.nokeychain.entitlements
check app/Provider/Provider.entitlements app/Provider/Provider.nokeychain.entitlements
