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

## Findings

Group H of [[164-fp120-decisions-and-followup-fixes]] (decision 4), branch
`worktree-agent-a0ad7a0c55f003dd3` from main 54573725, commits 1b444c8f and
96511241.

**Detectors (Task 1).**
- W2: Swift passes the `from` anchor to `workingset.changes`. The header
  says fileproviderd asks only from the last requested or last returned
  anchor, and the anchor moves only on a non-empty reply. So a request from
  an anchor older than the newest reply built means that reply was lost. Go
  answers it with `gap` (the lost reply's counts, from meta `feedLastReply`),
  and Swift logs `FEED GAP W2 [W3] from=F built=B lost +U -R fromRebase=K`.
  W3 is added when the lost reply carried rebase changes. Each non-empty
  reply also logs `workingSet.changes: … anchor=A from=F fromRebase=K
  rebaseMarked=M` when it arrives and `workingSet.finished anchor=A` after
  the finish, all at `.error`.
- W3: meta `feedOwed` tracks what the pending sets hold and how many of
  those IDs a rebase marked. `Session.close` clears it. An open after a
  non-graceful exit reports it as `feedLostAtCrash`, and Swift logs `FEED
  LOST AT CRASH W3|pending +U -R fromRebase=K`.
- These are measurements only: nothing is redelivered.

**Counter (Task 2).** `gokopiafp/cmd/feedloss` runs `/usr/bin/log show
--style ndjson` itself (read-only), or reads a saved file with `-ndjson`.
`-golog` adds the Debug Go logs. It prints:
- W2 hits out of all non-empty replies;
- W3 hits out of all rebases;
- crash losses;
- replies that never finished (and whether the process kept logging).

It exits 1 on a hit.

**Tests.** Before the fix (stubs):
```
--- FAIL: TestFeedGapReportedOnReAskFromOldAnchor   re-ask from 0 after a lost reply 1: no gap reported
--- FAIL: TestFeedGapClassifiesLostRebaseReply       setup: rebase reply {… RebaseMarked:0 FromRebase:0}, want … rebaseMarked=1 fromRebase=1
--- FAIL: TestFeedOwedAtCrashIsReportedOnOpen        setup: first page {… RebaseMarked:0 …}, want 1 removed, more, rebaseMarked=3
```
After the fix, all of these pass:
- `session/feed_measure_test.go` (6 tests, including
  `TestFeedNoGapAcrossPagedRun` for no false hits, the graceful-close case,
  and the fixture `repo.open` reply);
- `cmd/feedloss` (3 tests);
- `go test ./session/` alone: 487 s.

The full `make test` timed out at 10 min in `session` under host load, with
no FAIL lines. Swift: `testFeedLogLineFormats` and
`testWorkingSetChangesReportsGapOnReAskFromOldAnchor` have not run yet
(guest).

**Guest check (Task 3): NOT RUN YET.** It is waiting for the VM token. When
the token is granted, run:
- `make vm-deploy`, `make vm-health`;
- `make vm-test-swift ARGS=--fixture`;
- `make vm-feedloss-check`. Its phases:
  - `quiet`: a paged commit, expect 0 hits;
  - `w2`: a Debug fault makes the Provider `_exit` after a commit's reply
    arrives, expect `FEED GAP W2`;
  - `w3`: the writer is off, KopiaTest is r/o in-appex, and an external
    snapshot is paged by 2 with the Provider exiting after page 1. Expect
    `FEED LOST AT CRASH W3` and `FEED GAP W2 W3`.
- `make vm-e2e`, then run feedloss over its window (expect 0);
- `make vm-fixture`.

The fault exists in Debug builds only. The script refuses any target that
isn't a VM other than this Mac.

**Host-day procedure (after the guest check passes; the deploy needs the
user's go-ahead).**
1. Build: main with this branch merged, as the normal host Release (`make
   release` / the usual deploy). Release writes no Go log, and its faults
   are compiled out. The `.error` Swift lines are the data.
2. Note the deploy time T (local).
3. Use the Mac normally for at least 24 h. Rebases only happen when another
   client commits a mounted kTLD (another Mac, the kopia CLI), so note which
   ones did.
4. At about 12 h, check that lines are being kept:
   `cd gokopiafp && go run ./cmd/feedloss -start 'T'`. The replies count
   should be > 0.
5. At 24 h, collect (`.error` retention is limited, so don't wait days):
   ```sh
   mkdir -p build/feedloss
   /usr/bin/log show --start 'T' --style ndjson --info --predicate 'subsystem == "org.liqui.kopiabrowser" AND (eventMessage BEGINSWITH "workingSet." OR eventMessage BEGINSWITH "FEED " OR eventMessage BEGINSWITH "FAULT exitAfterFeedReply")' > build/feedloss/host-day.ndjson
   (cd gokopiafp && go run ./cmd/feedloss -ndjson ../build/feedloss/host-day.ndjson) | tee build/feedloss/host-day.txt
   (cd gokopiafp && go run ./cmd/feedloss -ndjson ../build/feedloss/host-day.ndjson -json) > build/feedloss/host-day.json
   ```
6. Count:
   - W2 rate = W2 hits / non-empty replies;
   - W3 rate = W3 hits / rebases;
   - also crash losses (pending), unfinished replies, and gaps "ahead".

   Record them here, then propose: nothing, a narrow fix, or 147 §5's
   journal.

**Limits.**
- If fileproviderd calls `currentSyncAnchor` after a lost reply and adopts
  that anchor, the gap check can't see the loss. The unfinished-reply count
  covers that case only when the Provider died.
- Rebase origin is not kept across a graceful close/reload (the IDs reload
  as plain pending).
- An `feedOwed` write can lag a crash by milliseconds.

### New bugs

- None.
