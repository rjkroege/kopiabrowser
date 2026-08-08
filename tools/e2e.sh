#!/bin/bash
# e2e.sh — the KopiaBrowser end-to-end gate (documents/design.md P8). Runs the Go test
# suites, the Swift (KopiaExtension) unit tests, and the live-domain
# acceptances against the P0 test repository, then restores the fixture.
# Requires an enabled KopiaTest domain for the live phases (runbook §0); the
# Go phase runs regardless. --go-only also skips the Swift phase (Xcode).
#
# Usage: tools/e2e.sh [--go-only]

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export GOMODCACHE="${GOMODCACHE:-/Users/rjkroege/.go-mod}"
T="$ROOT/tools/testsnap.sh"

pass=0
fail=0
note() { printf '\n=== %s ===\n' "$1"; }
check() { if "$@"; then pass=$((pass + 1)); else fail=$((fail + 1)); echo "FAILED: $*"; fi; }

note "0. ensure the P0 test repository exists"
"$ROOT/tools/mkrepo.sh" >/dev/null

note "1. Go test suites (store, session, ffi core)"
check bash -c "cd '$ROOT/gokopiafp' && go test ./..."

if [ "${1:-}" = "--go-only" ]; then
    echo; echo "Go-only: $pass passed, $fail failed"; exit $((fail > 0 ? 1 : 0))
fi

note "2. Swift (KopiaExtension) unit tests with coverage"
check make -C "$ROOT" test-swift-cover

note "3. live: history add/remove propagation (.snapshots)"
check "$T" accept

note "4. live: write path (edit/create/delete → debounced snapshot)"
check "$T" write-accept

note "5. restore the fixture (live phases add manifests)"
"$ROOT/tools/rmrepo.sh" >/dev/null
"$ROOT/tools/mkrepo.sh" >/dev/null
echo "fixture back to $("$T" count) manifests"

note "result"
echo "$pass passed, $fail failed"
exit $((fail > 0 ? 1 : 0))
