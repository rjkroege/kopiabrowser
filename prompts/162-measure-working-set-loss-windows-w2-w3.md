---
id: 162
title: "Measure whether working-set loss windows W2 and W3 happen in practice; decide on actions only from the measurement"
status: backlog
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, working-set, sync-anchor, measurement, 120]
---

## Goal

Find out whether, and how often, W2 and W3 lose a working-set change on a
real system. This issue covers the measurement only. What to do about the
result (nothing, a narrow fix, or 147's change journal) is decided
afterwards, from the numbers, and goes in a separate issue.

## Context

- These two windows come from
  [[147-fp120-working-set-feed-anchors-lifecycle]] Findings §1. The tests
  in `gokopiafp/session/feed_loss_test.go` show the gap exists in code. They
  don't show whether it happens in practice.
  - **W2, drain before finish:** `workingSetChangesBatch` clears the pending
    sets while it builds the reply. If the reply never reaches
    fileproviderd, that is, if the Provider dies between
    `workingSet.changes` and `finishEnumeratingChanges`, a re-ask from the
    old `from` returns nothing. Test: `TestFeedLossDrainBeforeFinish`. The
    capability re-report cursor (`capsResyncNext`) has the same shape.
  - **W3, a r/o in-appex Provider killed after a rebase:** the rebase has
    already persisted `AdvanceBase`, so the external change is never
    reported. Test: `TestFeedLossReadOnlyAppexRebaseDeletionAcrossCrash`.
- W1, W1b and W4 are in [[160-persist-pending-working-set-changes-on-close]]
  and [[156-invalidate-closes-writer-session]], not here.
- 147 §5 has a candidate design (stage 2, a persisted journal) for when the
  measurement shows it's needed. It is input to that later decision, not
  part of this issue.

## Task

1. **Make both windows visible in the log**, at `.error`, because
   lower-level lines aren't kept (see 150 C step 1). Pair each start with
   its end, or with a detectable death:
   - W2: a line when a `workingSet.changes` reply is built (anchor, count)
     and a line when `finishEnumeratingChanges` is called for that anchor.
     A built reply with no finish before the Provider exits is a hit.
   - W3: a line when a r/o rebase marks changes (count) and a line when
     they're drained into a reply. A Provider exit in between is a hit.
2. **Write a counting tool or script** over `/usr/bin/log show` and
   `extension-stderr.log`. It prints the hits and the total number of
   replies and rebases, so the rate can be computed.
3. **Run it:** first on the guest, with forced Provider deaths to check
   that the detector fires. Then, with the user's go-ahead, over at least a
   day of normal use on the host.
4. **Record** the counts and rates here, then propose actions for the user
   to decide.

## Acceptance criteria

- The detector is shown to fire on a forced Provider death on the guest
  for both W2 and W3.
- Counts from at least a day of host use (or the user's reason to skip
  that) are recorded here.
- A short proposal based on those numbers, with the user's decision. Any
  implementation is filed as a new issue.

## Notes

- Never answer `.syncAnchorExpired` in any follow-up
  ([[144-sync-anchor-expired-tight-loop]]).
- Log lines at `.error` in a Release build: keep them to one per reply or
  rebase.
