---
id: 179
title: "Evict during a download deletes the prefetch cache file; the download fails at its last step and starts over"
status: open
priority: high
type: bug
created: 2026-11-15
updated: 2026-11-15
tags: [prefetch, evict, fetchContents, download]
related: [076, 128, 132, 018]
---

## Seen live (host, Release 887b5a25, 2026-11-15)

Domain "software" (C67C81C8, a r/w slice of `rjkroege@adaskin:/a`), folder `virtual-machines`:

| Time | What happened |
|---|---|
| 07:11:40 | fetchContents of `macOS 2.utm/Data/BAC34BDC….img` (i187, 56.3 GB) starts. |
| 07:12:07 | The user runs Evict on a folder holding both VMs. Every materialized file fails `-2008 cannot be evicted`. i187 and the Debian `.qcow2` (i191), both still downloading, "succeed": evictItem on a dataless file is a no-op. |
| 07:12:28 | i191 fails: `fetchContents failed … elapsed_ms=41616 error=op-failed: content.ensure "i191": cloning prefetch cache file: no such file or directory`. |
| 07:27:36 | i187 fails the same way after `elapsed_ms=955967`, with all 56 GB fetched (~59 MB/s). fileproviderd restarts it at once, from byte 0 (`prefetch/i187` re-created at 07:27:36, 5.4 GB at 07:29:08). |

So the user sees a 56 GB download take twice as long, and each further Evict on that folder before it finishes costs another full download from B2.

## Cause

- `performAction EvictHierarchy` (`app/KopiaExtension/Extension.swift`, ~:1211) passes every candidate whose `evictItem` reported success to `prefetch.evict` (`DomainSession.evictFromPrefetchCache`, prompts/076). That includes items that were dataless and are being fetched right now.
- `Cache.Evict` (`gokopiafp/prefetch/cache.go`) calls `dropLocked` for a resident entry without checking `e.busy`, so it unlinks `prefetch/<id>` while `growTo` is still writing into it.
- The writes go on into the unlinked inode. `EnsureInto`'s final `cloneFile` then finds no file, and the whole fetch fails as op-failed (`.serverUnreachable`), which fileproviderd retries from scratch.
- The cap trim (`trimLocked`) already skips the item it's growing and busy entries (prompts/132). `Evict` is the one path that doesn't.

## Fix

1. `Cache.Evict`: a busy entry is not dropped. Mark it to drop on its last `release` instead (like `evict-oversized`), so the download finishes and is cloned first.
2. Swift: skip candidates that weren't materialized before the evict. Optional, since (1) is the real fix.

## Verify

- Go test (`prefetch`, `-race`): `Evict` while a growth is in flight; `EnsureInto` still succeeds, and the file is removed after release.
- Guest: start a fetch of a large file in KopiaTest (e.g. a 2 GB file made for the test), run EvictHierarchy on its folder mid-download, and check the fetch completes once. Check the log for no `cloning prefetch cache file: no such file` line.
- The full runbook §10 list before merging.
