---
id: 094
title: "EnumeratorTests.testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize fails: enumerateChanges delivers zero didUpdate calls"
status: backlog
priority: medium
type: bug
created: 2026-09-19
updated: 2026-09-19
tags: [tests, swift, enumerator, workingset, regression-test]
---

## Goal

Either the change-feed paging behavior fixed by
[[078-workingset-enumerate-changes-missing-pagination-crashes-large-reorg]] (commit `39fafba9`) works as the
test claims, or the test is corrected — and in both cases the test passes,
so it can guard the live-crash fix it was written for.

## Context

Failing on `evict-hierarchy-proposal` (untouched by prompts/091 or 092;
none of their commits or edits touch `Enumerator.swift`). Per the
2026-09-16 handoff in 092 it also fails when run in isolation
(`xcodebuild test -only-testing:...`), so it is not test-ordering pollution
(re-confirmed failing in the full run on 2026-09-18; not re-run in isolation
that day). Every other test in the suite passes
(20 in `EnumeratorTests`, 1 failure).

Exact failure, `app/KopiaExtensionTests/EnumeratorTests.swift:448`:

```
XCTAssertGreaterThan failed: ("0") is not greater than ("1") - more than 3
pending changes (created 10 + their parent) must be delivered across
multiple didUpdate calls, not one
```

`spy.didUpdateCallCounts.count` is **0**: `WorkingSetEnumerator.enumerateChanges`
delivered no `didUpdate` calls at all for the 11 items the test creates
(a parent directory plus 10 children) through a real session. The
"each call ≤ 3" assertion passes vacuously on an empty list. So this is
not "batch size ignored" — it is "changes never reported", which is either
(a) a real regression where the working-set change feed drops fresh
creates, or (b) a test that no longer produces pending changes because
something about how creates are marked changed (`markItemsChanged` /
`workingSetChanges`) has since moved.

The distinction matters: (a) would be a live bug (new files not surfacing
in Finder until a later poll), (b) is only test rot. Do not assume (b).

## Task

1. Reproduce in isolation and log what `session.workingSetChanges` returns
   for the anchor the test passes (`NSFileProviderSyncAnchor(Data())`).
2. Decide (a) vs (b) with evidence — e.g. check the same scenario against a
   live domain (create a directory with a few children through the mount,
   confirm they appear via the working-set feed).
3. Fix the code or the test; keep the paging assertion meaningful (require
   `didUpdateCallCounts.count > 1`, which it already does).

## Acceptance criteria

- The test passes in isolation and in the full `KopiaExtensionTests` run.
- If cause (a): a note in the fixing commit explaining the regression and
  which commit introduced it.

## Notes

- Sibling tests from the same 078 work (`DirectoryEnumerator` paging, 073)
  pass, which suggests the paging code is fine and the problem is upstream
  of it — but that is a hypothesis.
- Recorded as "known unrelated failure" in
  [[092-improve-subpath-mounting-ui]]'s handoff since 2026-09-16.

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
