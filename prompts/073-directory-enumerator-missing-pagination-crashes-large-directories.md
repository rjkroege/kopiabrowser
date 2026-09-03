---
id: 073
title: "DirectoryEnumerator never pages results, so any directory with >20,000 items crashes the extension"
status: fixed-pending-live-verification
priority: high
type: bug
created: 2026-09-03
updated: 2026-09-03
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
- Follow-up, not required for this issue to close: live verification against
  a real >20,000-item directory (domain "a"'s `making/bigtree` tree is a ready
  candidate) requires a rebuild + "Reload Extension" — deliberately left as a
  separate step since it touches the live domain. **Not done this session** —
  ask before doing this; it means rebuilding and reloading the live domain
  mid-investigation.

## Notes

- This is a Swift-layer-only fix. It does not add real Go-side pageToken
  support (design.md §3-Q2's `dir.enumerate (containerID, pageToken)` stays
  unimplemented) — every page still re-fetches the *entire* child list from
  Go/the store (cheap: it's local, already-registered data, not a fresh repo
  walk) and slices client-side. A directory mutated between two page fetches
  of the same enumeration could in principle see an item skipped or repeated
  once — no worse a guarantee than the single-call version had (which had no
  atomicity story either), and acceptable per design.md §6's own framing of
  this as Swift-layer paging, not a stronger cross-call consistency
  requirement.
- Picking a fixed page size instead of reading `suggestedPageSize` is a
  deliberate simplification: the property is `@optional` in the ObjC
  protocol, and Swift's bridging of an unimplemented `@optional` property
  read is not something to gamble a crash-fix on. If this proves too
  conservative (excess round trips on legitimately huge directories) or too
  loose, revisit with live numbers rather than guessing.
