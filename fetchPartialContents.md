# `fetchPartialContents` sparse-region cache — implementation plan

Implements `perf-improvement.md` #4 (revised design, incorporating the
2026-07-31 annotations). Rationale/measurements live there — this doc is
implementation steps only.

**Status (2026-07-31): implemented**, steps 1–8 below. One deliberate
deviation from the plan as originally written: `EnsureMaterialized` growth
does **not** cap a region at the window size and then slide it forward for
continued sequential access — that would re-fetch already-downloaded bytes
on every step. Instead a nearby region is extended **incrementally and
open-endedly** (each step adds ~window bytes of genuinely new content,
verified by `TestEnsureSequentialExtensionIsIncremental`), so a region can
grow past window size for a long sequential read without ever re-pulling its
own history. The window/64 MiB value still governs a *fresh* region's
initial size and the size of each incremental extension. Steps 9–10 (runbook
polish beyond what's already updated, and a live end-to-end confirmation
against a real domain) remain.

**Verification state (2026-08-04): fully green.**
- Go: `go test ./...` green including `-race`, plus an end-to-end test
  against the real P0 fixture repo through the actual session/op layer
  (`gokopiafp/session/content_ensure_test.go`) — not just the isolated
  `gokopiafp/prefetch` unit tests.
- Swift: `make test-swift` — **102 tests, 0 failures.**
  `make test-swift-app` — **21 tests (2 intentionally skipped), 0 failures.**
  (2026-08-01's attempt hung indefinitely on this machine for an unrelated
  reason — `open-work.md` issue 5, now resolved: the console wasn't signed
  in, which `.completeFileProtection` requires. Not a code issue.)
- **Two real fixes found by the live run** (neither caught by the Go tests
  or by compiling alone, since both are behavioral, not type-level):
  1. `fetchContents` padded the requested length to `max(ffi.size, 1)` —
     copied from the neighboring `Progress.totalUnitCount` line, but wrong
     to also apply to the actual byte range requested from
     `ensureMaterialized`: for a genuinely empty file this turned a valid
     `[0,0)` request into an impossible `[0,1)` one against a 0-byte file,
     which Go correctly rejected. Fixed by special-casing `ffi.size == 0` to
     skip `ensureMaterialized` entirely (`Extension.swift`).
  2. `ExtensionTests.testFetchPartialContentsAlignmentMath` asserted the
     returned `NSRange` equals the aligned request exactly — the pre-change
     contract. Updated to assert the returned range *contains* the aligned
     request instead, since generous over-reporting when more is already
     resident is the entire point of this feature, not a regression (the
     test's fixture file happens to be smaller than the default growth
     window, so it materializes fully on the first request in the test).

## Core model

- **The cache is a directory of sparse files, one per resident item**
  (`store/prefetch/<itemID>` below) — that's the whole storage model. Each
  file is materialized on demand, capped in count (not by tracking total
  bytes — see Caps), and every FileProvider response is a **clone** of one
  of these files, never the file itself.
- Per item, alongside its sparse file: a **list of materialized byte-range
  regions** `[(start,end), ...]`, sorted, non-overlapping — not a single
  "bytes downloaded from 0" high-water mark.
- Why a list, not a scalar: a request can land anywhere in a file (sequential
  from 0, or a seek to an arbitrary offset). Each unserved request opens a
  **new** region around it; multiple disjoint regions coexist in the same
  item's cache file (e.g. a `tar` reading from 0 *and* Quick Look scrubbing
  near EOF, concurrently). Regions merge when growth makes them adjacent.
- A region entry in memory is a promise "these bytes in the sparse file are
  real" — holes elsewhere in the file are just unallocated.
- **Completeness.** A region stops growing once **either**: it spans a
  ≥64 MiB window around the access point that created/last extended it
  (configurable — the same value as the seek chunk size below), **or** it
  reaches the file's actual bounds (small files, or a region that has grown
  all the way to EOF/offset 0). "Complete" is re-evaluated per
  `EnsureMaterialized` call, not maintained by a perpetual background
  daemon: a sequential reader that walks past a complete region's edge
  triggers one more bounded growth step on its next call, rather than one
  goroutine running unbounded for the file's whole lifetime. This is what
  keeps background work — and disk writes — proportional to actual access,
  not to file size.

