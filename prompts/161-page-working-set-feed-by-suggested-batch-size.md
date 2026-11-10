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
