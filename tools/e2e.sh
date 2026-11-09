#!/bin/bash
# e2e.sh — the KopiaBrowser end-to-end gate (prompts/design.md P8). Runs the
# Go test suites on the host against the P0 test repository. With --vm, also
# the Swift unit tests and the live-domain acceptances, on the VM guest
# against its deployed build (prompts/141): make vm-test-swift ARGS=--fixture
# and make vm-e2e. Deploy the build first (make vm-deploy).
#
# The Swift and live phases never run on the host: make test-swift quits the
# app and registers app/build/Debug above the live Release, and the live
# acceptances would replace the host's domains and repository record
# (runbook §10).
#
# Usage: tools/e2e.sh [--vm | --go-only]   (--go-only: same as no flag)

set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
export GOMODCACHE="${GOMODCACHE:-/Users/rjkroege/.go-mod}"

pass=0
fail=0
note() { printf '\n=== %s ===\n' "$1"; }
check() { if "$@"; then pass=$((pass + 1)); else fail=$((fail + 1)); echo "FAILED: $*"; fi; }

case "${1:-}" in
"" | --go-only | --vm) ;;
*) echo "usage: $0 [--vm | --go-only]" >&2; exit 2 ;;
esac

note "0. ensure the P0 test repository exists (host)"
"$ROOT/tools/mkrepo.sh" >/dev/null

note "1. Go test suites (host)"
check bash -c "cd '$ROOT/gokopiafp' && go test ./..."

if [ "${1:-}" = --vm ]; then
    note "2. Swift unit tests on the guest (make vm-test-swift ARGS=--fixture)"
    check make -C "$ROOT" vm-test-swift ARGS=--fixture

    note "3. live acceptances on the guest (make vm-e2e; restores the guest fixture)"
    check make -C "$ROOT" vm-e2e
else
    echo
    echo "Swift and live phases skipped: they run on the VM guest (tools/e2e.sh --vm)."
fi

note "result"
echo "$pass passed, $fail failed"
exit $((fail > 0 ? 1 : 0))
