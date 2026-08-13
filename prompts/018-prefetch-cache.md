---
id: 018
title: "Read-ahead prefetch cache for sequential reification"
status: done
priority: high
type: feature
created: 2026-07-31
updated: 2026-08-12
tags: [performance, fetchpartialcontents, prefetch]
---

## Goal

Collapse the *number* of `fetchPartialContents` round trips for sequential
reads, not just hide the per-request latency — attacking the request count
directly per Apple DTS guidance, since each round trip costs a fixed
~640 ms external gate regardless of how fast our own code answers.

## Context

Folds in the standalone `fetchPartialContents.md` implementation plan
(originally `perf-improvement.md` #4) — same feature, two docs, merged here.
Diagnosis: see [[014-shell-ops-slow-against-nonreified-files]]. A thread on
the Apple Developer Forums, "NSFileProviderPartialContentFetching and
high-latency API calls" (Kevin Elliott, Apple DTS, Jan 2026), gives the
documented answer: `fetchPartialContents`'s requested range is a *floor*,
not a contract — the completion handler may return more (up to the whole
file), and the documented pattern is to background-download the whole item
to a growing scratch file and answer every request with an APFS clone of it.

## Task

**Core model:** the cache is a directory of sparse files, one per resident
item (`domains/<id>/store/prefetch/<itemID>`), tracked in their own
`prefetch.bbolt` (a separate db file, not a bucket in `store.bbolt`, so a
bug here can never touch upload/dirty bookkeeping). Per item: a sorted,
non-overlapping list of materialized byte-range regions — not a single
high-water mark, since a request can land anywhere (sequential from 0, or a
seek). A region stops growing once it spans a ≥64 MiB window around its
access point, or reaches the file's actual bounds; growth is **incremental
and open-ended** for continued sequential access (never re-fetches already-
downloaded bytes), the one deliberate deviation from the original plan.

**New Go API:** `EnsureMaterialized(itemID, offset, length) (cachePath,
region, err)` — fast path returns an existing covering region immediately;
slow path extends a nearby incomplete region, or (true random seek) creates
a new region centered on `offset` (windowSize/2 each way), writing directly
into the sparse file via `pwrite`. Regions merge when growth makes them
adjacent. Reconcile on domain open trims the region list to match the
sparse file's actual allocated ranges.

**New FFI surface:** one op, `content.ensure(itemID, offset, length) →
{cachePath, regionStart, regionEnd}`, synchronous.

**Swift side:** `fetchPartialContents` calls `content.ensure`, clones the
returned `cachePath` (APFS same-volume clone), completes with the **full
region**, not just the aligned request — so `fileproviderd` stops asking
for bytes already covered. `fetchContents` calls with the whole file's
length; Go's slow path naturally grows one region to full coverage. Dirty
items are never routed through this path — unchanged, served from the delta
area.

**Caps (load-bearing):** resident file count capped (default 64, LRU
eviction by last-served time, not size); 64 MiB bound per growth step;
concurrent growth-step cap — guards the same failure mode as the past
full-domain-enumeration incident (`graceful-restart-path.md`, memory
`feedback_no_find_on_mount`).

**Observability:** `fetch` stats event gains `source: "region-hit" |
"region-wait" | "region-new"`; new `prefetch` stats event kind (region
created/extended/merged/evicted) for `tools/statsview.sh`.

Implementation order (all done):
1. `prefetch` bbolt db + sparse-file directory + region-list type
   (`gokopiafp/prefetch/region.go`, `region_test.go`).
2. `Cache.Ensure` fast/slow path.
3. Sequential-from-0 growth step, direct `pwrite`, per-step persistence
   (`cache.go`).
4. Random-seek case + region merge on convergence.
5. Reconcile-on-open + caps (LRU via `container/list`, concurrency via a
   buffered channel semaphore).
6. FFI: `content.ensure` in `Manager.Call` + `opContentEnsure`
   (`gokopiafp/session/ops.go`) — no C symbol change. End-to-end test:
   `gokopiafp/session/content_ensure_test.go`.
7. Swift wiring: `Extension.swift` → `DomainSession.ensureMaterialized` +
   `cloneForCompletionHandler`.
8. Stats: `stats.PrefetchEvent` + `tools/statsview.sh prefetch`.
9. `runbook.md` updated (§0/§1 container layout, §2 diagnosing, §5 stats
   kind, §7 op count note).
10. Live end-to-end confirmation.

## Acceptance criteria

- Go: `go test ./...` green including `-race`, plus
  `gokopiafp/session/content_ensure_test.go` against the real P0 fixture.
- Swift: `make test-swift` 102/102, `make test-swift-app` 21/21 (2
  intentionally skipped).
- **Live confirmation (2026-08-05), real domain:** `tar xzf
  pi-game-boy.tgz` collapsed from 1,793 `fetchPartialContents` calls /
  19.7 min to **1 call / 158 ms**. A request for the first 16 KB was
  answered with the whole file's region; `fileproviderd` took the generous
  response and never asked again.
- Region correctness: `objectID` mismatch (rebase advanced the item's base)
  discards the stale region list rather than serving stale bytes; a region
  stops growing exactly at the window/file bounds; the 65th resident item
  evicts the least-recently-served one under load.

## Notes

Two real fixes found only by the live Swift run (not caught by Go tests or
compiling alone): (1) `fetchContents` padded requested length to
`max(ffi.size, 1)`, wrongly turning a valid `[0,0)` request against an
empty file into an impossible `[0,1)` one — fixed by special-casing
`ffi.size == 0`. (2) `ExtensionTests.testFetchPartialContentsAlignmentMath`
asserted the returned `NSRange` equals the aligned request exactly (the
pre-change contract) — updated to assert the returned range *contains* the
aligned request, since generous over-reporting is the point of this
feature.

Naming note: earlier drafts called this the `reify` bucket, which collided
with this project's existing "reify"/"reification" term for the OS-driven
materialization event — renamed to `prefetch` throughout. The same byte
range can legitimately be resident in both this cache and FileProvider's
own materialized copy at once; that duplication is expected and bounded by
the caps above, not a bug.
