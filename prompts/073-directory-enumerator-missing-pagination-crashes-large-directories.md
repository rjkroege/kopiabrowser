---
id: 073
title: "DirectoryEnumerator never pages results, so any directory with >20,000 items crashes the extension"
status: done
priority: high
type: bug
created: 2026-09-03
updated: 2026-09-13
tags: [fileprovider, enumerator, crash, pagination, swift]
---

## Goal

`DirectoryEnumerator.enumerateItems(for:startingAt:)` (`app/KopiaExtension/Enumerator.swift`)
must never hand FileProvider more items in a single `didEnumerate(_:)` call
than the system allows, so browsing a very large directory can't crash the
extension.

## Context

Cross-reference `design.md` §6: *"Pagination: kopia directories are read
whole per directory (kopia has `fs.Directory.IterateEntries`); page in the
Swift layer if a directory is huge."* — this was flagged as deferred work at
design time and never implemented. `design.md` §3-Q2's op table also lists
`dir.enumerate (containerID, pageToken)`, but the Swift call site
(`DomainSession.enumerate(container:)`, `DomainSession.swift:128`) never
passes a page token and the Go/FFI side has no such parameter — `dir.enumerate`
always returns the full child list in one round trip.

Discovered live, 2026-09-03, while investigating unrelated "weird
fileproviderd behavior" (reconciliation-count churn on domain "a") that
turned out to be a red herring for the real event: `Provider.appex` (PID
28838) was killed by the OS at 06:05:54 with an unhandled `NSAssertionHandler`
abort. `ReportCrash`'s corpse analysis captured the exact cause:

```
Assertion failed: (Enumerator for org.liqui.kopiabrowser.provider/C{34}5/i828613
attempted to return more than 20000 items in one page/batch. Use the
-suggestedBatchSize/suggestedPageSize methods to determine a reasonable
number of items per page. Break on __FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__
to debug this.), function __FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__, file
.../FPXEnumerator.m, line 173.
```

Item `i828613` is a directory somewhere under `making/bigtree` (a large
source checkout mounted read-write on domain "a" — `.repo`-managed, tens of
thousands of files; exact subdirectory not pinned down, not needed for the
fix). The `20000` figure matches Apple's own documented contract exactly
(`NSFileProviderEnumerating.h`, `NSFileProviderEnumerationObserver
.suggestedPageSize`): *"The system enforces a maximum of 100 times the
suggested size."*

