---
id: 136
title: "Reading a 0-byte file fails: fetchPartialContents hands back a cache file that was never created"
status: in-progress
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
tags: [read, prefetch-cache, fetch-contents]
related: [018, 050, 125]
---

## Problem

Found in the VM during 125's live check (2026-11-07, build `103ec63f9de6-dirty`,
fresh `make vm-fixture`). `cat empty.txt` (the fixture's 0-byte file) fails
with `Operation timed out` (ETIMEDOUT) on every mount: the r/w `KopiaTest`,
pinned, and live read-only domains alike. It still fails on a second
`cat`. `diff -r` over a mount exits 2 with no message because of it.

The Provider logs, once per attempt:

    fetchPartialContents failed item=i6 queue_wait_ms=0 elapsed_ms=2
      error=The file "i6" couldn't be opened because there is no such file.
    Creating internal error for "fetchContentsForItemWithID" ... Cocoa 260 ... POSIX 2

## Status (2026-11-07)

Cause found and fixed on branch `136-empty-file-partial-fetch`. Go
tests pass on the host. Left to do: the Swift tests and the live check,
both on the VM (see Tests).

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
- Extension test, added, not run yet:
  `ExtensionTests.testFetchPartialContentsEmptyFileReturnsExistingEmptyFile`.
  A partial fetch of `empty.txt` returns an existing, empty file and
  `[0,0)`. Runs on the VM with `make vm-test-swift`.
- Live, VM, not run yet: `cat` of `empty.txt` on a fresh fixture
  succeeds on each kind of subdomain (r/w, r/o, pinned); `diff -r` of two
  mounts exits 0 or 1, not 2.
