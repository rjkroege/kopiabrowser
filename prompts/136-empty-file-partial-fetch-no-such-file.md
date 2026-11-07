---
id: 136
title: "Reading a 0-byte file fails: fetchPartialContents hands back a cache file that was never created"
status: backlog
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

## Likely cause (not verified)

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

- Extension test: partial fetch of an empty item returns an existing,
  empty file.
- Live, VM: `cat` of `empty.txt` on a fresh fixture succeeds on each kind
  of domain; `diff -r` of two mounts exits 0 or 1, not 2.
