---
id: 136
title: "Reading a 0-byte file fails: fetchPartialContents hands back a cache file that was never created"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-08
tags: [read, prefetch-cache, fetch-contents]
related: [018, 050, 125]
---

## Problem

Found in the VM during 125's live check (2026-11-07, build `c9ed31d6037d-dirty`,
fresh `make vm-fixture`). `cat empty.txt` (the fixture's 0-byte file) fails
with `Operation timed out` (ETIMEDOUT) on every mount: the r/w `KopiaTest`,
pinned, and live read-only domains alike. It still fails on a second
`cat`. `diff -r` over a mount exits 2 with no message because of it.

The Provider logs, once per attempt:

    fetchPartialContents failed item=i6 queue_wait_ms=0 elapsed_ms=2
      error=The file "i6" couldn't be opened because there is no such file.
    Creating internal error for "fetchContentsForItemWithID" ... Cocoa 260 ... POSIX 2

## Status (2026-11-08): done (reviewed and accepted by the user)

Done. Fixed on branch `136-empty-file-partial-fetch` (`e376d555`, rebased from `a55290e2`). Go
tests pass on the host, Swift tests pass on the VM, and the live check
on the VM passes on r/w, r/o and pinned subdomains (see Live check). Merged
to main.

## Cause (found 2026-11-07)

The guess below was right. The missing file comes from Go's prefetch
cache. For a 0-byte item, `content.ensure` asks
`prefetch.Cache.Ensure` for `[0,0)`. `growthTarget` picks the region
`[0,0)`. `growTo` returned early when there was nothing to read, before
it opened the cache file with `O_CREATE`. `Ensure` then recorded the
`[0,0)` region and returned the path anyway. The Swift side clones that
path in `cloneForCompletionHandler`, and the clone fails with "no such
file". A second `cat` gets a cache hit on the same `[0,0)` region, so it
fails the same way.

Non-partial `fetchContents` was never affected. It has its own
`ffi.size == 0` branch (018's Notes) and never calls `content.ensure`
for an empty file.

It is a regression from 018 (`5b5d3137`, 2026-08-05), not from 050.
Before 018, `fetchPartialContents` wrote into a `makeScratchFile` file,
which always exists. 018 moved the partial path onto the cache and only
special-cased size 0 in `fetchContents`. Nothing since has touched
`growTo` or that branch.

## Change

- `gokopiafp/prefetch/cache.go`: `growTo` opens (creates) the cache file
  before it checks for an empty range. Any path `Ensure` returns now
  exists.
- `app/KopiaExtension/Extension.swift`: `fetchPartialContents` handles
  `ffi.size == 0` first, like `fetchContents`. It returns an empty
  scratch file and the range `[0,0)` and skips the cache. Empty files no
  longer take cache slots.

Either change alone fixes the bug. The Go one also covers a stale
`[0,0)` region left on the VM by the old build: `reconcile` drops it at
open because the file is missing.

## Likely cause (as first filed)

`Extension.fetchPartialContents` (`app/KopiaExtension/Extension.swift`, ~line
386): for `ffi.size == 0`, `end` clamps to 0, so `length == 0`. The clean
branch then calls `session.ensureMaterialized(itemID:offset:0,length:0)` and
`cloneForCompletionHandler(cachePath: region.cachePath, ...)`. Nothing was
ever written for a zero-length region, so the clone source doesn't exist.
018's notes record a similar `[0,0)` case already fixed in `fetchContents`;
the partial path seems to lack it.

Not checked: whether this is a regression (050 just changed content
versions) or has always been there; whether Finder shows anything.

## Fix sketch

In `fetchPartialContents`, when `ffi.size == 0`, return an empty scratch
file (`session.makeScratchFile`) with range `[0,0)` and skip the cache.
Check Go's `content.ensure` for a zero-length request too.

## Tests

- Go, added and passing on the host (2026-11-07):
  `prefetch.TestEnsureEmptyFileCreatesCacheFile` (fresh, hit, and after
  reopen; it failed with "no such file" before the fix) and
  `session.TestOpContentEnsureEmptyFile` (the op on the fixture's
  `empty.txt`). `go test -race ./...` passes.
- Extension test, added:
  `ExtensionTests.testFetchPartialContentsEmptyFileReturnsExistingEmptyFile`.
  A partial fetch of `empty.txt` returns an existing, empty file and
  `[0,0)`. Passed on the VM (2026-11-07): `make vm-test-swift
  ARGS=--fixture`, ext 159 tests (1 skipped, 0 failures), app 91 tests
  (0 failures). The guest log shows the test's two fetches of
  `empty.txt` ending `aligned=[0, 0) region=[0, 0)`.
- Live, VM: `cat` of `empty.txt` on a fresh fixture succeeds on each kind
  of subdomain (r/w, r/o, pinned); `diff -r` of two mounts exits 0 or 1,
  not 2. Passed; see Live check.

## Live check (VM, 2026-11-07)

Build `a55290e2c093`, deployed with `make vm-deploy`. The guest's
KopiaWriter started at 04:38:57, before the rsync finished, so it was
stopped again (`pkill -TERM -x KopiaWriter`, issue 130). It came back at
04:39:35 as `KopiaWriter started pid 35339 rev a55290e2c093`. Then a
fresh `make vm-fixture`.

- r/w `KopiaTest`: `cat empty.txt` twice, exit 0 both times, 0 bytes.
  The Provider logged `fetchPartialContents start item=i6
  requested=[0, 16384)` and then `done item=empty.txt aligned=[0, 0)
  region=[0, 0) elapsed_ms=17`. Before the fix this was ETIMEDOUT.
- r/o subdomain (`--add-domain RO136 <source> --read-only`): `cat`
  twice, exit 0 both times.
- Pinned subdomain (`--manifest d401aff7…`, the oldest snapshot): `cat`
  twice, exit 0 both times.
- `diff -rq KopiaTest RO136` exited 0. `diff -rq KopiaTest Pin136`
  exited 1 and listed exactly the fixture's snapshot 2 and 3 edits. Before
  the fix, `diff -r` exited 2.
- No `fetchPartialContents failed` or `fetchContents failed` lines in
  the guest log after the deploy.

The guest was left on a fresh `make vm-fixture` afterward.
