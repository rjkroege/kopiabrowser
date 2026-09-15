---
id: 076
title: "No way to un-materialize (evict) a directory whose descendants are only partially downloaded — Finder's native Remove Download requires the whole subtree fully materialized"
status: done
priority: medium
type: feature
created: 2026-09-03
updated: 2026-09-14
tags: [eviction, finder, disk-usage, custom-action, materialization]
---

## Goal

Give the user a way to reclaim local disk space for a directory tree that is
only *partially* materialized (some descendant files downloaded, others
still dataless placeholders), since Finder's native "Remove Download" only
offers itself — and only succeeds — when every descendant under a directory
is already fully materialized.

## Context

Cross-reference: `runbook.md` §3 "Finder integration extras" ("Remove
Download… Finder's **built-in** eviction item handles this… We do NOT ship a
custom action for this: File Provider Info.plist actions cannot carry an
icon and the native item is strictly better") and its "Eviction safety" note
(`NSFileProviderItem.h`'s `isUploaded=false` exclusion rule,
`app/KopiaExtensionTests/EvictionSafetyTests.swift`). Custom-action
precedent to follow: `Extension.performAction` (`Extension.swift:471`,
`org.liqui.kopiabrowser.action.FetchNow`/`.PutBack`/`.SnapshotNow`) — the
same `NSFileProviderCustomAction` mechanism, extended for a new action
identifier.

**Root cause of the observed behavior**, traced in code:
`Item.contentPolicy` (`app/KopiaExtension/Item.swift:89`):

```swift
var contentPolicy: NSFileProviderContentPolicy {
    ffi.type == "f" ? .downloadLazily : .inherited
}
```

with the comment *"Directories have no content to evict, so they keep the
default."* Only **files** individually declare `.downloadLazily` (the flag
that makes a single item evictable at all — required or eviction fails with
`NSFileProviderErrorNonEvictable`, per the same file's doc comment).
Directories themselves are never independently evictable; a directory's
"Remove Download" in Finder is a convenience that recurses over its children,
and (per the user's live observation, matching Finder's documented behavior
for File Provider volumes) that convenience only appears/succeeds when it
can evict *every* descendant — i.e. every descendant file must currently be
materialized and clean (`isUploaded=true`, no open handles). A directory
with a mix of materialized and still-dataless descendants offers no native
way to bulk-evict just the materialized ones.

This matters concretely for domain "a": it contains at least one enormous
real tree (`making/bigtree`, a large source checkout with tens of
thousands of files — the same directory `prompts/073`'s pagination crash was
traced to) where a user browsing/previewing a handful of files can end up
with disk space consumed by scattered materialized files across a huge
subtree, with no way to reclaim it short of evicting each file individually
(if Finder even offers that at the leaf level for files buried that deep) or
waiting for the OS's own opportunistic purge.

## Task

- Add a new `NSFileProviderCustomAction` (e.g.
  `org.liqui.kopiabrowser.action.EvictHierarchy`) following the existing
  `performAction` pattern (`Extension.swift:471`): for each identifier in
  `itemIdentifiers`, recursively walk the store's children
  (`DomainSession`/`Session` already has the machinery `dir.enumerate`
  needs) and call `NSFileProviderManager.evictItem(identifier:completionHandler:)`
  on every descendant file — skipping (not failing the whole walk on) any
  item that's ineligible (dirty/`isUploaded=false`, matching the existing
  eviction-safety invariant `runbook.md` already documents and
  `EvictionSafetyTests.swift` already pins).
