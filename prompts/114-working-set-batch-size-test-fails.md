---
id: 114
title: "EnumeratorTests.testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize fails on main: the working-set feed is empty right after local creates"
status: done
priority: medium
type: bug
created: 2026-10-30
updated: 2026-11-02
tags: [swift-tests, working-set, change-feed, enumerator, efficiency, reconciliation]
---

## Goal

Make `make test-swift` green again. First decide which is wrong, the test or
the product. **Possible efficiency gotchas:** the obvious product "fix" makes
every local write echo back through the working-set feed. That puts
fileproviderd traffic on the hot write path, the same path behind earlier
storms. Read "Efficiency gotchas" before changing any Go code.

## Context

**The failure** (found 2026-10-30 while testing 074, 7f9d1859):

```
EnumeratorTests.swift:448: XCTAssertGreaterThan failed: ("0") is not greater than ("1")
  - more than 3 pending changes (created 10 + their parent) must be delivered
    across multiple didUpdate calls, not one
[extension] workingSet.changes: +0 -0
```

It fails every time: 3 of 3 runs with `-only-testing`. It fails the same way
on `main` (fcbd615c) and on 074's 687d418d, so it is older than 074. All
other Swift tests pass.

**What the test does** (added by 078, bf3b25d2, 2026-09-03): it creates a
directory plus 10 child directories through `session.createItem`, then calls
`WorkingSetEnumerator.enumerateChanges` with `suggestedBatchSize: 3`. It
expects more than one `didUpdate` call, each with 3 or fewer items. It was
written to prove 078's paging of the feed (the live crash past
FileProvider's 20,000-item cap per call).

**Why the feed is empty** (read from the code, not bisected yet).
`workingSetChanges` (`gokopiafp/session/snapshots.go`) only reports what
`markItemsChanged` queued. `markItemsChanged` is called:
- by the debounced snapshot (`debounce.go` `doSnapshot`), twice: when the
  push starts (dirty → uploading spinner) and when it ends (badge clears);
- by `opSnapshotCreate` (`ops.go`), by rebase (`snapshots.go`) and by Put
  Back (`putback.go`).

`item.create` and `item.modify` do not call it. They only `s.deb.schedule()`,
and the quiet period is 30 s (`defaultQuietPeriod`). The test enumerates
straight after creating, before any snapshot, so nothing is queued yet.
**Unknown:** how the test passed when 078 landed. Candidates: something
reported creates then and was later removed (054 removed `.snapshots/`;
94952f59 reworked badge re-reporting), or the harness used to trigger a
snapshot (or a shorter quiet period).

## Task

1. **Find the commit where it broke.** Bisect between bf3b25d2 and
   fcbd615c, running only this test:
   `make quit-app build/libkopiafp.a`, then
   `cd app && xcodebuild test -project KopiaBrowser.xcodeproj -scheme KopiaExtensionTests -configuration Debug SYMROOT=$PWD/build -destination 'platform=macOS,arch=arm64' -only-testing:KopiaExtensionTests/EnumeratorTests/testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`.
   Each step rebuilds the Swift tests (minutes). Nothing may be mounted
   (the kopiabrowser-deployment skill; `make quit-app` refuses if a Provider
   runs). Afterwards, `tools/rmrepo.sh && tools/mkrepo.sh` before Go tests:
   the Swift tests leave extra snapshots in the shared fixture.
2. **Decide test vs product, with the user.** Read the breaking commit's
   intent.
   - If the change was deliberate (e.g. creates were echoed by mistake, and
     dropping that was a fix): change the test, not the product. Fill the
     feed the way production does, e.g. force a snapshot (`snapshot.create`
     marks the affected items), then enumerate. The test still checks 078's
     paging, and the runtime cost does not change.
   - If it was a regression in what Finder sees (e.g. badges for new local
     items never appear until the snapshot): propose the product fix and its
     cost to the user before writing it (see below).
3. Whatever the choice, keep a test for 078's paging that does not depend
   on the 30 s timing.

## Efficiency gotchas

- **Echoing every local create/modify** (calling `markItemsChanged` in
  `item.create`/`item.modify`) adds one working-set update per write.
  fileproviderd then re-reads each item it has just created. A `git clone`
  or a large copy (thousands of creates) doubles the round trips during the
  burst. The Aug–Sep 2026 storms (prompts/074, 088; runbook §2) grew from
  exactly this kind of write-path feedback. Each change goes through the
  same `markUploading`/`itemFromRecordLive` work, including a repo read for
  a symlink target.
- **Anchor churn.** `bumpChangeAnchor` writes store meta whenever the feed
  is non-empty. Per-write reporting turns that into one bbolt write per
  drain during bursts.
- **Batch sizes.** Per-write reporting makes the drained set much larger.
  078's paging must hold up, and the 20,000-item cap per call is the reason
  it exists.
- **Packages.** A change inside a package is reported as the package root
  (`packageRootOf`, which walks the parents with no cache). Per-write
  reporting during a package import would walk once per entry, unless
  `importTree`'s creates stay out of the feed.
- If a product change is chosen, measure it live before calling it done:
  `fileproviderctl dump` reconciliation counts and fileproviderd CPU during
  a clone into a scratch folder, compared with the same clone before the
  change (prompts/skills-reconciliation-monitoring.md).

## Acceptance criteria

- `make test-swift` passes, with a test that still proves 078's paging of
  the working-set feed.
- The breaking commit and the test-vs-product decision are recorded here.
- If production code changed: a live measurement during a clone shows no
  added reconciliation load.

## Notes

**Closed 2026-11-02: the test was wrong; no product change.** No bisect (the
user's call): no commit broke this. The test landed in bf3b25d2 and 078's own
notes say it was "not confirmed passing" (that run was killed), and e310888a
closed 078 on production evidence without re-running it. At bf3b25d2
`item.create` already didn't call `markItemsChanged`, the same as now, so the
feed was empty then too. The "how did it pass" question above has the answer
"it never did" (inferred from those notes and the code, not by running bf3b25d2).

The fix fills the feed the way production does: the test now calls
`snapshotNow()`, and `snapshot.create` queues the dirty items
(`workingSet.changes: +11`). It still proves 078's paging, doesn't depend on the
30 s quiet period, and has no runtime cost. It commits to a private source
(`TestDomainHarness.makePrivateSourceDomain`), so the step 1 advice to rebuild
the fixture after Swift tests no longer applies.
