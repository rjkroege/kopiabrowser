---
id: 161
title: "Find out whether fileproviderd's 100 × suggestedBatchSize limit applies per didUpdate call or per finishEnumeratingChanges, then page the working-set feed with moreComing"
status: backlog
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, working-set, batching, vm, 120]
---

## Goal

No working-set reply can exceed fileproviderd's limit, however large a
commit or rebase is.

## Context

- The user approved the experiment on 2026-11-10 ("yes. do that.", inline
  in 147 Findings §4).
- [[147-fp120-working-set-feed-anchors-lifecycle]] Findings §4.
  `NSFileProviderEnumerating.h` says of `suggestedBatchSize`: "it is
  suggested it split the list of changes into several batches … The system
  enforces a maximum of 100 times the suggested size." It defines a batch
  as what one `finishEnumeratingChanges` completes.
- prompts/078 showed the limit applies per `didUpdate` call: a crash at
  20,000 items, which is 100 × 200. Swift already splits `didUpdate` into
  chunks of `suggestedBatchSize`.
- Each `workingset.changes` reply is currently one finish, and has no size
  limit. `TestFeedReplyIsNotBoundedByBatchSize` pins this: 151 items for
  batch size 1 in one reply, `more=false`. Only the capability re-report
  (`capsresync.go`, prompts/135) bounds a reply and sets `moreComing`.
- The guest observed `suggestedBatchSize` = 200, so the risk starts at a
  single commit or rebase of more than 20,000 items, such as a large
  `git clone` into a mount.

## Task

1. **Experiment (guest KopiaTest only).** Create 20,100 files in one
   directory, and let one commit cover them all. Watch the Provider log
   (`/usr/bin/log`) and fileproviderd for an assertion, a crash, or a
   rejected finish at the `workingSet.changes` reply. Record what happened
   here.
2. Whatever the result, page the ordinary feed the way the re-report does:
   - drain at most `suggestedBatchSize` IDs per reply, sorted, leaving the
     rest pending;
   - set `more`;
   - have Swift finish with `moreComing: true` and the anchor for what was
     actually sent.

   If the experiment shows the limit is per finish, this is a bug fix; if
   it's per call, it's hardening.
3. Flip `TestFeedReplyIsNotBoundedByBatchSize` so it asserts pages of at
   most the batch size, and that the union of pages equals the marked set.

## Acceptance criteria

- The experiment's result is recorded in Notes, with log excerpts.
- The flipped test passes. `make test` and `make vm-test-swift
  ARGS=--fixture` are green.
- Rerun the 20,100-file experiment: every item arrives, `moreComing` pages
  are visible in the log, and nothing crashes.
- Runbook §10 gate on the branch.

## Notes

- Interacts with [[160-persist-pending-working-set-changes-on-close]]: IDs
  left pending between pages must survive a close as well. Land 160 first,
  or test the two together.
- If [[162-measure-working-set-loss-windows-w2-w3]] leads to a change
  journal, its replay uses this paging.
- VM: one holder at a time; end with `make vm-fixture`.

## Findings (2026-11-10, group G of prompts/164)

### 1. Experiment, base build 47db0afc (guest KopiaTest, macOS 27.2)

**The 100x limit is per finish, not per call.** So paging is a bug fix,
not hardening. `suggestedBatchSize` was 200 throughout.

- **Creating 20,100 one-byte files** (`batch161-base`, one Python loop,
  done on disk in 10 s) didn't reach the limit. fileproviderd's import
  took 13 min (00:27:49–00:40:54 UTC, by Go `item.create` count), so the
  5-minute debounce cap split it into 4 commits. The replies were +1,
  +6862, +8971 and +4213, each one finish of 200-item `didUpdate` calls,
  all under 20,000. No error.