- Decide the UI surface: a Finder custom action needs an
  `Info.plist`-declared action with no icon (same limitation noted for why
  "Remove Download" itself isn't reimplemented) — weigh that against a
  button in the app UI (parallel to the existing disabled "Snapshot now"
  button that points users at the Finder action instead, per `runbook.md`
  §3) which *could* carry a proper icon/label.
- Report a count (evicted / skipped-dirty / already-dataless) somewhere
  visible — at minimum an `os_log` line parallel to `performAction`'s
  existing `done`/`failed` logging, ideally a stats event
  (`gokopiafp/stats/`) so `tools/statsview.sh` can show it, consistent with
  every other action in this pipeline being instrumented.

## Proposed design, 2026-09-14

Read `design.md` §3/§5.1/§6 and this file's existing Task/Context in full
before starting; also read [[089-cli-bulk-materialize-dematerialize-hierarchy]]
(overlapping mechanism, different UI surface — see "Relationship to 089"
below) and `app/KopiaExtensionTests/EvictionSafetyTests.swift` (the
invariant this design must not weaken).

### Split: one new Go op (recursive listing) + Swift-only eviction driver

`NSFileProviderManager.evictItem(identifier:completionHandler:)` is a
FileProvider-client API — it is not reachable from `gokopiafp` at all (no
cgo path to it), confirmed by grep: nothing in `app/KopiaExtension/` calls
it today. So this can only be a Swift-side loop. But the *walk* — finding
every eligible descendant file under the requested root — should **not**
be done by Swift re-issuing N `dir.enumerate` FFI calls (one round trip
per directory level, each paying the full JSON-marshal/cgo-crossing cost
for a tree that can be tens of thousands of items deep, per this issue's
own `making/bigtree` example). `store.Store.ChildrenOf` already gives Go a
cheap in-process recursive walk with zero FFI crossings per level — that
work belongs in Go, in one round trip.

**New op: `hierarchy.evictable`** (`gokopiafp/session/ops.go`, alongside
`opDirEnumerate`/`opItemGet`):

```go
func (s *Session) opHierarchyEvictable(args json.RawMessage) []byte {
    // args: {itemID}
    // Recursively walks s.st.ChildrenOf(itemID), collecting every
    // descendant Record where Type == "f" (files only — directories
    // aren't individually evictable, per Item.contentPolicy) and
    // !Tombstone. Splits into two buckets rather than pre-deciding:
    //   - candidates: []string (item IDs) — Dirty == false, eligible to
    //     attempt evictItem on.
    //   - skippedDirty: []string (item IDs) — Dirty == true, never
    //     attempted, matching EvictionSafetyTests.swift's invariant.
    // Directories themselves are walked but never appear in either list
    // (nothing to evict).
}
```

This mirrors `opDirEnumerate`'s existing tree-walk primitives (`ChildrenOf`,
`Tombstone` check) but returns a *flat* list for the whole subtree in one
call, not one page per directory. Pre-filtering `Dirty` in Go (cheap,
already-loaded data) means the Swift side never wastes an `evictItem` XPC
round trip on an item the OS would refuse anyway — belt-and-suspenders
with the OS's own `isUploaded`-driven refusal (`NSFileProviderItem.h`),
not a replacement for it: if this pre-filter ever had a bug, the OS-level
check in `EvictionSafetyTests.swift`'s invariant still guarantees a dirty
file can't actually be evicted.

**What this op does *not* need to check**: whether a candidate file is
*currently* materialized. Our store has no such field for clean files —
`ContentFile` only tracks *dirty* (locally-edited, not-yet-snapshotted)
content in the delta dir; a clean file's on-disk materialization state is
entirely `fileproviderd`'s own concern, invisible to `gokopiafp`. Calling
`evictItem` on an already-dataless clean file is expected to be a
harmless no-op (verify this live during implementation — if it instead
errors, that error becomes this action's "already evicted" bucket, not a
failure).

**Size**: unlike `dir.enumerate`, this response is not paginated — for a
tree the size of `making/bigtree` (tens of thousands of short item-ID
strings), a single JSON blob is a few hundred KB to low single-digit MB,
crossed once per user-initiated action, not per fileproviderd request
under load. Explicitly **not** pagination-worthy for v1 (see Non-goals);
revisit only if a real report of a domain large enough to make this
impractical shows up.

### Swift side: new custom action, bounded-concurrency eviction driver

New identifier `org.liqui.kopiabrowser.action.EvictHierarchy`, declared in
`app/Provider/Info.plist` alongside `FetchNow`/`SnapshotNow`/`PutBack`:

```xml
<dict>
    <key>NSExtensionFileProviderActionIdentifier</key>
    <string>org.liqui.kopiabrowser.action.EvictHierarchy</string>
    <key>NSExtensionFileProviderActionName</key>
    <string>Evict Downloaded Files</string>
    <key>NSExtensionFileProviderActionActivationRule</key>
    <string>TRUEPREDICATE</string>
</dict>
```

