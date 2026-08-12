# Kopia-repository-backed indexing: implementation plan

Status: **implemented and unit-tested (2026-08-06); Step 0's call-volume
decision gate answered live (2026-08-11) — `item.get`, not `dir.enumerate`,
dominates a real storm, so this plan does not address that storm's
dominant cost.** Answers `open-work.md` issue 4 ("still queued —
kopia-repository-backed indexing"). Written after reading the existing
`store`/`session`/`rebase` code rather than starting from the original
design-doc sketch, because the store described in `design.md` §5.1 already
exists (P1/P2 shipped) — the gap is narrower and more concrete than "build
an index from scratch."

**What's done:** Steps 0–6 below are implemented, `go test ./...` is green
(including three new/extended test files), and `runbook.md` is updated.

**Live verification attempt (2026-08-06, against `KopiaBrowser-verify`):**
rebuilt and gracefully reloaded the running extension twice in quick
succession — once via `fileproviderd`'s own initiative (it noticed the
rebuilt bundle on disk and relaunched `Provider` unprompted, a live data
point for `fileproviderd-runs-forever.md` open question 4), once via our
own `disconnect(.temporary)`/`reconnect()` reload. Neither triggered a
`stream reset` or a reconciliation jump (`+ reconciliation` stayed flat —
1067 entries at reload, 1352 roughly 3.5 hours later, consistent with
ordinary small growth, not a storm). No storm occurred in this window, so
**the fix's storm-mitigation benefit was not exercised live** — confirmed
correct against unit/scale tests only, not yet against a real incident.
Two concrete things this run did confirm live:
- The new code is genuinely running (`item(for:)`/`dir.enumerate` format
  strings present in the loaded binary; `stats.OpEvent` lines appearing in
  `extension-stderr.log`).
- Under **normal** (non-storm) operation, most repeat browsing of an
  already-visited directory never reaches `dir.enumerate` at all — macOS's
  own local materialized-placeholder cache answers it first. A live `ls` of
  an already-browsed directory produced zero extension log activity. This
  means the store-level cache this plan adds is specifically a second line
  of defense for when *that* OS-level shortcut is bypassed (a
  reconciliation/stream-reset), which is exactly why it couldn't be
  observed hitting live here — nothing forced that bypass during this
  window. All 18 `dir.enumerate` calls logged in the ~50 minutes after
  reload were `source:"repo"`, and cross-referencing against
  `enumerator(for:)`'s os_log lines is consistent with those being distinct,
  first-time-visited directories (normal browsing), not repeats — i.e., not
  evidence against the fix, just no opportunity to see a hit.
- Side finding, unrelated to this work and not caused by it (present in the
  very first dump taken before any rebuild/reload): a persistent
  `.snapshots` item stuck retrying `update-item` with `FP -1005 "The file
  doesn't exist"`, throttled and retrying roughly every 30 min, `count:16`
  and climbing. Flagged for separate investigation, not fixed here.

**Live verification, take two (2026-08-11, `KopiaBrowser-verify`, a real
storm this time):** a routine graceful reload (`--reload-domains`, for
unrelated work) landed on a domain already mid-reconciliation, giving Step
0's decision gate its first real data:

