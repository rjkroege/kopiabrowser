#!/bin/bash
# Runs ON THE GUEST (piped over ssh by lib.sh's icloud_guard; prompts/123
# Task 3). Exits 0 only when the guest is provably not signed in to an Apple
# Account / iCloud. Fails closed: if the signal can't be read, that's a
# failure too.
#
# Why: KopiaBrowser keeps its repository connection as one synchronizable
# Keychain record (runbook §8.1). On a guest signed in to the user's iCloud,
# a test repo attached there would replace the production record on every
# one of the user's Macs.
#
# The signal: the accounts database, ~/Library/Accounts/Accounts4.sqlite.
# Signing in to an Apple Account adds ZACCOUNT rows of these types:
#   com.apple.account.AppleAccount           ("iCloud")
#   com.apple.account.idms                   ("IDMS")
#   com.apple.account.AppleIDAuthentication  ("Apple ID")
#   com.apple.account.CloudKit
# iCloud Keychain can't be on without the AppleAccount one. Checked
# 2026-11-05: the user's signed-in host (macOS 27.2) has all four; the
# unsigned guest has none, only inactive iTunes Store rows (App Store
# sign-in is separate from iCloud and is not checked here).
#
# Not used: `defaults read MobileMeAccounts`, the usual answer. On macOS 27
# that domain doesn't exist even on the signed-in host, so it reads as
# "signed out" either way.
set -uo pipefail

DB="$HOME/Library/Accounts/Accounts4.sqlite"
TYPES="'com.apple.account.AppleAccount','com.apple.account.idms','com.apple.account.AppleIDAuthentication','com.apple.account.CloudKit'"
Q="select t.ZIDENTIFIER from ZACCOUNT a join ZACCOUNTTYPE t on a.ZACCOUNTTYPE = t.Z_PK where t.ZIDENTIFIER in ($TYPES);"

if [ ! -r "$DB" ]; then
  echo "icloud-check: FAIL: can't read $DB, so iCloud sign-in can't be ruled out" >&2
  exit 1
fi
# Read the Accounts table first: an unreadable or reshaped database must not
# look like "no rows".
if ! sqlite3 -readonly "$DB" 'select count(*) from ZACCOUNT;' >/dev/null 2>&1; then
  echo "icloud-check: FAIL: $DB has no readable ZACCOUNT table" >&2
  exit 1
fi
if ! ROWS=$(sqlite3 -readonly "$DB" "$Q" 2>&1); then
  echo "icloud-check: FAIL: query failed: $ROWS" >&2
  exit 1
fi
if [ -n "$ROWS" ]; then
  echo "icloud-check: FAIL: $(hostname -s) is signed in to an Apple Account / iCloud:" >&2
  echo "$ROWS" | sort | uniq -c | sed 's/^/  /' >&2
  echo "  Sign it out (System Settings -> Apple Account -> Sign Out) before any test." >&2
  exit 1
fi
echo "icloud-check: ok ($(hostname -s): no Apple Account / iCloud accounts)"