- **`rm -rf` of that directory** went past it. fileproviderd held the
  delete for 16 min (`delete:ready|recursive|lazyRecursive …
  ⧗recursiveDeletionBackOff`). Then it sent one recursive
  `deleteItem item=i8` (16:57:49 local, Go `item.delete ok: id="i8"
  recursive=true purged=20100`). The next reply was `workingSet.changes:
  +0 -20100 batch 200`: 101 `didDeleteItems` calls of at most 200 IDs,
  one finish. The Provider aborted inside those calls:

  ```
  16:58:20.644575 Fault Provider[70491] [CRIT] Enumerator for org.liqui.kopiabrowser.provider/F{34}5/NSFileProviderWorkingSetContainerItemIdentifier attempted to return more than 20000 items in one page/batch. Use the -suggestedBatchSize/suggestedPageSize methods to determine a reasonable number of items per page. Break on __FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__ to debug this.
  Provider-2026-11-10-165824.ips: EXC_CRASH SIGABRT
    __assert_rtn
    FileProvider __FILEPROVIDER_OBSERVER_TOO_MANY_ITEMS__
    FileProvider -[FPXChangesObserver didDeleteItemsWithIdentifiers:]
    KopiaExtension closure #1 in WorkingSetEnumerator.enumerateChanges(for:from:)
  ```

  None of those calls held more than 200 IDs. The count that tripped is
  the batch's running total. The new Provider (pid 72056) answered `+0
  -0`: the 20,100 removals had been drained before the crash and were
  lost (162's W3, a crash). fileproviderd had started the delete itself, so
  this time its view didn't suffer.
- So any reply of more than 20,000 IDs crashes the Provider: a commit
  that cleans more than 20,000 items at once, a rebase that brings or
  removes that many, or a recursive delete of a tree that big. Each crash
  loses the drained reply, and fileproviderd counts it as an unannounced
  death (a stream-reset risk, runbook §0).

### 2. The fix (commit 76a69cdc)

- `Session.drainPendingPage(n)` takes at most `n` IDs from the pending
  sets: removed first, then updated, each sorted. The rest stays pending,
  so a close persists it (160).
- `workingSetChangesBatch` resolves the batch (0 → `capsResyncBatch`,
  1000) and drains one page. It sets `more` while anything is left. The
  capability re-report (135) gets what the page leaves, and a full page
  defers it. Go logs `workingset.changes: page of U updated, R removed
  (batch N); more pending` for every page but the last.
- Swift already finished with `changes.more` and the anchor Go bumps per
  reply. Only its comment changed. The 078 Swift test now drives replies
  until `moreComing` ends, and checks that each reply holds at most 3
  items, the anchors move forward and every created item arrives.
- Tests (`gokopiafp/session/feed_batch_test.go`) replace
  `TestFeedReplyIsNotBoundedByBatchSize`:
  `TestFeedRepliesArePagedByBatchSize` (151 IDs at batch 1: pages of 1,
  sorted, union = the marked set, anchors increasing),
  `TestFeedPagesRemovalsAndUpdatesTogether`, `TestFeedPagesSurviveClose`,
  and `TestFeedPagesShareBudgetWithCapsResync`. Before the fix all four
  failed:

  ```
  feed_batch_test.go:103: reply 1 carries 151 IDs (151 added, 0 removed) for batch 1
  feed_batch_test.go:167: reply 1 carries 33 IDs (20 added, 13 removed) for batch 6
  feed_batch_test.go:209: first page: 31 added, more=false; want 4 and more
  feed_batch_test.go:252: reply 1 carries 13 IDs (13 added, 0 removed) for batch 5
  ```

  After it, all four pass (`151 IDs in 151 pages for suggestedBatchSize
  1`), and so does `make test` (session 512 s, 0 FAIL).

### 3. Rerun, paged build 76a69cdc

- **Create** (`batch161-paged`): this time the import took 4 min, so **one
  commit covered all 20,100 files** (manifest `97f07952…`,
  `files_hashed:20100`, 17:05:07). Its clean transition was 20,101 IDs:
  over the limit, the case that would crash the base build. It went out as
  101 replies in 61 s (17:05:08–17:06:09): 100 × `workingSet.changes: +200
  -0 (more) batch 200`, then `+101 -0 batch 200`. Total +20,101. No
  assertion, same Provider pid (72640). `fpstate -headline`: `backlog 0
  of 20110 rows (at rest 20110)`.
- **`rm -rf`**: a shorter recursive-deletion backoff (2.5 min), then `deleteItem
  item=i8 recursive=true` (17:09:22). That gave 101 replies in 102 s
  (17:09:52–17:11:35): 100 × `+0 -200 (more)`, then `+0 -100`. Total
  −20,100. No crash, same pid. `fpstate`: `backlog 0 of 9 rows`.
- Cost: each page runs `rebaseToLatest` (a repository refresh) before it
  drains. That is about 0.6 s per page here (filesystem repo, guest). On a
  cloud repository a 20,000-item page run will take longer, maybe minutes.
  Skipping the rebase while `more` is pending would avoid that. Not done:
  the issue didn't ask for it.

### Gate (branch build 76a69cdc on the guest)

- `make test`: PASS (0 FAIL).
- `make vm-test-swift ARGS=--fixture`: ext 200 tests, 1 skipped, 0
  failures; app 91, 0 failures. The reworked
  `testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`
  passes.
- `make vm-package-roundtrip`: PASS. `make vm-e2e`: ACCEPT PASS,
  WRITE-ACCEPT PASS. `make vm-fixture` afterwards, `vm-health` healthy.
- `make vm-ui-smoke`: **not run.** The guest screen was locked (twice).
  Rerun it after the user unlocks the guest.
- actionaudit: not run. The change is in the feed only: no write path,
  snapshot or rebase code.
- Evidence (logs and the crash report) was copied from the guest's
  `~/Deploy/exp161-evidence/`.

### New bugs

None. The removals lost in the base-build crash are 162's W3 (a crash
after the drain). With paging, that crash no longer happens on this path.
