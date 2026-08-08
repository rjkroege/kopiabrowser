# KopiaBrowser performance-improvement backlog

Candidate improvements identified while diagnosing a stalled upload over a slow
network backend (`rjkroege@adaskin:/a`), where a debounced snapshot hashed 44
files in ~276 s. None of these change behavior on their own; they reduce lock
contention and shorten the upload window. Ordered by effort/risk (cheapest,
safest first). Related invariant is documented in `design.md` §5.2.

**Status (2026-07-14): all three implemented.** #1 as a store guard test; #2 by
moving the CommitSnapshot delta unlink outside the lock (with a reconcile
`cleanup` result); #3 as the content-freeze/captured-generation correctness fix
(#3a) plus the separate read/upload handles (#3b). The subsections below are the
original spec.

## 1. Keep the store-lock-vs-kopia invariant explicit

**Observation.** The store's in-process mutex (`store.Store.mu`) and its bbolt
transactions are never held across a kopia call: the write path stages delta
content with the mutex released, the drain commits bbolt batches with it
released, and the upload overlay reads the store through ordinary
`Get`/`ChildrenOf`/`TombstonesUnder` calls that each lock and unlock. The
`store` package imports kopia only for `EntryType` constants and makes no kopia
calls. This is what keeps a minutes-long `Upload` from blocking
FileProvider-facing store access.

**Proposal.** Pin the invariant so a future change can't silently regress it:

- Documented in `design.md` §5.2 ("Lock discipline").
- Add a guard test asserting the `store` package's only kopia dependency is the
  `snapshot` constants import (e.g. parse its import set, fail on any other
  `github.com/kopia/kopia/...` import), or an equivalent lint check.

**Risk.** None — documentation plus a static assertion.

## 2. Move delta-file deletion out of the `CommitSnapshot` lock

**Observation.** `store.CommitSnapshot` holds `store.Store.mu` across per-item
`os.Remove` of released delta content (O(modified) local filesystem operations,
not kopia). While not a kopia call, it is the one place where non-trivial work
runs under the store mutex, briefly blocking FileProvider store reads right
after a snapshot.

**Proposal.** Under the lock, apply the metadata updates and collect the paths
of delta files to release; perform the `os.Remove` calls after releasing the
mutex. Deleting delta content strictly after the record no longer references it
preserves the crash-safety ordering (KV may lag, never lead — `design.md` §5.1);
a crash between the metadata commit and the unlinks leaves orphaned delta files
that the open-time reconcile pass already handles.

**Risk.** Low. Confirm the reconcile pass still classifies now-unreferenced
delta files as `orphan`/cleanup rather than re-marking them dirty.

## 3. Separate read and upload repository handles

**Observation.** The real cause of the ~276 s upload is not a database lock but
the **single shared kopia repository handle** (`gokopiafp.Repo.rep`).
Reification (`fetchContents`/`fetchPartialContents` → `ReadFile`) and snapshot
creation (`CreateSnapshot` → `WriteSession` → `Upload`) run concurrently on that
one handle, so previews contend with the in-flight upload for the handle and the
backend, stretching the upload window (which in turn widens the debounce
coalescing window that Task A now covers).

**Proposal.** Give the session **two handles**: a dedicated read handle for
reification/enumeration and a separate upload handle for snapshot creation.
Concretely, `gokopiafp.Repo` (or the session) opens the repository twice —
`repOpenRead` for `ReadFile`/`ReadDir`/`ManifestRoot`/`LatestSnapshot` and
`repOpenUpload` for `WriteSession`/`Upload` — so a long upload no longer blocks
or is blocked by content reads. kopia's own repository locking makes concurrent
handles against the same repo safe; the two handles are refreshed/closed
together on `repo.close`.

**Correctness — must be tested.** With independent handles, a file can be
**mutated locally while its upload is in progress**:

- The overlay for a snapshot is built from the store's dirty set at upload start
  (`BuildOverlay`), reading dirty file bytes from the delta content area
  (`<itemID>.<generation>`). If the user edits that same file mid-upload,
  `UpdateContent` writes a **new** generation file and bumps `rec.Generation`; it
  must **not** truncate or overwrite the generation the in-flight upload is
  reading, and the delta GC in `CommitSnapshot` must release only the generation
  that was actually snapshotted — leaving the newer generation intact and the
  record still dirty so the next (coalesced) snapshot captures it.
- Add a test that: starts a snapshot of a dirty file, mutates that same file
  locally before the upload completes, and asserts (a) the completed snapshot
  contains the *pre-edit* content, (b) the record is still dirty afterward with
  the newer generation, (c) the newer delta generation was not deleted by the
  first snapshot's GC, and (d) a following snapshot captures the *post-edit*
  content. This is the concurrency case the shared-handle design never exercised
  because reads and uploads were effectively serialized on one handle.

**Risk.** Medium — introduces genuine read/write concurrency against the delta
store and the repo. The generation-based delta naming already anticipates this
(content is addressed by `itemID.generation`), but the interaction with
`CommitSnapshot`'s GC and the store's dirty bookkeeping must be verified under
the test above before enabling.

## 4. Read-ahead prefetch cache for sequential reification (read side)

**Status (2026-07-31): implemented.** `gokopiafp/prefetch/` (region math +
sparse-region cache), `content.ensure` op, and the `Extension.swift`/
`DomainSession.swift` wiring described below are in place, with unit tests
(`gokopiafp/prefetch/*_test.go`), an end-to-end test against the P0 fixture
(`gokopiafp/session/content_ensure_test.go`), and `-race`-clean concurrency.
The design that shipped matches the "Revised design" below with one
implementation refinement over the write-up: growth is **incremental and
open-ended**, not capped/re-fetched at a fixed window — see
`fetchPartialContents.md` for the as-built details (bounded-file-count cache,
directory-of-sparse-files model, 64 MiB growth increments, direct `pwrite`
into the sparse file). **Full test suite green as of 2026-08-04**: Go
`-race`-clean, `make test-swift` (102/102), `make test-swift-app` (21/21,
2 intentionally skipped) — see `fetchPartialContents.md`'s verification-state
note for the two real fixes the live Swift run surfaced (an empty-file
request bug, and a pre-existing test asserting the old exact-range contract
this feature deliberately supersedes). **Live end-to-end confirmation done
(2026-08-05)**: `tar xzf` on the exact original fixture against a real
domain collapsed from 1,793 `fetchPartialContents` calls / 19.7 min to
**1 call / 158 ms** — see `fetchPartialContents.md` implementation-order
step 10 for the full numbers. All implementation-order steps now complete.

**Observation (2026-07-31, diagnosed via `Extension.swift`'s per-request
`elapsed_ms` logging plus the Go-side `fetch` stats event — see `runbook.md`
§2 "Diagnosing per-request overhead").** `tar xzf` against a de-reified
28.4 MB fixture (`pi-game-boy.tgz`) took **19.7 minutes** (24.7 KB/s
effective throughput) over 1,793 `fetchPartialContents` calls, each pulling a
16–32 KB aligned block. Breaking down the ~659 ms average per-block cycle:

| Stage | Median | Share |
|---|---|---|
| Go-side kopia repo read (`Session.readContent`) | ~8 ms | ~1% |
| Swift `fetchPartialContents` full round trip (item.get + scratch file + read) | ~27 ms | ~4% |
| Gap between our `done` and the next `start` | **~640 ms** | **~95%** |

The gap was measured stable (median 638–643 ms) across four consecutive
5-minute windows spanning the whole run — not a warm-up transient, not GC,
not backend jitter. It occurs entirely **before our `fetchPartialContents`
"start" log line fires**, i.e. it is dead time in `fileproviderd`/the kernel
between one completed request and the next one being issued, outside
`Extension.swift` and `gokopiafp` entirely. **Our own code is not the
bottleneck** — it is fast and consistent (one 5.245 s outlier aside, out of
1,793 calls). This is the read-side counterpart to the write-side finding in
§3 above: there, the shared repo handle was the real constraint; here, it's
an external per-request round-trip cost we cannot shorten directly, only work
around.

**Proposal — revised 2026-07-31 per Apple DTS guidance.** An in-memory
read-ahead buffer (the original draft of this section, kept in git history)
would have hidden the ~640 ms gap behind each request but still paid it once
per request — 1,793 gaps become 1,793 background reads instead of 1,793
blocking ones, which helps but doesn't attack the request *count*. A thread
on the Apple Developer Forums, **"NSFileProviderPartialContentFetching and
high-latency API calls"** (Stef120569, Jan 2026; answered by Apple DTS
engineer Kevin Elliott), covers close to this exact scenario — a backend
where each `fetchPartialContents` round trip is expensive and sequential
readers (`dd`, Finder copies) end up issuing far more of them than
necessary — and gives the actual documented answer:

> "You should probably treat `NSFileProviderPartialContentFetching` as a tool
> that helps get data to the calling application more quickly, **not as a
> firm API contract** that you will ONLY retrieve the specific byte range it
> requested... you're allowed to return ranges larger than the requested
> range (including the entire file)... start downloading to a specific file
> and respond to content requests by returning **clones** of that same file
> as you fill out its contents."

`fetchPartialContents(for:version:request:minimalRange:aligningTo:options:completionHandler:)`
— the signature `Extension.swift` already implements — is built for exactly
this: `minimalRange` is a *floor*, not a target, and the completion handler's
`NSRange` out-param is free to report more than was asked, up to the whole
file. Our current implementation (`Extension.swift:212-270`) doesn't use
that freedom — it aligns the request outward by `alignment` and returns
exactly that, which is why the request count tracked the file size 1:1
(1,793 requests for a 1,793-block file) instead of collapsing.

**Revised design — attack the request count, not just the per-request cost:**

- **Where:** Swift only (`DomainSession.swift`/`Extension.swift`). No FFI or
  Go changes needed — `session.read(itemID:offset:length:into:progress:)`
  already does exactly the sequential chunked pull this needs (4 MiB chunks
  via `KopiaFFI.read`, §above measured at ~8 ms/32 KB ≈ 4 MB/s+ once it isn't
  gated by fileproviderd's per-request cadence). This is a lower-risk
  revision than the original draft: no new Go state, no rebase-invalidation
  logic on the Go side, no FFI protocol change.
- **Mechanism:** a small per-domain dictionary in `DomainSession`,
  `itemID → ReifyEntry { objectID, cacheFileURL, bytesReady, done, task }`.
  - On the **first** `fetchContents`/`fetchPartialContents` for an item (no
    entry, or the existing entry's `objectID` doesn't match the item's
    current one — see invalidation below): allocate a persistent-for-this-item
    cache file (a `makeScratchFile`-style URL that isn't deleted after one
    response) and start a background task calling the existing
    `session.read(itemID:offset:0, length: ffi.size, into: cacheURL,
    progress:)`, sequentially, from the file's start. `bytesReady` tracks
    `progress.completedUnitCount` as it climbs (KVO or a callback — the
    `Progress` object already carries this signal).

*return the in-progress file via clone* do that as soon as the file contains the desired byte range.*

*there needs to a per-partial-file book-keeping structure*

*this needs to be persisted to the store so that sparse files are either populated
further over time or de-reified on disconnecting the domain.*

*the book-keeping requires a list of materialized regions*

*start an async go-routine to finish downloading a file when it's partially
materialized*

  - Each `fetchPartialContents(start, end)` call: if `end <= bytesReady`
    already (steady state, once the background download is running ahead of
    the caller — the common case, since our own read throughput comfortably
    outpaces a caller gated at one request per ~640 ms+30 ms), respond
    **immediately** with an APFS clone of the cache file
    (`FileManager.copyItem` clones rather than byte-copies on same-volume
    APFS) and report `NSRange(location: 0, length: bytesReady)` — generous,
    not just `[start, end)` — so fileproviderd doesn't come back and ask
    again for bytes we've already got. This is the mechanism that collapses
    request count: once the background download is a few requests ahead, the
    system stops needing to ask for most of the file at all.
  - If `end > bytesReady` (background download hasn't caught up yet — startup
    or a fast caller), wait on it up to `end`, same as today's blocking
    behavior, then respond the same generous way.
  - `fetchContents` (whole-file materialize) just waits for `done` and clones
    the finished cache file, piggybacking on the same entry a concurrent
    `fetchPartialContents` may have already started (e.g. Finder + Quick Look
    on the same item).
- **Non-sequential fallback — keep today's behavior:** if `start` is far
  beyond `bytesReady` (a real seek, e.g. Quick Look scrubbing to 90% of a
  large file, not just staying ahead of a slow sequential download), skip
  waiting on the background download and fall back to exactly today's direct
  `[start, end)` ranged read into a throwaway scratch file. This preserves
  Q6's original goal (design.md §6 — cheap preview of media files without
  full materialization) for genuinely random access; the background-download
  path only kicks in for access that's actually sequential-ish.

