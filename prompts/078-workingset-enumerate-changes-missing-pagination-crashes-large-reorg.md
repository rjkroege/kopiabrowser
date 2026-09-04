---
id: 078
title: "WorkingSetEnumerator.enumerateChanges never pages didUpdate/didDeleteItems, so a large enough change batch crashes the extension — the same 073 bug, different call site"
status: fixed-pending-live-verification
priority: high
type: bug
created: 2026-09-03
updated: 2026-09-03
tags: [fileprovider, enumerator, working-set, crash, pagination, swift]
---

## Goal

`WorkingSetEnumerator.enumerateChanges(for:from:)`
(`app/KopiaExtension/Enumerator.swift`) must never hand FileProvider more
items in a single `didUpdate(_:)` or `didDeleteItems(withIdentifiers:)` call
than the system allows, so a large pending-change batch (e.g. from a big
reorganization) can't crash the extension — the change-feed analog of
[[073-directory-enumerator-missing-pagination-crashes-large-directories]].

## Context

Cross-reference: `prompts/073` — the original fix bounded
`DirectoryEnumerator.enumerateItems`'s `didEnumerate(_:)` calls, but
`073`'s own Notes section explicitly left `WorkingSetEnumerator` alone,
reasoning that `DomainSession.workingSetBaseline()` (the *initial* listing)
is provably always empty since prompts/054 removed `.snapshots`. That
reasoning was correct for `enumerateItems`, but **`enumerateChanges` is a
separate method with its own unbounded delivery calls**, and nothing about
054 makes the *change feed* small — quite the opposite, a large
reorganization is exactly what floods it.

**Live crash, 2026-09-03 21:22:20**, discovered mid-session while
investigating why domain "a"'s `fileproviderctl dump` had gone from
reliable to intermittently timing out for over an hour:

```
ReportCrash: Parsing corpse data for pid 2750
ReportCrash: ASI found [libsystem_c.dylib] Assertion failed:
(Enumerator for org.liqui.kopiabrowser.provider/C{34}5/NSFileProviderWorkingSetContainerItemIdentifier
attempted to return more than 20000 items in one page/batch. ...),
function __FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__, FPXEnumerator.m, line 173.
```

Identical assertion to 073's crash, but the container is
`NSFileProviderWorkingSetContainerItemIdentifier` — the working-set
enumerator, not a regular directory. Root cause, in the pre-fix code
(`Enumerator.swift`, `WorkingSetEnumerator.enumerateChanges`):

```swift
let changes = try self.ext.session().workingSetChanges()
if let added = changes.added, !added.isEmpty {
    observer.didUpdate(added.map(self.ext.makeItem))                    // unbounded
}
if let removed = changes.removed, !removed.isEmpty {
    observer.didDeleteItems(withIdentifiers: removed.map { ... })       // unbounded
}
```

Both `didUpdate(_:)` and `didDeleteItems(withIdentifiers:)` carry the same
per-call item cap `didEnumerate(_:)` does — confirmed via
`NSFileProviderChangeObserver`'s own header doc (`NSFileProviderEnumerating.h`):
*"In case the enumerator has already more than suggestedBatchSize pending
changes ready to enumerate, it is suggested it split the list of changes
into several batches."* — a documented API contract, not an incidental
limit. This session's live, heavy reorganization work (a multi-hundred-
thousand-item tree churn, `prompts/077`'s context) pushed a single poll's
`changes.added` count past 20,000, crashing the same way 073's
`i828613` directory did.

This crash (PID 2750 → new PID 44512) is the actual cause of the ~1.5-hour
stretch of `fileproviderctl dump` timeouts observed the same evening — not,
as first suspected, ordinary heavy reconciliation load. The daemon was
repeatedly serving a request that crashed the extension, forcing a restart
cycle, on top of the already-heavy background work.

## Task

- Extract a reusable, pure chunking helper (`EnumerationPaging.chunks(_:size:)`,
  alongside 073's `EnumerationPaging.page(_:from:pageSize:)`) that splits an
  array into slices of at most a given size — unlike `page(_:from:pageSize:)`,
  no cursor is needed here: `NSFileProviderChangeObserver` permits multiple
  `didUpdate`/`didDeleteItems` calls before one final
  `finishEnumeratingChanges`, so all changes are delivered within the same
  `enumerateChanges` invocation, just chunked.
- Share the page/batch-size resolution logic between
  `NSFileProviderEnumerationObserver.suggestedPageSize` (073) and
  `NSFileProviderChangeObserver.suggestedBatchSize` (this issue) — same
  clamp-with-fallback behavior, different property on a different protocol
  (`DirectoryEnumerator.resolvedSize(_:)`, called from both
  `DirectoryEnumerator.pageSize(for:)` and `WorkingSetEnumerator
  .enumerateChanges` directly).
- Add tests: pure chunking-function tests (fast, no FFI) plus one
  integration test proving `WorkingSetEnumerator.enumerateChanges` actually
  respects a small `suggestedBatchSize` end-to-end.

## Acceptance criteria

- No single `didUpdate(_:)` or `didDeleteItems(withIdentifiers:)` call from
  `WorkingSetEnumerator.enumerateChanges` can carry more items than the
  resolved batch size, regardless of how large the pending-change set is.
  **Done** for the algorithm: `testChunksSplitsIntoBoundedGroupsCoveringEveryItemExactlyOnce`
  (10,003 synthetic items at 2,000/chunk → exactly 6 chunks, every item
  covered once, in order) and two edge-case tests (smaller-than-one-chunk,
  empty input) all pass.
- An integration test
  (`testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`)
  creates 10 real items, sets a spy's `suggestedBatchSize` to 3, and asserts
  every `didUpdate` call stays ≤3 items across multiple calls. **Written,
  not confirmed passing this session** — the test run was killed mid-flight
  waiting on `TestDomainHarness.makeDomain()`, itself stalled by the same
  `fileproviderd` contention this bug was causing (see Notes). The pure
  chunking tests plus a successful `xcodebuild build` (real compile, not
  just the algorithm) are the confirmed evidence this session; re-run this
  specific test first thing next session.
- Deployed live and confirmed no further `NSFileProviderWorkingSetContainerItemIdentifier`
  crashes recur under continued heavy reorganization — **not yet confirmed
  this session**, deployed under time pressure (an actively-recurring
  production crash) on the strength of the algorithm tests and successful
  compile alone, same as 073's original deploy decision.

## Notes

- Ironic bug-hunting note: this issue was found *while investigating why
  `fileproviderctl dump` kept timing out* — which turned out to be caused by
  this exact crash-and-restart cycle repeatedly interrupting the daemon,
  not (only) ordinary heavy load as first assumed. Worth remembering: a
  diagnostic tool itself timing out against a live domain can be a symptom
  of the underlying extension crashing, not just contention — check
  `ReportCrash` before settling for "it's just busy."
- This is a **live production crash, still recurring as of this session's
  end** — deployed without full integration-test confirmation due to
  urgency. Next session must prioritize: (1) re-run
  `testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`
  to completion, (2) confirm the live deployed binary actually has this fix
  (same `nm`/symbol-presence check `073` used), (3) watch for a recurrence
  of the `NSFileProviderWorkingSetContainerItemIdentifier` assertion
  specifically.
- Same Swift-layer-only scope note as 073 applies here: no Go/FFI change,
  `workingSetChanges()` still returns everything in one round trip; only the
  Swift-side delivery to the observer is now bounded.