- `fileproviderctl dump` showed `stream reset: yes` and a large,
  **growing** `+ reconciliation (N entries)` count — 107,717 entries in one
  sample, 129,205 about ten minutes later (`total-indexable-count` in the
  same domain's `+ indexer:` block moved identically, 107,718 → 129,205).
  Not yet known whether it was still climbing or about to turn over;
  treat as "large and active," not "about to finish."
- The extension log (`logs/extension-stderr.log`, one continuous file since
  design.md's "no rotation" — it currently spans 2026-07-29 through
  2026-08-11, 484,706 lines / 27.7 MB) gave the call-volume answer
  directly: **`item.get` 23,947 vs `dir.enumerate` 3,314 (repo) — item.get
  dominates by roughly 7:1.** That resolves Step 0's gate: this is the
  **"`item.get` dominates instead"** branch, not the branch this plan was
  written for. Per the gate's own text, steps 1–5 still make the
  `dir.enumerate` calls that do happen cheaper, but they do not touch the
  dominant cost of this storm.
- `dir.enumerate` showed **0 cache hits out of 3,314 calls** in that log —
  but this is not evidence against the cache, and isn't the "confirm a
  second full enumeration hits cache" check the acceptance list still
  wants. The live domain's own store directory
  (`$CONTAINER/domains/BEF7A451-…/`) has an mtime of **2026-08-05 19:34**,
  distinct from and much newer than seven other, currently-unregistered
  domain-store directories left over in the same container (all dated
  mid-July) — i.e. this domain generation's store is freshly created, so
  every record's `EnumeratedObjectID` starts empty and *nothing* in this
  window could have hit the cache yet regardless of whether it works. The
  daily line-count in the shared log is consistent with a fresh-domain
  cold-start too: heavy on 07/31 and 08/03 (134k/136k lines — an earlier,
  different domain generation), then quiet 08/06–08/10 (688–1,061
  lines/day), then busy again today, 08/11 (28,307 lines so far) — i.e.
  this generation's first real pass over the tree appears to still be
  running now, not repeating a prior one. The cache's live hit path
  remains unexercised; re-check once this domain has looped over the same
  already-enumerated directories a second time within this store's
  lifetime.
- Actionable follow-up, per the gate's own pre-written contingency: *why is
  `item.get` — already a pure `s.st.Get`, no repo round trip, no batching
  interface to exploit — the dominant call volume under this storm?*
  Candidates not yet distinguished: lock contention on the store under
  concurrent reconciliation load, or `fileproviderd`'s own per-item pacing
  (the `⧗throttling` markers are still present in `dump`) independent of
  how fast the extension itself answers. This is now the live open
  question, not "wait for a storm to happen."

**What's still not done:** the acceptance list's "second full enumeration
hits cache" check specifically — this storm answered the call-volume half
of Step 0 but couldn't exercise the cache-hit half, for the reason above.
The instrumentation (`stats.OpEvent`, `tools/statsview.sh opcalls`, the
`item(for:)` log line) is confirmed working end-to-end against the live
extension, including through a real storm now, not just a quiet window.
Treat this plan as "correct and covers the `dir.enumerate` cost path, and
doesn't break the graceful-reload mechanism, and confirmed *not* to be
what a real storm's dominant cost needs" — the `item.get` question above is
the next thing to chase, not an extension of this plan's scope.

Files touched:
- `gokopiafp/store/store.go` — `Record.EnumeratedObjectID` field, `MarkEnumerated`
- `gokopiafp/store/store_test.go` — `TestMarkEnumeratedRoundTripsThroughReopen`
- `gokopiafp/session/ops.go` — `opDirEnumerate` cache gate, `OpEvent` recording in both ops
- `gokopiafp/session/fakerepo_test.go` — `readDirCallCount` call-counting on `fakeRepo`
- `gokopiafp/session/enumerate_cache_test.go` (new) — core regression + `OpEvent` test
- `gokopiafp/session/enumerate_cache_scale_test.go` (new) — 2000-directory replay scale test
- `gokopiafp/rebase.go` — `MarkEnumerated` after `rebaseDir` (root + recursive)
- `gokopiafp/rebase_fake_test.go` — `TestRebaseMarksChangedDirectoriesEnumerated`
- `gokopiafp/stats/stats.go` — `OpEvent` type
- `app/KopiaExtension/Extension.swift` — `item(for:)` log line (Step 0 point 2)
- `tools/statsview.sh` — `opcalls` query
- `runbook.md` — §0 (storm diagnostic pointer), §4 (`enumeratedAt` field), §5 (`op` kind + `opcalls`)

## The actual gap

The bbolt store (`gokopiafp/store`) already persists every item FileProvider
has ever seen, keyed by a stable itemID, with `items` and `children` buckets
that survive process restarts. `item.get` (`opItemGet`,
`gokopiafp/session/ops.go:295`) is already index-only: a pure `s.st.Get`
call, zero repo round trips. So the store is doing its job for point lookups.

`dir.enumerate` (`opDirEnumerate`, `gokopiafp/session/ops.go:376`) is not.
Every call — including a call for a directory the store has already fully
listed before — does:

```go
if rec.Base != nil {
    children, err := s.repo.ReadDir(ctx, rec.Base)   // ← live kopia read, every time
    ...
}
```

`s.st.ChildrenOf(a.ItemID)` (already-known children, purely local) is merged
in first, but the `ReadDir` call still runs unconditionally to discover
children the store doesn't know about yet. On a directory that was already
completely registered on a previous enumeration, this call returns
information the store already has — it exists solely to catch new external
content, at the cost of a full repo round trip on *every* re-enumeration,
forever.

This is exactly the shape of the two reconciliation-storm incidents in
`open-work.md` issue 4 / `fileproviderd-runs-forever.md`: `fileproviderd`
re-drives `enumerator(for:)` (→ `dir.enumerate`) for every directory in the
domain, and each one currently pays a live, possibly-remote (Storj) kopia
round trip regardless of whether anything changed. At ~7 items/sec
(throttled by `fileproviderd` itself, confirmed via the `⧗throttling`
markers in `fileproviderctl dump`), the bottleneck is round-trip *count*,
not per-call latency — so the fix is to stop re-paying those round trips for
directories the store has already fully materialized, not to make them
faster.

`Rebase` (`gokopiafp/rebase.go`) already relies on the same content-addressed
guarantee for a different purpose: "an unchanged directory ObjectID prunes
its whole subtree" (`rebaseDir`, the `if !changed { continue }` branch at
`rebase.go:161`). `dir.enumerate` can use the identical guarantee: if a
directory's `Base` ObjectID is unchanged since the last time it was fully
listed, nothing under it needs a fresh `ReadDir`.

