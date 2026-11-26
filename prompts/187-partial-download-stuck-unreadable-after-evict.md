---
id: 187
title: "A file sampled with fetchPartialContents, then evicted, stays unreadable: every read fails with ETIMEDOUT and fileproviderd never calls fetchContents"
status: open
priority: medium
type: bug
created: 2026-11-26
updated: 2026-11-26
tags: [fileprovider, partial-content, evict, download, materialize]
related: [182, 179, 180]
---

## Seen (guest, build a30196c8, 2026-11-25 04:20–04:40)

Found during 182, not part of it. Domain KopiaTest, item i15,
`t182cli/ThumbCLI.rtfd/big.bin` (1 GB random), in a package snapshotted by
the kopia CLI, so reported as a folder at the time.

1. Right after the CLI package appeared, something sampled `big.bin`
   through `fetchPartialContents`: 64 KB reads at 32 MB strides, jobs
   `why:materialization|itemChangedRemotely`. The reader isn't known
   (probably Spotlight or QuickLook).
2. Then `evictUbiquitousItem` on its folder.
3. From then on, every read of `big.bin` failed at once with ETIMEDOUT.
   fileproviderd logged `update-item ... cannotMaterialize`
   (libfssync.VFSFileError 33) on an item in state `content:partial`,
   and never called fetchContents.
4. Re-evicting and `startDownloadingUbiquitousItem` didn't clear it.

It is not ENOSPC: the guest disk did fill up later on 2026-11-26 and gave
`itemMaterializationFailed ... ENOSPC`, but the log for 04:20–04:40 on
2026-11-25 has no ENOSPC.

## Questions

1. Does it reproduce without a package: a large plain file, sampled with
   partial reads, then evicted (the file itself, or its folder)?
2. Is it the eviction of a `content:partial` item that leaves
   fileproviderd's state broken, or something in what we report after
   a partial fetch (contentVersion, size, `contentPolicy`)?
3. What clears it short of removing the domain: `fileproviderctl
   evaluate`/`materialize`, a signal from us, a remount?

## Reproduce (guest)

Write a 1 GB random file into KopiaTest via the kopia CLI snapshot path
(`tools/vm/package-thumbnail-check.sh` `PKGSRC=cli prep` builds one inside
a package), wait for the partial reads, or force them with a reader that
uses `pread` at strides, then `evictUbiquitousItem` on its folder and read
the file. Watch fileproviderd for `cannotMaterialize` on `content:partial`.
Guest needs ≥ 4 GB free; `make vm-fixture` resets.
