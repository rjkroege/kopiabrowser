---
id: 162
title: "Measure how often working-set loss windows W2 and W3 happen, then decide on a persisted change journal (147 journal stage 2)"
status: backlog
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, working-set, sync-anchor, journal, 120]
---

## Goal

Every working-set change is delivered even across a crash or a lost reply,
so I5 can be proven: delivered equals the union of journal entries above the
acknowledged anchor. Build it only if the measurement shows it's needed.

## Context

- Stage 2 of [[147-fp120-working-set-feed-anchors-lifecycle]] Findings §5.
  147 recommends measuring before building. The user approved stage 1
  ([[160-persist-pending-working-set-changes-on-close]]), but hasn't
  decided on stage 2.
- Loss windows that only this covers (`gokopiafp/session/feed_loss_test.go`):
  - **W2, drain before finish:** `workingSetChangesBatch` clears the pending
    sets while it builds the reply. If the reply never reaches
    fileproviderd, a re-ask from the old `from` returns nothing. Test:
    `TestFeedLossDrainBeforeFinish`. The capability re-report cursor
    (`capsResyncNext`) has the same shape and isn't tested.
  - **W3, a r/o in-appex Provider killed after a rebase:** the rebase has
    already persisted `AdvanceBase`, so the next rebase does nothing and
    the external deletion is never reported. Test:
    `TestFeedLossReadOnlyAppexRebaseDeletionAcrossCrash`.
- SDK guarantee that keeps the journal small
  (`NSFileProviderReplicatedExtension.h`): "the system will only ask for
  changes from the last requested sync anchor or the last returned sync
  anchor".
- [[144-sync-anchor-expired-tight-loop]]: `.syncAnchorExpired` makes
  fileproviderd loop at about 240 calls/s.

## Task

1. **Measure (guest, then with the user's go-ahead on the host).** Count:
   - W2: replies whose `finishEnumeratingChanges` never ran, i.e. Provider
     deaths between `workingSet.changes` and its finish. Add a log line at
     each end if one is missing.
   - W3: r/o Provider deaths that happen after a rebase but before that
     rebase's changes were delivered.
   Run this over a day of normal use and record the counts here.
2. Write the decision for the user: build the journal or not.
3. If it's built, follow 147 §5:
   - a `changes` bucket keyed by generation, holding IDs only, written in
     the same drain batch as the store change it reports;
   - replay `from` as a union of entries, paged with `moreComing`
     ([[161-page-working-set-feed-by-suggested-batch-size]]);
   - trim entries at or below each requested anchor;
   - when a `from` can't be served, answer with a full re-report, never
     `.syncAnchorExpired`.

## Acceptance criteria

- The counts and the user's decision are recorded here.
- If it's built: the W2 and W3 tests assert delivery and pass, the I5 test
  holds, `make test` is green, and the §10 gate plus `actionaudit` pass.

## Notes

- 147's open question (how often macOS 27 invalidates an idle Provider)
  belongs to 160/156 rather than here.
