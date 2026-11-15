---
id: 180
title: "Downloaded files lose their holes: zero runs are written as data (VM disk images arrive fully allocated)"
status: open
priority: medium
type: enhancement
created: 2026-11-15
updated: 2026-11-15
tags: [prefetch, download, sparse, kopia-fork, vm]
related: [179, 181, 018, 128]
---

## Seen live (host, 2026-11-15)

The user downloaded and ran `virtual-machines/Debian 11 (Xfce).utm` from the "software" domain. The original was sparse. Materialized, `Data/efi_vars.fd` has a logical size of 1,010,565,120 bytes and exactly that much allocated (1,973,760 512-byte blocks). The 56.3 GB `macOS 2.utm` image will land as 56 GB of real disk the same way.

VMs habitually hold long zero runs, and they are big, so they're exactly the files a user wants to keep dataless and download only to run. Being sparse when materialized keeps the disk cost of running one close to its real data.

## Why

- A kopia snapshot has no notion of holes. The uploader reads a hole as zeros, and the zero chunks dedupe to almost nothing in the repository.
- Our download, `prefetch/cache.go` `growTo` (`f.WriteAt(buf[:n], pos)` per 4 MiB chunk), writes every chunk, zeros included. `EnsureInto` then APFS-clones the cache file into fileproviderd's destination, so the clone is exactly as allocated as the cache file.
- kopia's own `restore` has a sparse writer (`internal/sparsefile`, used by `restore --write-sparse-files`). It's internal to kopia, so we can't import it.

## Does it need kopia changes?

- **Basic version: no.** In `growTo`, check each chunk read from the repository for all zeros and skip the `WriteAt`; size the file to its full length with `Truncate` first (it may already be), so skipped ranges stay holes. We still read and decompress the zero chunks, but they're one content ID that's cached after the first read, so it costs no network and little CPU. `cloneFile` keeps the holes (clonefile shares extents); the byte-copy fallback would need a hole-aware copy (SEEK_DATA/SEEK_HOLE).
- **Optimized version: yes, in the fork.** Skip reading zero chunks at all by asking the object for its chunk list (the indirect object's seek table: start, length, content ID per chunk) and treating chunks whose content ID is the zero chunk's as holes. `object_reader.go` keeps `seekTable` private, so the fork (rjkroege/kopia, prompts/112) would need to export it, e.g. `object.Chunks(ctx, cr, oid) ([]IndirectObjectEntry, error)`. kopia's content-defined splitter means a long zero run becomes a series of identical max-size chunks, so those match by ID.
- **Upload side** (re-snapshotting a modified sparse file): the uploader reads holes as zeros and hashes them. Skipping them needs a fork change in the uploader (SEEK_DATA). See [[181-vm-images-reread-while-running]].
- **Accounting:** the prefetch byte cap (prompts/132) counts region bytes, not allocated bytes. With holes, a 56 GB file that holds 10 GB of data is still counted as 56 GB. Counting allocated blocks (`st_blocks`) would be closer.

## Verify

- Go test: a fixture file with a long zero run (e.g. 64 MiB data, 512 MiB zeros, 64 MiB data) materializes with `st_blocks*512` well below its size and reads back identical.
- Guest: a sparse file in KopiaTest, downloaded via the mount; `ls -ls` shows it still sparse.
- The full runbook §10 list before merging.

## Not in scope

Partial materialization (`NSFileProviderPartialContentFetching`, fetching only the ranges read) would let a VM image stay mostly dataless while browsing it, but a running VM writes, so it needs the whole file. File separately if wanted.