*make a sparse file in a true seek situation*. Download a chunk starting
at the desired offset, grow it forward (i.e. upwards file offset) to half the
chunk size. then grow it backwards (i.e. backwards towards file offset 0)

- **Scope/safety:**
  - Only for **clean** content (design.md §5.2); dirty/locally-edited items
    keep using the existing delta-area path untouched.
  - Key cache entries by `(itemID, ObjectID)` so a rebase that advances an
    item's base (`session.rebaseToLatest`, design.md Q3) invalidates the
    entry — mismatch discards the stale cache file and starts a fresh
    download rather than ever cloning stale bytes.
  - **Size cap:** only pursue the full-file background download for items
    under a size threshold (e.g. a few hundred MB); above it, always use the
    direct ranged-read fallback. The forum's own motivating case was a 2.8 GB
    file — background-downloading the whole thing on first touch isn't free
    disk-wise, and isn't what this project's own use case (Q6: "digital media
    assets," where partial/ranged reads of large files are an explicit
    requirement, not just an optimization) wants for very large files.

*assume 64mb "blocks" (make the amount configurable -- we ought to tune
it based on latency properties of the backing repo). in the context of a true
random seek, read 32mb from seek point on and 32mb from seek point back.

  - **Concurrency cap + LRU eviction** across items: bound how many
    background full-file downloads and resident cache files can be live at
    once, cancelling/evicting the least-recently-served entry over the cap.
    This project has already been burned once by uncontrolled full-domain
    enumeration (the `enumerator(for:)`/reconciliation incident behind
    `graceful-restart-path.md`) and has a standing rule never to `find`
    recursively across the mount (memory `feedback_no_find_on_mount`) — an
    *unbounded* "download whatever gets touched" policy would be the same
    failure mode in a new place (e.g. Spotlight or a `find` touching many
    items would fan out into many uncapped full-file background downloads).
    The cap is load-bearing, not a nice-to-have.