The crash cascaded into everything else observed that session: the process
restart (new PID 86516), a burst of `item(for:) failed ... not-found` (system
re-validating tracked items against the freshly relaunched extension),
`fileproviderd` pegging near 100% CPU, and the domain's `reconciliation (N
entries)` count (via `fileproviderctl dump`) climbing rather than draining —
none of that was an independent storm; it was fallout from this one crash.
Full investigation trail is this session's transcript; see also
[[project_2026_09_02_network_outage_backlog]] for the *separate*,
already-diagnosed network-outage backlog from the same session (a red
herring for *this* bug specifically, real for the earlier symptoms).

Reference implementation: `fruitbasket-example/Extension/Enumerator.swift`
(`ItemEnumerator.enumerateItems`) already does real cursor-based paging
against its toy server — an `Int64` offset round-tripped through
`NSFileProviderPage`, `response.cursor` deciding whether to call
`finishEnumerating(upTo:)` with `nil` or the next page. That pattern (not a
Go-side `pageToken`, which doesn't exist here) is what this issue ports into
`DirectoryEnumerator`.

`WorkingSetEnumerator.enumerateItems` (`Enumerator.swift:62`) has the same
unbounded-`didEnumerate` shape, but `DomainSession.workingSetBaseline()`'s
own doc comment (`DomainSession.swift:248`) states it is provably always
empty since prompts/054 removed the `.snapshots` folder set it used to seed —
confirmed not at risk, and left alone here to keep the fix targeted at the
actual crash site.

## Task

- In `app/KopiaExtension/Enumerator.swift`, bound every `didEnumerate(_:)`
  call in `DirectoryEnumerator.enumerateItems` to a fixed, conservative page
  size (comfortably under the 20,000 hard cap — no dependency on the
  `@optional` `suggestedPageSize` property, to avoid runtime risk if an
  observer doesn't implement it).
- Encode/decode the continuation offset through `NSFileProviderPage` (8-byte
  `Int64`, mirroring fruitbasket's approach); any page that doesn't decode to
  a valid offset (the system's `initialPageSortedByDate`/`initialPageSortedByName`
  sentinels included) means "start at 0".
- Extract the slicing logic as a small, pure, independently-testable function
  rather than folding it directly into the `DispatchQueue.global().async`
  closure — makes it cheap to unit-test the paging math itself without
  creating thousands of items through the FFI in a test.
- Add unit tests in `KopiaExtensionTests/EnumeratorTests.swift`: the pure
  paging function against a synthetic array larger than one page (fast, no
  FFI); and one integration-level test confirming `DirectoryEnumerator`
  actually calls `finishEnumerating(upTo:)` with a non-nil page when a
  directory has more items than the page size, and that a second call with
  that page returns the remainder with a nil next page.

## Acceptance criteria

- `make test-swift` green, including the new pagination tests. **Done**:
  114/114 tests pass (previously 50 silently skipped for lack of the P0 test
  repo — built it via `tools/mkrepo.sh` to get real integration coverage,
  not just the pure-function tests).
- No single `didEnumerate(_:)` call from `DirectoryEnumerator` can carry more
  items than the fixed page size, regardless of directory size. **Done**,
  verified by `testDirectoryEnumeratorPagesLargeDirectoryAcrossMultipleCalls`:
  creates `maxPageSize + 5` (2,005) real directory children through the FFI,
  confirms the first `enumerateItems` call reports exactly `maxPageSize`
  items and a non-nil next page, and that resuming with that page yields the
  remaining 5 with a nil next page — every child enumerated exactly once
  across both calls.
- Existing enumerator tests (empty directory, unknown container, root
  listing) still pass unmodified in behavior (a directory smaller than one
  page still finishes in one `didEnumerate` + `finishEnumerating(upTo: nil)`,
  matching today's observable behavior). **Done**, unchanged and green.
- [x] Live verification against a real >20,000-item directory — confirmed
  2026-09-13, retroactively via production exposure rather than a deliberate
  test: `grep -c "attempted to return more than 20000"` against the
  production `extension-stderr.log` finds exactly 4 matches, all clustered
  at the very start of the log (before its first dated line, 2026-07-29) —
  i.e. all predate this fix and even predate this issue's own 2026-09-03
  discovery. Zero occurrences in the 10 days since the fix deployed,
  spanning the 078 crash-and-redeploy the same day, the 087 relaunch
  investigation, and 088's 2026-09-11 full stream reset — which
  re-enumerated every directory in the entire 6.2M-item domain, including
  `making/bigtree`, the tree that originally crashed this code path. That is a
  strictly harder test than a single deliberate reproduction would have
  been, so this is treated as satisfying the follow-up rather than leaving
  it open.

## Notes

- **Update, same day**: the initial fix (fixed 2,000-item pages, no use of
  `suggestedPageSize`) has been superseded by a second pass — see "Follow-up:
  honor `suggestedPageSize` + cache across pages" below. The two paragraphs
  immediately below describe the *original* reasoning, kept for the record;
  the second bullet's premise turned out to be wrong (corrected below rather
  than deleted, since the correction is itself worth keeping).
- This is a Swift-layer-only fix. It does not add real Go-side pageToken
  support (design.md §3-Q2's `dir.enumerate (containerID, pageToken)` stays
  unimplemented) — every page still re-fetches the *entire* child list from
  Go/the store (cheap: it's local, already-registered data, not a fresh repo
  walk) and slices client-side. A directory mutated between two page fetches
  of the same enumeration could in principle see an item skipped or repeated
  once — no worse a guarantee than the single-call version had (which had no
  atomicity story either), and acceptable per design.md §6's own framing of
  this as Swift-layer paging, not a stronger cross-call consistency
  requirement. **Superseded**: the follow-up below caches the fetched array
  per enumeration instance, which incidentally fixes this too — every page of
  one enumeration now sees the same consistent snapshot.
- ~~Picking a fixed page size instead of reading `suggestedPageSize` is a
  deliberate simplification: the property is `@optional` in the ObjC
  protocol, and Swift's bridging of an unimplemented `@optional` property
  read is not something to gamble a crash-fix on.~~ **Wrong, corrected same
  day**: an `@optional` ObjC protocol property bridges into Swift as
  `Optional` at the access site (`observer.suggestedPageSize: Int?`) — safe
  to read directly, not a runtime risk. Confirmed via the SDK header
  (`NSFileProviderEnumerating.h`) and live compilation. See the follow-up.

### Follow-up: honor `suggestedPageSize` + cache across pages

Same day, after the initial fix landed. Two changes to `DirectoryEnumerator`:

1. **Read `observer.suggestedPageSize`** (clamped to `[1, hardCapPageSize]`,
   falling back to `defaultPageSize` (2,000) when the observer doesn't
   implement it or returns ≤0) instead of always using a fixed 2,000 —
   matches Apple's documented intent ("the enumeration will guarantee the
   best user experience possible" by respecting it) rather than just staying
   under the hard cap.
2. **Cache the fetched child array on the `DirectoryEnumerator` instance**
   (cleared in `invalidate()`) instead of re-fetching from Go on every page.
   Necessary once (1) is real: `suggestedPageSize` is typically small
   (~200, inferred from the observed 20,000 = 100× ceiling), and without
   caching a large directory would re-transfer its *entire* child list from
   Go on every ~200-item page — O(pages × directory size) instead of
   O(directory size). One `DirectoryEnumerator` instance serves every page of
   one enumeration (the system calls `enumerator(for:)` once, then
   `enumerateItems` repeatedly against that instance until `invalidate()`),
   so instance-lifetime caching is the correct scope. Mutation of the cache
   is confined to a private serial `DispatchQueue` (replacing the previous
   `DispatchQueue.global()`) since nothing in our code enforces the
   framework's documented sequential-pagination contract on its own.

New tests: `testDirectoryEnumeratorHonorsObserverSuggestedPageSize` (a spy
returning `suggestedPageSize = 3` against a 10-item directory asserts each
`didEnumerate` call carries exactly 3 items) and
`testDirectoryEnumeratorCachesItemsAcrossPagesWithinOneEnumeration` (creates
an item *between* fetching page 1 and requesting page 2 of the same
enumeration; asserts the new item is invisible to page 2, proving the cache
— not a fresh fetch — served it). Full suite: 116/116 passing.

**Environmental finding surfaced while verifying this, not part of the fix
itself**: the caching test's first run took 452 seconds (vs. ~15s expected)
because `TestDomainHarness.makeDomain()` — ordinary test-domain registration
via the OS FileProvider APIs — stalled waiting on the system `fileproviderd`
daemon, which was pegged at 200%+ CPU servicing an unrelated, already-live
problem on domain "a": a permanently-failing `item.create` retry loop
(`MainMenu.nib`/`BlotDocument.nib`/`BlotPreferences.nib` under parent
`i892505`, error `writing delta content: read .../wharf/wharf/propagate/<N>:
is a directory`, confirmed active since at least 2026-09-02 17:51 and still
firing at the time of writing). This is independent proof that bug is
serious enough to be starving the daemon machine-wide, not just slowly
churning domain "a"'s own reconciliation count. Worth its own issue file if
pursued — not filed as part of 073 since it's an unrelated root cause.
