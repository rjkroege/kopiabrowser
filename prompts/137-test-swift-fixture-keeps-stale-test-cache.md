---
id: 137
title: "test-swift.sh --fixture rebuilds the test repo but keeps the guest's old test kopia cache: decrypt-blob failures"
status: backlog
priority: low
type: bug
created: 2026-11-08
updated: 2026-11-08
tags: [vm, tooling, tests, cache]
related: [123, 135]
---

## Problem

`tools/vm/test-swift.sh --fixture` (`make vm-test-swift ARGS=--fixture`)
rebuilds the guest's throwaway repository (`/tmp/kopiabrowser-testrepo`,
new keys) but leaves the Swift tests' kopia cache at
`$TMPDIR/kopiabrowser-test-container/kopia/cache` (guest
`getconf DARWIN_USER_TEMP_DIR`). Tests then read blobs cached from the
old repository and fail with "decrypt blob" errors. 135's first VM run
(2026-11-07) had 44 such failures, all gone after deleting the cache by
hand.

## Fix

In `test-swift.sh`, when `--fixture` is given, delete that cache dir on
the guest before running the tests (and say so in the output). Consider
doing the same in `make vm-fixture`, since any rebuilt repo invalidates
it.

## Acceptance

`make vm-fixture` twice, then `make vm-test-swift ARGS=--fixture`: 0
decrypt failures without manual cleanup.