*I see no need to not let there be multiple sparse files (i.e. partially downloaded)*
*you need to explain this better*

- **Observability:** extend the `fetch` stats event with a
  `source:"cache-clone"|"background-wait"|"direct-range"` field so
  `tools/statsview.sh <log> fetches` shows which path served each request —
  proves the request-collapse is actually happening (expect most of a
  sequential `tar` run to show `cache-clone` after the first handful).
- **Testing:** in `app/KopiaExtensionTests` (fake FFI, per design.md §9.3) —
  (a) a sequential read pattern across many small requests results in far
  fewer than one `session.read` invocation per request once the background
  download is ahead; (b) the returned `NSRange` on a cache-clone response
  covers more than the request when more is ready; (c) a request far ahead
  of `bytesReady` takes the direct-range fallback and never blocks on the
  full download; (d) an object-ID change between two calls for the same item
  discards the stale cache entry rather than cloning it; (e) dirty items
  never enter this path; (f) the size cap and the concurrency/LRU cap are
  both enforced.

**Risk.** Medium — new per-item state and a background task in
`DomainSession`, but no FFI/protocol change and no `gokopiafp`/store
involvement at all (unlike the original draft). Main risks are the two caps
above (size threshold, concurrency/LRU) being wrong in practice — start
conservative and tune against real usage via the new stats field.