## Design

Add one field to `store.Record`:

```go
EnumeratedObjectID string `json:"enumeratedAt,omitempty"` // Base ObjectID this dir was last fully listed at
```

Semantics: for a directory record, `EnumeratedObjectID` is the ObjectID of
the `Base` DirEntry at the point every one of its base children was last
registered into the `children` bucket. Empty means "never fully listed" (the
zero value for old records too — see Migration below).

`opDirEnumerate` gains one check before calling `s.repo.ReadDir`:

```go
baseDE, err := gokopiafp.DecodeDirEntry(rec.Base)
...
if rec.EnumeratedObjectID != baseDE.ObjectID.String() {
    children, err := s.repo.ReadDir(ctx, rec.Base)
    ...
    // existing registration loop, unchanged
    s.st.MarkEnumerated(a.ItemID, baseDE.ObjectID.String())
}
// merge s.st.ChildrenOf(a.ItemID) as today — this already covers the
// skip-ReadDir case, since every base child was registered as a store
// child the last time ReadDir ran for this ObjectID.
```

`rebaseDir` (`gokopiafp/rebase.go:76`) gets the same one-line addition right
after it finishes reconciling a directory's children against `newChildren`
(which is, functionally, the exact same work `ReadDir` + the registration
loop does): `st.MarkEnumerated(dirID, newDE.ObjectID.String())`. This means a
directory that was just fast-forwarded by a poll-triggered `Rebase` is
*also* immediately skip-eligible on the next `dir.enumerate` — a
reconciliation storm that happens to land right after a rebase doesn't re-pay
for content the rebase just walked.

No new bucket, no new store lock discipline: `EnumeratedObjectID` rides
inside `Record`, in the same `items` bucket, written by the same
`putRecordLocked` path everything else uses. Correctness falls entirely out
of content-addressing: `Base` only changes when `AdvanceBase` runs (external
rebase) or `Register`/`Hydrate` create a fresh record, and neither of those
touches `EnumeratedObjectID`, so a stale marker naturally stops matching the
moment there's anything new to find, and the next `dir.enumerate` pays for
exactly one fresh `ReadDir` — no explicit invalidation code needed anywhere.