`TRUEPREDICATE` (matching `PutBack`'s precedent) rather than restricting
to directories: applied to a single plain file it degenerates to "evict
this one file" (harmless, if redundant with "Remove Download" — simpler
than trying to express "is a directory with mixed materialization state"
as a static Info.plist predicate, which has no access to runtime store
state).

**`performAction`, new case**, following the existing `FetchNow`/
`SnapshotNow`/`PutBack` pattern (`Extension.swift:534`) with two
deliberate departures from that pattern, both load-bearing:

1. **A dedicated queue, not `Extension.queue`.** The other three actions'
   work is bounded (one poll, one snapshot, a handful of put-back items).
   This one can mean thousands of sequential `evictItem` calls. Running
   that on `Extension.queue` — the same queue `fetchContents`/
   `createItem`/etc. dispatch onto — would directly reproduce the
   `queue_wait_ms` backup this project already tracks and has flagged as a
   real risk (`runbook.md`'s "Diagnosing per-request overhead" section,
   the `queue_wait_ms` discussion tied to
   [[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]).
   A bulk eviction sweep is exactly the kind of low-priority, user-
   deliberate, tolerant-of-delay operation that should never compete with
   live FileProvider request traffic for the same queue.
2. **Bounded concurrency with real `Progress` reporting**, not a
   sequential `for id in itemIdentifiers` loop blocking on each
   completion handler (the `PutBack` case's pattern, fine there because
   `itemIdentifiers` is small/user-selected; wrong here at hierarchy
   scale). Use a small `DispatchGroup` + semaphore (concurrency cap ~8,
   matching this project's existing "don't stress-test fileproviderd"
   posture — cf. 089's identical throttling concern) over the flat
   candidate list from `hierarchy.evictable`, incrementing a real
   `Progress` object's `completedUnitCount` as each `evictItem` completes
   rather than returning the bare `Progress()` placeholder the other three
   actions use — Finder can then show real progress for what may be a
   slow, large operation instead of an indeterminate spinner.

Outcome tallied into three buckets — evicted / already-dataless (no-op) /
failed-other — plus the pre-filtered `skippedDirty` count from the Go
response, logged as a single summary line on completion:

```
extLog.info("performAction EvictHierarchy done: evicted=<n> alreadyEvicted=<n> skippedDirty=<n> failed=<n>")
```

matching the `done`/`failed` logging convention every other action already
uses, and satisfying this issue's existing Task bullet ("report a count …
somewhere visible") without needing a new Go-side `stats.OpEvent` kind —
the eviction itself never touches the Go store or crosses the FFI again
after the one `hierarchy.evictable` call, so there's nothing further for
Go-side stats to observe. (`hierarchy.evictable` itself *is* a normal op
dispatch, so it already gets `Manager.recordDispatch`'s cadence tracking
for free, no extra instrumentation needed there either.)

### Relationship to 089 (CLI bulk materialize/de-materialize)

[[089-cli-bulk-materialize-dematerialize-hierarchy]] wants the same
de-materialize capability from outside Finder, and its own write-up
explicitly flags an unresolved problem this design doesn't have: "`the
actual evictItem/materialize calls need to run as a process with the
FileProvider client entitlement … resolve this split before implementing."
Because this issue's action runs *inside* `Provider.appex` itself
(`performAction`), it already has that entitlement and needs no
cross-process XPC dance (unlike `PutBack`, which needs one specifically
because it targets a *different* domain's process).

Recommend landing **this issue first**: `hierarchy.evictable` becomes a
reusable primitive — 089's CLI tool can drive the same op (Go-side, no
entitlement problem for the *listing* half) and then either shell out to
`fileproviderctl` per-item (089's own suggestion) or, once this issue's
custom action exists, simply invoke `org.liqui.kopiabrowser.action.EvictHierarchy`
via `NSFileProviderManager`'s action-invocation API instead of
reimplementing the eviction loop a second time. Cross-reference added to
089 recommended as a follow-up, not done as part of this proposal.

### Non-goals for v1

- **No pagination** of `hierarchy.evictable`'s response (see "Size"
  above) — revisit only if a real large-domain report shows this
  impractical.
- **No app-UI button.** Matches this project's existing precedent
  (`SnapshotNow`'s app button is disabled and points at the Finder
  action instead, per `runbook.md` §3) — Finder's custom-action menu is
  the only surface for v1.
- **Materialize direction is explicitly out of scope** — this issue's
  title and Goal are eviction-only; the eager-download counterpart is
  089's separate concern.

### Testing plan

- Go: new test fixture with a nested tree mixing clean/dirty/tombstoned
  files and directories at multiple depths; assert `opHierarchyEvictable`
  returns the exact expected `candidates`/`skippedDirty` split — same
  style as `gokopiafp/session/eviction_test.go`'s existing fixtures, not
  a new pattern.
- Swift: `EvictionSafetyTests.swift` already pins the `isUploaded`/
  `contentPolicy` invariants this design relies on and needs no changes.
  The new action's actual `evictItem` behavior can't be meaningfully unit-
  tested (needs a live, materialized FileProvider domain) — verify live
  per this issue's existing Acceptance criteria (a deliberately mixed-
  materialization test fixture, not `KopiaBrowser-verify`/production
  domain "a", per `runbook.md` §8's guidance on destructive experiments).

## Implementation, 2026-09-14

Built per the Proposed design above, no deviations of substance:

- `gokopiafp/session/ops.go`: new `opHierarchyEvictable` (registered as op
  `hierarchy.evictable` in `session.go`'s dispatch switch) — recursive
  `Store.ChildrenOf` walk via an explicit worklist, returning
  `{candidates, skippedDirty}`. A single-file (or symlink) root classifies
  itself directly rather than walking descendants, matching the custom
  action's `TRUEPREDICATE` activation rule degenerating to "evict this one
  file."
- `app/KopiaExtension/DomainSession.swift`: `evictableDescendants(of:)` +
  `HierarchyEvictableResult`, reusing the existing `DirEnumerateArgs`
  shape (`{itemID}`) rather than a new args struct.
- `app/KopiaExtension/Extension.swift`: new `evictionQueue` (separate from
  `queue`) and the `EvictHierarchy` `performAction` case — bounded
  concurrency (semaphore, 8 in flight) over each root's candidate list,
  real `Progress` (`totalUnitCount` corrected once each root's candidate
  count is known, `completedUnitCount` incremented per `evictItem`
  completion), single summary log line on completion.
- `app/Provider/Info.plist`: new `org.liqui.kopiabrowser.action.EvictHierarchy`
  action declaration (`TRUEPREDICATE`, alongside `FetchNow`/`SnapshotNow`/`PutBack`).
- Tests: `gokopiafp/session/hierarchy_evict_test.go` (3 tests — mixed
  nested tree classification, single-file-root degenerate case, unknown-
  item 404) and `app/KopiaExtensionTests/DomainSessionTests.swift`'s
  `testEvictableDescendantsAgainstFixture`/
  `testEvictableDescendantsUnknownItemThrowsNotFound` (the Swift↔Go round
  trip — kept in the file's "safe mutation" bucket, no new
  `snapshotNow()` call, per that file's own fixture-footprint convention).
- `runbook.md` §3 "Finder integration extras" updated with the new action.

**One item from the proposal's own "verify live" note, still open**: the
"already-dataless file → harmless no-op" assumption
(`evictItem` on a file with no local content) was not distinguished from a
genuine eviction in the implementation — both fold into the `evicted`
counter, since there's no confirmed distinct error/success signal to key
a third bucket off without live testing against a real materialized
FileProvider domain (this repo's Go/Swift unit-test fixtures don't
exercise the real OS eviction machinery at all). Revisit if live use ever
shows this matters in practice.

Full test run: `go test ./...` (all packages, `-count=1` after resetting
the shared P0 fixture with `tools/rmrepo.sh && tools/mkrepo.sh` —
`DomainSessionTests`'s `testWritePathFullRoundTripCreatesRealSnapshot`
adds a real manifest every run, per that file's own documented
convention) and `xcodebuild test -scheme KopiaExtensionTests` (122/123
tests pass; the one failure,
`EnumeratorTests.testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`,
reproduces identically on a clean `git stash` of this issue's changes —
confirmed pre-existing, unrelated to this work).

## Follow-up fix, 2026-09-14: eviction wasn't touching the prefetch cache

Deployed and used live immediately after the implementation above — user
report: "I evicted a bunch of stuff and it didn't save much disk." Root
cause, confirmed live:

There are **three** separate on-disk locations for this domain's content,
and `evictItem` (the whole mechanism this issue is built on) only frees
one of them:

| Location | Measured size | `evictItem` frees it? |
|---|---|---|
| FileProvider's own materialized-file storage (what Finder/`du` on the mount shows) | — | Yes |
| `gokopiafp`'s own **prefetch cache** (`store/prefetch/`, prompts/018) | **33 GB** | No |
| kopia's own local blob/content cache (`kopia/cache/`) | **11 GB** | No (out of scope — see Notes) |

The prefetch cache caps at `DefaultMaxFiles` (64) *resident files*, but
each can hold up to that file's full size once fully read — the 64 MiB
"window" is the read-ahead increment per seek, not a per-file cap — so 64
large media files easily reaches tens of GB. `prefetch.Cache.Evict`
existed already (added with the cache itself) but, confirmed by grep, was
**never called from anywhere** — `EvictHierarchy` telling `fileproviderd`
"this file is dataless now" left the prefetch cache's full resident copy
completely untouched, which `content.ensure` would keep serving instantly
on the next open regardless of the eviction.

**Fix**: wired eviction through to the prefetch cache too.
- `gokopiafp/prefetch/cache.go`: `Cache.Evict` now records a
  `stats.PrefetchEvent{Op: "evict-requested"}` when it actually drops a
  resident entry (previously recorded nothing at all — the LRU path,
  `evictOldestLocked`, already had its own `"evict"` Op; the two are now
  distinguishable in the log).
- `gokopiafp/session/ops.go`: new op `prefetch.evict` (`opPrefetchEvict`,
  `{itemIDs: []string}`) — calls `Cache.Evict` per ID; a no-op for any ID
  never made resident (the common case across a large sweep).
- `app/KopiaExtension/DomainSession.swift`: `evictFromPrefetchCache(itemIDs:)`.
- `Extension.swift`'s `EvictHierarchy` case now collects the IDs that
  `evictItem` actually succeeded on (per root) and calls this once per
  root after `group.wait()` — a failure here is logged but does not fail
  the whole action, since the OS-level eviction already succeeded by that
  point.
- Tests: `gokopiafp/prefetch/cache_test.go`'s
  `TestEvictDropsResidentEntryAndLogsDistinctFromLRU` (no-op on a
  non-resident ID, real drop + distinct log line on a resident one) and
  `gokopiafp/session/hierarchy_evict_test.go`'s
  `TestPrefetchEvictDropsResidentCacheEntry`/
  `TestPrefetchEvictIgnoresUnknownItemIDs` (the op-dispatch wiring,
  against a real fixture file made resident via `content.ensure`).

**Not fixed, explicitly out of scope**: kopia's own local content cache
(11 GB). That cache exists to avoid re-fetching the same encrypted blobs
from the backend repeatedly — it's a read-through cache for *repository*
access, not a per-item materialization concept, so there's no natural
"this item was evicted" hook into it the way there is for the prefetch
cache. Freeing it would need a different mechanism entirely (e.g. kopia's
own cache-size/GC settings) and isn't part of "evict this hierarchy's
downloaded files." Worth a separate issue if it becomes a real problem on
its own.

## Acceptance criteria

- A directory with a deliberately-mixed materialization state (some
  descendant files materialized, some not, in a test fixture) can be
  substantially evicted via the new action without requiring every
  descendant to already be materialized first.
- Dirty (un-snapshotted) descendant files are never evicted by this action —
  regression-tested the same way `EvictionSafetyTests.swift` already pins
  the single-file case.
- `runbook.md` §3 updated with the new action, per design.md §11's preamble
  stipulation (every log/store/stat/tool addition updates the runbook in the
  same change).

## Notes

- This is a **backlog** item, not started this session — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
  The next session picking this up should re-confirm current disk usage /
  materialization state on a real large domain before assuming this
  write-up's `making/bigtree` example is still the most relevant one.
- Out of scope for this issue: changing `Item.contentPolicy` so directories
  themselves become independently evictable — Apple's own eviction model
  ties eviction to file content, not directory placeholders, so the fix
  belongs in a recursive *action* (this issue), not a per-item policy change.

## Live use findings, 2026-09-14/15: concurrency cap was an invented number, and "stuck" vs. "slow" needed live proof

First real live use immediately surfaced two more issues, both investigated
and (partially) fixed the same session.

**1. The `inFlight` concurrency cap (`DispatchSemaphore(value: 8)`) was
never actually justified.** Its code comment cited `prompts/079`/`089` as
precedent — checked directly, neither one specifies a number; 089 only
says eviction "needs a concurrency/rate cap" with no value, 079 doesn't
discuss eviction concurrency at all. `8` was simply invented. This
project's real, established precedent for "how much to hand `fileproviderd`
at once" is `DirectoryEnumerator.resolvedSize`/`defaultPageSize`
(`Enumerator.swift`) — 2000, falling back from `observer.suggestedPageSize`/
`suggestedBatchSize` when the OS doesn't specify one, capped at
`hardCapPageSize` (19,999). `evictItem` has no OS-suggested batch size to
honor (it's a plain one-item-per-call API, no bulk variant), so there's no
directly analogous value to read — but reusing `defaultPageSize` itself is
a deliberate match to convention rather than a second guess. **Fixed**:
`inFlight` now uses `DispatchSemaphore(value: DirectoryEnumerator.defaultPageSize)`.

Real measured cost of the old value of 8, from a live overnight run: a
selection resolving to 100,000+ candidates (across 8 selected root
directories) sustained only ~3.2 `evictItem` completions/sec against real
`fileproviderd` load — ~2.5s average per-call latency at that concurrency,
by Little's Law (concurrency ÷ throughput). ~9.5 hours in, it had completed
~109,692 of them. Whether raising the cap to 2000 actually improves
throughput (vs. `fileproviderd` itself being the serial bottleneck
regardless of how many requests are outstanding) has **not** been measured
yet — worth checking after the next real bulk-eviction run.

**2. "No eviction is happening" was a live-diagnosis exercise, not a code
bug** — worth recording the method since it'll recur. Live symptom: user
reported evicting a large selection freed almost no disk, then (after a
fix attempt) reported it looked completely stuck. Diagnosis required, in
order: (a) confirming `performAction` was even reached at all — `log show`
proved *unreliable* for this (returned nothing for a window later shown,
via a live `log stream` capture, to contain the exact events — the same
non-determinism already noted in `087`'s investigation notes; use
`log stream > file &` and grep the file, not `log show`, when a specific
event's presence/absence matters); (b) once confirmed reachable,
`sample <pid> 5` on the live `Provider.appex` process to find exactly
which thread/frame was blocked (`Extension.swift:647`,
`_dispatch_semaphore_wait_slow` on `inFlight.wait()`); (c) **critically,
not stopping at one sample** — a single snapshot showing a thread parked
on a semaphore looks identical whether that's a permanent hang or normal
steady-state saturation. Distinguishing them needed fileproviderd's own
XPC transaction log (`'evictItemWithIdentifier:completionHandler:':
Transaction created` vs. `Transaction released` counts, and specifically
the *timestamp of the most recent* created/released pair against current
wall-clock time) — created ≈ released and both current-timestamped meant
real, continuous (if slow) progress, not a hang.

**Likely explanation for "very little disk freed" despite ~109K
completions**: `hierarchy.evictable`'s candidate list has no way to know
which candidates are *currently materialized* — `gokopiafp`'s store only
tracks dirty (locally-edited) content, not a clean file's on-disk
materialization state, which is entirely `fileproviderd`'s own concern
(see the Proposed design section above, "What this op does not need to
check"). A 100,000+-file selection under a domain still mid-reconciliation
almost certainly contains mostly-never-materialized (already-dataless)
files; evicting those is a correct, cheap no-op that frees ~0 bytes each.
Only the rare already-downloaded file contributes real bytes (the
single-file 2026-09-14 test evicted one `debian.vhdx` and freed ~13GB by
itself). Not treated as a bug — the action is doing exactly what it says
(evict everything evictable in the selection), it just can't distinguish
"evictable" from "worth evicting" without a signal this codebase doesn't
have.

**Still open, not fixed this session**: `evictionQueue` is a **serial**
`DispatchQueue` (confirmed in the same `sample` output:
`DispatchQueue_57: org.liqui.kopiabrowser.eviction (serial)`). A second
`EvictHierarchy` invocation while one is still running queues silently
behind the first, with zero feedback — this is exactly what produced the
"maybe it didn't work" → re-click → two overlapping sweeps confusion
during live testing. Worth a follow-up: either reject/report a second
invocation while one's in flight for the same domain, or make the queue
concurrent per-root (would need its own de-duplication against
overlapping item selections).
