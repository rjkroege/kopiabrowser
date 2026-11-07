---
id: 132
title: "Bound the prefetch cache by bytes, not file count; optionally seed it from committed delta files"
status: backlog
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-07
tags: [prefetch, disk, cache, eviction]
related: [018, 050, 124, 128]
---

## Problem

`prefetch.Cache` evicts by file count (`DefaultMaxFiles = 64`), never by
size. Seen:

- 124 B4: benchmark files filled the VM guest's disk, 8.5 GB in one
  domain's `store/prefetch`.
- 128: "Download Now" of a 13 GB folder puts all 13 GB in the cache.
- 050's VM check (2026-11-07): an orphaned domain's 8.5 GB cache left the
  guest at 4.9 GB free; macOS ran `com.apple.cache_delete.CriticalPurge`
  and evicted a just-uploaded file from the mount.

Disk pressure from our own cache makes the system evict users' files.

## Task

1. Add a byte cap (and keep the count cap): LRU-evict whole entries until
   under it. Pick a default relative to free space or a fixed size; decide
   with the user.
2. Orphans: a removed domain's state dir (and its cache) can outlive the
   domain (seen on the VM after `race124.sh setup` resets domains). Check
   whether `removeDomain`/`--reset-domains` deletes it; fix if not.
3. Optional, 050's original plan: when a commit releases a delta file,
   adopt it as a full-coverage cache entry (`Cache.Adopt`, details in
   050's "Going-forward proposal") instead of deleting it. Since 050's
   fix, this only helps after fileproviderd evicts its own copy. Do it
   only with the byte cap in place.

Don't change `growTo`'s read pattern here; that belongs to 128.

## Acceptance

Unit tests for the byte cap (eviction order, an entry larger than the
cap). VM: `readbench.sh cold 8 512` doesn't grow `store/prefetch` past
the cap.