## Step 0 — confirm which op dominates before implementing (instrumentation done; live gate pending)

This plan only touches `dir.enumerate`. `item.get` (`opItemGet`) is already
index-only (a pure `s.st.Get`, no repo round trip) and has no batching lever
available even in principle: the public `NSFileProviderReplicatedExtension`
API exposes `item(for:request:completionHandler:)` as a strictly single-item
call, unlike `enumerateItems(for:startingAt:)`'s page/cursor interface. If
the ~7 items/sec throttle measured during the 2026-08-05 incident
(`fileproviderd-runs-forever.md`) is actually pacing `item(for:)` calls
rather than `enumerator(for:)`/`dir.enumerate` calls, this plan does not
address the dominant cost — it only makes an already-cheap op marginally
cheaper, while the real bottleneck (single-item, unbatchable, but *why is it
slow if it's already store-only?*) stays uninvestigated. This has to be
checked before claiming the plan fixes the incident, not after.

Today, nothing distinguishes the two at the log level with matching
resolution: `Extension.swift:468` logs every `enumerator(for:)` call, but
there is no equivalent line for `item(for:)`, and `session.go`'s op dispatch
(`session.go:366`, the `switch req.Op` block) has no call-count
instrumentation for either. Two independent, cheap ways to close that gap,
do both since they're nearly free and cross-check each other:

1. **Go-side op counters — done, one event type instead of a counter map.**
   Rather than a separate `map[string]uint64` + a `stats.get` aggregate,
   `stats.OpEvent{Op, Source}` (`gokopiafp/stats/stats.go`) is recorded once
   per `item.get` call and once per `dir.enumerate` call (tagged
   `source:"cache"`/`"repo"`), from `opItemGet`/`opDirEnumerate`
   (`gokopiafp/session/ops.go`) via the `s.rec` recorder already available on
   `Session`. This single mechanism answers both Step 0 ("which op
   dominates" — compare total `item.get` vs `dir.enumerate` event counts) and
   Step 4 ("cache hit/miss" — compare `dir.enumerate`'s `cache` vs `repo`
   sources) without adding a second instrumentation path. Deliberately *not*
   wired into `stats.get`'s aggregate: `gokopiafp/stats/stats.go`'s own
   package comment already states that aggregation is unbuilt pending the
   app-UI dashboard and "does not live here" — adding a counter map would
   have duplicated deferred work the codebase already chose not to build yet.
   `tools/statsview.sh opcalls` reads the resulting log lines (§5 below).
2. **Swift-side log line for `item(for:)` — done.** `Extension.swift`'s
   `item(for:)` now logs `item(for: <identifier>)` via `extLog.info`,
   matching the existing `enumerator(for:)` line, closing the log blind spot
   independent of the Go stats path.

**Decision gate — answered 2026-08-11 against a real storm** (see the live
verification entry above): **`item.get` dominates instead** — 23,947 calls
vs 3,314 `dir.enumerate` calls, ~7:1, in the same log window. So:

- ~~`dir.enumerate` dominates call volume → proceed with steps 1–5 below as
  designed; they directly address the dominant cost.~~ Not what was
  observed.
- **`item.get` dominates instead** → steps 1–5 still help (any
  `dir.enumerate` calls that do happen get cheaper) but don't touch the
  dominant driver, since `item(for:)` has no batching interface to exploit
  and is already store-only. The actionable follow-up is a
  separate investigation — *why is an already-local store lookup showing up
  as the throttled bottleneck?* (lock contention under concurrent
  reconciliation load? `fileproviderd`'s own per-item pacing regardless of
  extension-side latency, per the confirmed `⧗throttling` markers?) — not
  an expansion of this plan's scope, and not yet started.

## Implementation steps (all done, `go test ./...` green)

1. **`gokopiafp/store/store.go` — done.** Added `EnumeratedObjectID` to
   `Record` and `func (s *Store) MarkEnumerated(itemID, objectID string)
   error` (locked, mirrors `AdvanceBase`'s shape exactly: look up, mutate,
   `putRecordLocked`; no-op — not an error — on an unknown itemID, since a
   concurrent `Forget` racing an in-flight `dir.enumerate`/`Rebase` is
   possible). Test: `store_test.go`'s
   `TestMarkEnumeratedRoundTripsThroughReopen` — registers a directory, marks
   it enumerated, closes and reopens the store, asserts the field survives
   (bbolt persistence, not just the in-memory overlay), and asserts
   `MarkEnumerated` on an unknown ID is a silent no-op.

2. **`gokopiafp/session/ops.go` — done.** `opDirEnumerate` now decodes the
   directory's `Base` ObjectID and only calls `s.repo.ReadDir` when it
   differs from `rec.EnumeratedObjectID` (guarded against an empty ObjectID
   ever accidentally matching an unset marker); on a fresh `ReadDir` it calls
   `s.st.MarkEnumerated` afterward. Both branches record a `stats.OpEvent`
   (see Step 0 above). Regression tests in the new
   `gokopiafp/session/enumerate_cache_test.go`, against the existing
   `fakeRepo` test double (extended with a `readDirCallCount` counter in
   `fakerepo_test.go`):
   - `TestDirEnumerateSkipsRepoReadOnUnchangedBase` — enumerating the same
     unchanged directory three times costs exactly one `ReadDir` call. This
     is the core regression guard for the whole feature.
   - `TestDirEnumerateRecordsOpEvents` — asserts the logged stats line counts
     match (one `repo`, one `cache`) for a cold-then-replay pair.

3. **`gokopiafp/rebase.go` — done.** Added the `MarkEnumerated` call both at
   the root-level branch in `Rebase` and at the end of `rebaseDir`'s
   recursive-directory branch, right after each directory is fully
   reconciled against the new listing — functionally equivalent to what a
   fresh `ReadDir` + registration pass would have produced, so marking it
   there is exactly as safe as marking it in `opDirEnumerate`. Test:
   `rebase_fake_test.go`'s `TestRebaseMarksChangedDirectoriesEnumerated` —
   after a `Rebase` that changes both the root and a nested directory's
   ObjectID, asserts both records come out with `EnumeratedObjectID` set to
   their new ObjectID, and that the directory's `ReadDir` was called exactly
   once (by the rebase itself).

4. **Stats — done, folded into Step 2/Step 0's single `OpEvent`.** No
   separate cache-hit/miss counter type was added; `stats.OpEvent{Op:
   "dir.enumerate", Source: "cache"|"repo"}` already carries this
   information, keeping one instrumentation mechanism instead of two. See
   the Step 0 note above for why a second, `stats.get`-aggregated counter
   path was deliberately not built.

5. **Scale test — done, sized differently than originally sketched.** Rather
   than extending `gokopiafp/store/scale_test.go`'s raw-store 100k-item test,
   the scale test lives at the op layer
   (`gokopiafp/session/enumerate_cache_scale_test.go`,
   `TestDirEnumerateReplayTouchesNoRepoAtScale`) since that's where the
   behavior actually being fixed (`dir.enumerate`'s repo-call gating) lives —
   a pure-store test can't exercise `opDirEnumerate` at all. It builds a
   2000-directory × 5-file fake tree, walks it once (populating the cache),
   then replays the full walk and asserts the total `ReadDir` call count is
   unchanged. Rather than a panicking fake, it uses `fakeRepo`'s new
   `readDirCallCount` counter — an equally strong assertion (exact call
   count, not just "no panic") that's consistent with how the rest of the
   session test suite already verifies `fakeRepo` interactions. Runs in
   ~0.4s.

6. **`runbook.md` — done.** §4 (metadata store) documents
   `EnumeratedObjectID`/`enumeratedAt`; §5 (statistics log) documents the new
   `op` event kind and the `tools/statsview.sh opcalls` query
   (`tools/statsview.sh` itself gained the `opcalls` case); §0's
   reconciliation-storm paragraph now points at `opcalls` as the diagnostic
   for whether the cache is doing its job the next time a storm happens,
   replacing "wait and watch the entry count" with an actual signal.

## Migration / compatibility

Existing bbolt stores (every currently-registered domain, including
`KopiaBrowser-verify`) have no `enumeratedAt` key in their persisted JSON.
`encoding/json` decodes that as the empty string, which never equals a real
ObjectID string, so every directory's first post-upgrade `dir.enumerate`
correctly falls through to a real `ReadDir` (as it does today) and then
starts caching from that point on. No migration script, no version bump, no
backfill — the empty-string default is exactly "never enumerated," which is
true for these records under the new field's semantics even though it isn't
literally true for the domain's history.

## Explicitly out of scope (follow-on, not this change)

- **`.snapshots/<ts>/` historical browsing** (`gokopiafp/session/snapshots.go`,
  `enumerateHistorical`/`historicalItem`) has the identical unconditional
  `s.repo.ReadDir` pattern and would benefit from the same idea in principle.
  It is deliberately **not** covered here: design.md Q3 chose derived IDs
  (`hash(manifestID, path)`) for historical items specifically so they need
  **no store row** ("stable forever, no store row required" — §4). Caching
  their listings would need a separate structure (keyed by
  `manifestID+path`, immutable, evictable — history is read-only and never
  changes once a manifest exists) rather than reusing `store.Record`, and is
  a smaller, distinct piece of work. Worth doing if `.snapshots/` browsing
  ever shows up in a reconciliation-storm profile the way the mutable tree
  did — not yet confirmed either way.
- **`item.get` faulting from the repo when missing from the store**
  (`opItemGet` currently returns `CodeNotFound` for an unknown itemID; §4 of
  design.md describes "fault from repo if missing"). Unrelated to the
  round-trip-count problem this plan addresses — the store already has every
  ID `dir.enumerate` has ever handed out — and changing `item.get`'s
  not-found behavior is an orthogonal decision with its own tradeoffs. Not
  touched here.

## Acceptance

- [x] `go test ./...` green (`gokopiafp`, `gokopiafp/session`,
      `gokopiafp/store`, and siblings), including
      `TestMarkEnumeratedRoundTripsThroughReopen`,
      `TestDirEnumerateSkipsRepoReadOnUnchangedBase`,
      `TestDirEnumerateRecordsOpEvents`,
      `TestDirEnumerateReplayTouchesNoRepoAtScale`, and
      `TestRebaseMarksChangedDirectoriesEnumerated`.
- [x] `runbook.md` updated in the same change (step 6).
- [x] **Step 0's live decision gate — checked 2026-08-11 against a real
      `KopiaBrowser-verify` reconciliation storm.** Outcome: `item.get`
      dominates call volume (23,947 vs 3,314 `dir.enumerate` calls, ~7:1),
      not `dir.enumerate`. This plan is confirmed correct for the
      `dir.enumerate` cost path but confirmed **not** to be what this
      storm's dominant cost needs — see the live verification entry above
      for the follow-up question this opens (why does a pure store lookup
      dominate the throttled call volume?).
- [ ] Still open: confirm the cache's hit path live (not just in unit/scale
      tests). The 2026-08-11 storm couldn't exercise it — this domain
      generation's store was freshly created 2026-08-05, so every
      directory's `EnumeratedObjectID` started empty and the observed 0/3,314
      hit rate reflects a first pass, not a broken cache. Needs either a
      second full walk of the same tree within one store's lifetime, or the
      original plan: against a throwaway domain (never `KopiaBrowser-verify`
      — `runbook.md` §8), trigger a `Rebase` or reconnect and confirm via
      `tools/statsview.sh <log> opcalls` that a second full enumeration of an
      unchanged tree shows `dir.enumerate cache` dominating over
      `dir.enumerate repo`.