## Relationship to FileProvider's own materialized files

Two disjoint sparse files exist per item once this ships — worth being
explicit about which is which:

- **FileProvider's materialized copy** (under
  `~/Library/CloudStorage/KopiaBrowser-<name>/...`): what Finder shows as
  "downloaded." System-owned (design.md §5 — "the extension never writes
  into that tree directly"); populated by the OS **cloning our completion
  handler's file in, then deleting ours** (the forum citation's "the system
  clones and deletes the file"); evicted/re-fetched under OS control
  (runbook §3 "Eviction safety"). We don't manage its lifetime at all.
- **This cache** (`store/prefetch/<itemID>`, below): private to our App
  Group container, invisible to Finder. Its job is narrower — hold bytes
  pulled from the kopia repo *ahead of being asked*, so the next
  `fetchPartialContents` call is answered from our own disk instead of a
  fresh repo/backend round trip. It sits upstream of, and is unrelated to,
  whatever the OS does with the bytes after we hand them over.

Consequence: the same byte range can legitimately be resident in **both**
places at once — once in the OS's materialized copy, once in ours, until our
own eviction reclaims it. That duplication is expected, not a bug; the caps
below (total resident budget, LRU eviction) exist to bound it. This cache is
not a mirror of "what's reified" — it's a bounded, self-evicting head-start
on repo reads, sized to stay ahead of the requester rather than to retain
everything ever served.

(Naming note: earlier drafts of this doc called this the `reify`
bucket/directory, which collided with this project's existing use of
"reify"/"reification" for the OS-driven event above — renamed to `prefetch`
throughout to keep the two concepts visually distinct.)

## Storage layout (new)

- `domains/<id>/store/prefetch/<itemID>` — sparse cache file per item (new
  directory, sibling to `store/delta/`).
- **As built:** `domains/<id>/store/prefetch/prefetch.bbolt` — its own bbolt
  database, not a bucket inside `store.bbolt`. Key `itemID` →
  `{objectID, regions: [[start,end],...]}`. Deliberately a separate db file
  rather than a new bucket in the store's bbolt: isolates this read cache's
  lifecycle from the store's overlay/drain machinery (design.md §5.1/§5.2) —
  a bug here can never touch upload/dirty bookkeeping — at the cost of one
  extra `bolt.Open` per session (`gokopiafp/prefetch/cache.go`).
  - `objectID` is the invalidation key: mismatch vs. the item's current
    DirEntry ObjectID (rebase advanced it) ⇒ discard region list + delete
    sparse file, start fresh.

## New Go API (session layer)

- `EnsureMaterialized(itemID string, offset, length int64) (cachePath string, region [2]int64, err error)`
  - Fast path: if `[offset,offset+length)` ⊆ an existing region, return
    immediately with that **whole region** (not just the requested slice —
    report generously so the caller can tell fileproviderd it already has
    more). No I/O; the region is already **complete** for this access point.
  - Slow path: not covered.
    - If offset is adjacent to/inside a region that isn't yet complete (still
      short of its 64 MiB window or of EOF), extend it: read forward (and, for
      a region anchored by a seek, backward) from the kopia `object.Reader`
      until the completeness condition above is met. Block the caller until
      `offset+length` specifically is covered (usually far sooner than full
      completeness), then let the rest of the growth step finish
      asynchronously.
    - Else (true random seek, no nearby region): create a new region
      centered on `offset` — grow **windowSize/2 forward, windowSize/2
      backward** from `offset` (default window 64 MiB, so 32 MiB each way;
      configurable, tune per backend latency), clipped to file bounds. Return
      as soon as the forward half covers the immediate request.
  - Every growth step — sequential extension or seek-centered creation — is
    the **same bounded unit of work**: reach completeness for the region,
    then stop. Nothing keeps running once a region is complete; the next
    growth only happens when a later `EnsureMaterialized` call lands past
    the current edge.
  - **Writes go straight into the sparse file at the target offset** — the
    `object.Reader` bytes are `pwrite`'d directly into `cachePath` at the
    right position (same seek-then-write pattern `DomainSession.read`
    already uses today), no intermediate buffer/scratch file. The sparse
    file *is* the destination for every kopia read this mechanism performs;
    a fresh scratch file only ever gets created for the final clone handed
    to a FileProvider completion handler.
  - Region-list updates persist batched (like the existing store drain —
    don't fsync per chunk), not per byte written.
- Region **merge**: when a growth step causes two regions to become adjacent,
  merge them into one.
- Reconcile on domain open: for each `prefetch` entry, verify the sparse file's
  actual allocated ranges still match the persisted region list (crash could
  have left it short) — same pattern as the existing delta-content reconcile
  (design.md §5.1); trim the region list to what's actually on disk rather
  than trusting stale bookkeeping.

## New FFI surface

- One new `kfp_call` op: **`content.ensure`** `(itemID, offset, length) →
  {cachePath, regionStart, regionEnd}`. Synchronous — blocks Go-side per
  `EnsureMaterialized` above, called from Swift already off the FileProvider
  thread (`Extension.queue.async`), consistent with how `kfp_read` is called
  today.
- No change to `kfp_read`, `kfp_free`, `kfp_set_event_callback`, or any
  other existing op.

## Swift side (`Extension.swift` / `DomainSession.swift`)

- `fetchPartialContents`:
  1. Compute aligned `[start,end)` as today.
  2. Call `content.ensure(itemID, start, end-start)`.
  3. Clone (`FileManager.copyItem`, APFS same-volume clone, not a byte copy)
     the returned `cachePath` into a fresh scratch URL.
  4. Complete with the clone and **`NSRange(regionStart, regionEnd-regionStart)`**
     — the full region, not just `[start,end)` — so fileproviderd stops
     asking for bytes already covered.
- `fetchContents`: call `content.ensure(itemID, 0, ffi.size)`; Go's slow path
  naturally grows a single region to full-file coverage; clone once `region
  == (0, ffi.size)`.
- Dirty items: unchanged, still served from the delta area — `content.ensure`
  is never called for `Dirty=true` records (guarded Go-side too, belt and
  suspenders).

## Lifecycle: reload vs. removal

- **Graceful reload** (`graceful-restart-path.md`, same process restarting):
  region list is in bbolt on disk, sparse files are on disk — both survive a
  process restart with no extra code. Background extension tasks resume
  naturally next time `content.ensure` touches that item (reconcile step
  above re-syncs against actual sparse-file state first).
- **Domain removal** (runbook §6, `rm -rf domains/<id>`): already deletes
  `store/prefetch/` and the bucket along with everything else — no new cleanup
  code needed, this is existing behavior.
- No separate cleanup-on-disconnect path needed: reload doesn't disconnect
  storage, removal already wipes it.

## Caps (load-bearing, not optional)

- **Resident file count, not a byte budget: cap the number of sparse files
  in `store/prefetch/`, configurable, default 64.** Simpler to reason about
  and enforce than tracking aggregate bytes, and combined with the 64 MiB
  completeness window it puts a soft ceiling on worst-case footprint anyway
  (64 files × up to ~64 MiB "complete" state each, before any file grows
  larger by continued sequential access past its first window).
  - Over the cap: evict the least-recently-served item's entry — delete its
    sparse file, drop its bbolt row, cancel any growth in flight for it.
  - LRU key is last-served time, not size or completeness state — a fully
    complete small file and a mid-growth large one are equally evictable.
- **Window/chunk size bounds exposure per growth step** — 64 MiB default
  means no single growth step ever pulls a whole multi-GB file at once; this
  replaces the earlier draft's "disable entirely above a size threshold"
  idea, which is no longer needed once growth is chunked and bounded by
  completeness.
- **Concurrent growth-step cap** — bound how many `EnsureMaterialized` growth
  steps can run at once regardless of how many items get touched
  simultaneously (guards against the same failure mode as the past
  full-domain-enumeration incident — `graceful-restart-path.md`, memory
  `feedback_no_find_on_mount`).

## Observability

- Extend the `fetch` stats event: `source: "region-hit" | "region-wait" |
  "region-new"` (which path `content.ensure` took).
- New `prefetch` stats event kind: region created / extended / merged / evicted,
  for `tools/statsview.sh`.

## Testing

- Go (`gokopiafp/session`):
  - Sequential reads collapse to few `object.Reader` round trips once a
    region is ahead of the requester.
  - Two seeks far apart create two independent regions; a later seek that
    lands between them, once both have grown enough, triggers a merge.
  - `objectID` mismatch discards a region list instead of serving stale
    bytes.
  - Reconcile trims a region list to match a truncated (crash-interrupted)
    sparse file.
  - A region stops growing exactly at the 64 MiB window (or file bounds);
    resuming access past its edge triggers exactly one more bounded step.
  - The 65th resident item evicts the least-recently-served one (file
    deleted, bbolt row dropped, in-flight growth cancelled); the file-count
    cap and the concurrent-growth-step cap are both enforced under load.
- Swift (`app/KopiaExtensionTests`, fake FFI): `fetchPartialContents`
  reports the full returned region (not just the request) in its `NSRange`;
  dirty items never call `content.ensure`.

## Implementation order

1. ✅ Go: `prefetch` bbolt db (own file, not a `store.bbolt` bucket — see
   Storage layout) + sparse-file directory + region-list type (load/save,
   merge, contains, completeness check). `gokopiafp/prefetch/region.go`,
   `region_test.go`.
2. ✅ Go: `Cache.Ensure` — fast path (serve from existing regions) and
   growth, together (split into fast/slow paths within one method rather
   than two separate passes). Unit tests for region math
   (merge/contains/completeness): `region_test.go`.
3. ✅ Go: growth step for the sequential-from-0 case, direct `pwrite` into
   the sparse file, persistence per growth step (not batched across steps —
   simpler than the store's drain queue, acceptable since growth is already
   I/O-bound). Tested against a fake `Reader` (`cache_test.go`) — growth is
   incremental, not window-capped (see Status note above). `growTo`/
   `growthTarget` in `cache.go`/`region.go`.
4. ✅ Go: random-seek case (symmetric window around offset) + region merge
   on convergence. `TestEnsureRandomSeekCreatesDisjointRegion`,
   `TestEnsureMergeOnConvergence`.
5. ✅ Go: reconcile-on-open + caps (resident file count/LRU via
   `container/list`, concurrency via a buffered channel semaphore).
   `TestReconcileDropsRegionsForMissingFile`, `TestFileCountCapEvictsLRU`.
6. ✅ FFI: added `content.ensure` to the `Manager.Call` switch
   (`gokopiafp/session/session.go`) + `opContentEnsure`
   (`gokopiafp/session/ops.go`) — no C symbol change. End-to-end against the
   P0 fixture: `gokopiafp/session/content_ensure_test.go`.
7. ✅ Swift: wired `fetchPartialContents`/`fetchContents`
   (`app/KopiaExtension/Extension.swift`) to `DomainSession.ensureMaterialized`
   + `cloneForCompletionHandler` (`DomainSession.swift`) for clean items;
   dirty items keep the pre-existing direct-read path unchanged.
8. ✅ Stats: `stats.PrefetchEvent` (`gokopiafp/stats/stats.go`) +
   `tools/statsview.sh prefetch`.
9. ✅ `runbook.md` updated: §0/§1 (container layout, isolation rationale),
   §2 (diagnosing section cross-reference + a `log show` throttling gotcha
   found while measuring this), §5 (stats kind), §7 (op count note).
10. ✅ **Done (2026-08-05), against a real domain** (`KopiaBrowser-verify`,
    freshly re-populated after the `fileproviderd-runs-forever.md` incident).
    `tar xzf pi-game-boy.tgz` — the exact fixture from the original
    diagnostic (`fetch-contents.md`) — collapsed from **1,793
    `fetchPartialContents` calls / 19.7 minutes** to **1 call / 158 ms**:
    ```
    fetchPartialContents start item=i215 requested=[0, 10240) align=16384
    fetchPartialContents done ... aligned=[0, 16384) region=[0, 29831046) elapsed_ms=158
    ```
    A request for the first 16 KB was answered with the whole file's region;
    `fileproviderd` took the generous response at face value and never asked
    again — exactly the mechanism this design is built on, confirmed live,
    not just in unit tests. Separately, a 132-file bulk read in the same
    session showed all `"op":"new"` / zero `"op":"hit"` in the prefetch
    stats (each file touched exactly once, so nothing to collapse) and 70
    LRU evictions once resident files exceeded the 64-file cap — both
    expected, correct behavior for a touch-once access pattern, not a
    regression.
