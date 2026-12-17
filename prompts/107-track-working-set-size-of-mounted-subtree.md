---
id: 107
title: "Track the size of the working set in a mounted sub-tree"
status: backlog
priority: medium
type: feature
created: 2026-10-12
updated: 2026-10-12
tags: [materialization, eviction, subpath, metrics, ui]
---

## Goal

For each mounted domain, and especially each subpath slice (prompts/091),
know how big its local **working set** is: how many files and how many bytes
are materialized on this Mac, plus the extension's own caches. Expose it
cheaply and continuously, never by walking the mount.

## Context

- "Working set" here means *local residency*, not FileProvider's
  `.workingSet` container (the change-feed enumerator, design.md P6). The
  quantities:
  1. materialized files / bytes that `fileproviderd` holds under
     `~/Library/CloudStorage/KopiaBrowser-<name>` (runbook §3, "Remove
     Download" / eviction safety);
  2. dirty, un-snapshotted content in `store/delta/` (design.md §5.1);
  3. the prefetch cache `store/prefetch/` (runbook §1; 64-file LRU,
     observed at 33 GB resident on 2026-09-14, runbook §3 "Evict Downloaded
     Files");
  4. registered store records (`store.bbolt` item count), which grow toward
     the whole subtree as Finder enumerates (design.md §5.1).
- **Never measure (1) with `du`/`find` on the mount**: a recursive walk forces
  full enumeration (memory: no find on the kopiabrowser mount). Candidate
  sources that don't walk:
  - `NSFileProviderManager.enumeratorForMaterializedItems()` and the
    extension's `materializedItemsDidChange(completionHandler:)` callback
    (neither used anywhere in `app/` today);
  - our own `fetchContents`/`fetchPartialContents` and `evictItem` paths
    (`Extension.swift`), which see materialization but not every OS-initiated
    eviction;
  - `fileproviderd`'s own database (read-only; identifying the right one is
    unreliable, runbook §5 "Reconciliation-database auto-discovery").
- Related: [[101-manage-materialized-count-eager-evict-fast-rematerialize-multi-mount]]
  (stub, on the 099 branch; this issue is its measurement prerequisite),
  [[076-evict-partially-materialized-directory-hierarchy]],
  [[089-cli-bulk-materialize-dematerialize-hierarchy]],
  [[097-cli-what-is-mounted-and-where]] (a natural place to print it).

## Task

1. Confirm what `enumeratorForMaterializedItems` returns for a replicated
   extension (IDs only? sizes?), its cost on a large domain, and whether
   `materializedItemsDidChange` fires for OS-initiated evictions. Verify with a
   throwaway prototype against the fixture domain, not production.
2. Pick the source of truth for (1) and maintain per-domain running totals
   (count, bytes) in the extension. Persist them in the App Group container,
   because the Provider is recycled every ~60–120 s (design.md §8). Report
   (2)–(4) from the store and prefetch cache directly.
3. Expose the totals: a `kfp_call` op (for example `stats.workingSet`), a stats
   log event (runbook §5), and a line per domain in the app window. A CLI
   readout belongs in 097.
4. Update runbook.md (§1/§5) with the new event and how to read it.

## Acceptance criteria

- On the fixture domain: opening N known files raises the materialized count
  by N and the bytes by their sizes; Remove Download / Evict Downloaded Files
  lowers them; numbers survive a graceful extension reload.
- On a live slice, the totals are available within seconds, with no
  enumeration storm (`fileproviderctl dump` shows no reconciliation growth
  caused by the measurement).
- Totals agree with an independent check (fixture domain only) to within
  the documented error.

## Notes

- Open question for Robert: is the number wanted for display only, or as the
  input to a policy (for example "evict when a slice exceeds X GB", 101)?
  This changes how accurate (1) must be.
