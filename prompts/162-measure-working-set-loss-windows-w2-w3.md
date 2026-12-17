---
id: 162
title: "Measure whether working-set loss windows W2 and W3 happen in practice; decide on actions only from the measurement"
status: open
priority: medium
type: research
created: 2026-11-10
updated: 2026-11-16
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
`worktree-agent-a0ad7a0c55f003dd3` from main a6fce596, commits eaad8218, 3fdea79d,
25b3efa7 and 3d2c84c7.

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
no FAIL lines. Swift (`make vm-test-swift ARGS=--fixture`, build
25b3efa7): ext 206 tests, 1 skipped, 0 failures; app 91, 0 failures. The new
tests `testFeedLogLineFormats` and
`testWorkingSetChangesReportsGapOnReAskFromOldAnchor` pass.

**Guest check (Task 3): done, 2026-11-10, guest macOS 27.2, build
3d2c84c7 (`make vm-health` healthy).** `make vm-feedloss-check` (quiet, w2,
w3) passed. feedloss over the run:

```
W2 hits: 2 (2 IDs) of 53 non-empty replies (3.77%)
W3 hits: 2 (2 IDs) of 1 rebases (200.00%)
lost at a non-graceful exit: 1 time(s), 1 IDs (W3 ones are in the W3 line)
replies: 53 non-empty (55 IDs, 49 from a rebase), 51 finished; rebases marked 50 IDs
unfinished replies: 2   (both the forced exits: "process logged nothing after it")
other: 0 gap(s) ahead, 1 enumerateChanges failure(s), 2 forced fault exit(s)
```

- **quiet**: a commit of 5 files, paged by 2. No gap, so no false hit
  across a paged run.
- **w2**: a write committed by the debounce. The Provider exited on the
  fault after the reply `+1 -0 anchor=4 from=3` arrived. The next Provider
  (writer session adopted) got the request from 3:
  `FEED GAP W2 from=3 built=4 lost +1 -0 fromRebase=0`.
- **w3**: another client's snapshot added 40 files at the root and deleted
  one. The feed paged by 1. The Provider exited on the first rebase page
  (`+0 -1 (more) batch 1 … fromRebase=1 rebaseMarked=…`). The next Provider
  logged `FEED GAP W2 W3 … lost +0 -1 fromRebase=1`. Then the session host
  was SIGKILLed with pages still pending, and the reopen logged `FEED LOST
  AT CRASH W3 +… fromRebase=…`. Afterwards the mount listed **39 of the 40
  added files**, so the loss is real and visible in fileproviderd's view.
  The kill landed late in the page run, so only 1 ID was pending.
- Rates in a forced run mean nothing: the "200%" is two hits on one
  rebase.
- `-golog` counts cover the whole log file, not the window, so they include
  earlier runs.
- **vm-e2e** (accept, write-accept) on 3d2c84c7: PASS. feedloss over its
  window: 0 W2, 0 W3, 0 unfinished, 2 replies (1 rebase). No false hit.
  `make vm-fixture` afterwards; healthy.
- 161's known W3 (one reply over 20,000 IDs crashing the Provider) should
  count 0 on this build: paging keeps every reply at `batch` IDs. Its
  20,100-file run wasn't repeated. The quiet and w3 paged runs, with no
  false gap, are the evidence that paging and the detector agree.

**How the W3 phase changed.** The first try turned the KopiaWriter off
(`--writer-unregister`), so KopiaTest would reopen read-only inside the
Provider (147's exact W3). It didn't: after the writer's SIGTERM, the
Provider logged `KopiaWriter went away` and then no request reached it for
2.5 min, so nothing reopened the session (poll-now and `ls` of the mount
included). That was not pursued further (not this issue; it may be what
runbook §0.1 says, that turning the writer off sends no signal). The phase
now SIGKILLs the session host (the KopiaWriter) on the guest instead. The
failure is the same: AdvanceBase is persisted and the changes exist only in
memory. The fault now keeps `feedBatchSize` when it fires, so the pages
after the exit stay small.

The fault exists in Debug builds only (`#if DEBUG`). The script refuses any
target that isn't a VM other than this Mac (`kern.hv_vmm_present`, platform
UUID).

**Host-day procedure: ready to start. The deploy needs the user's
go-ahead.**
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

**Host deploy for the host day (2026-11-11 07:55 local).**
- **Build:** main c707c79f as Release (`make release`), Developer ID,
  notarized and stapled; `spctl` says accepted. This includes 166 and 169.
- **dmg:** signing failed again on the duplicate Developer ID
  certificates. The app itself is fine.
- **Registration:** the ArchiveIntermediates copy was unregistered.
  pluginkit resolves the Provider to `dist/export`.
- **Domains:** none were mounted at deploy, so the user remounts. T for
  step 2 is the remount time, not the deploy time.

**Host day started:** T = 2026-11-11 08:00:00 local (EST), set by the
user. No other client commits to the mounted sources, so no rebases are
expected; W3 gets no host data and only W2 is measured. 12 h check: about
20:00. Collect: 2026-11-12 08:00 or soon after.

**Interim reading (2026-11-12 05:08).** `feedloss -start '2026-11-11
08:00:00'`: window 08:00:17 .. 16:31:32 (no extension lines after that until
05:00), 4 Provider processes. W2 0 of 47 non-empty replies (430 IDs); W3
n/a (0 rebases); 0 lost at a non-graceful exit, 0 unfinished, 0 gaps, 0
enumerateChanges failures. Light use: 0 of 47 only bounds W2 below ~6%. The
user expects usage to grow, so 162 stays open: collect the 24 h window
(step 5, saved to build/feedloss/), then repeat the collection over a
heavier-use period before deciding.

**Collected 2026-11-12 08:09** (build/feedloss/host-day.{ndjson,txt,json}): W2 0 of 31 non-empty replies (333 IDs); W3 n/a; 0 crash losses, 0 unfinished, 0 gaps. **The data is incomplete:** at 05:08 the same window had 47 replies starting 08:00:17; by 08:09 the window starts 08:57 with 31. The `workingSet.`/`FEED` lines are `.info` and were purged early under a ~100k-item bulk download's log volume (081/128 test). A longer or busier measurement needs these lines at a persisted level (`.default`/notice) or in the Go log file, else heavy use (exactly the case of interest) erases its own evidence. Proposed next: raise those lines to `.default`, then measure over a heavier-use period.

## Update 2026-11-16: the log store is the limit, not the log level; waiting for a rebase-heavy period

**The 2026-11-12 reading was wrong about the cause.** The `workingSet.changes`, `workingSet.finished` and `FEED …` lines are already logged at `.error` (`Enumerator.swift`, `extLog.error`). They are lost because the host's persisted log store is size-capped: `/private/var/db/diagnostics/Persist` is about 500 MB in 51 files, and on 2026-11-15 the oldest file was from 05:52 that day, which is about 7 hours of history. Lines at every level go when a file rotates out. On 2026-11-15 there were no Provider lines at all before 05:47, even though the domains had been mounted since 2026-11-13. Raising the level would change nothing.

**Data so far (host, Release, no rebases):**
- 2026-11-11 08:00–16:31: W2 0 of 47 non-empty replies (430 IDs).
- 2026-11-15 05:47–07:23 (3e1d7c6b): W2 0 of 20 non-empty replies (2,350 IDs). 20 finished, 0 unfinished, 0 gaps, 0 crash losses.
- W3: no host data, because nothing has rebased.

**Decision (user, 2026-11-15):** W2 is adequately measured for now: 0 hits in every sample. 162 stays open for W3. The user will report when a period of heavy rebase activity happens (another client committing to a mounted source). We then run the analysis below straight away, before the log rotates.

### When the user reports heavy rebase activity

Do this at that time, not later. The store holds hours, not days.

1. **Check what the log still holds before trusting any count.**
   - `ls -lt /private/var/db/diagnostics/Persist | tail -1` shows the oldest file time. If that is after the start of the rebase period, the start is already gone; say so and record only the part that is left.
   - Find the first and last kept Provider lines:
     `/usr/bin/log show --start '<period start>' --style compact --predicate 'subsystem == "org.liqui.kopiabrowser" AND process == "Provider"' | sed -n '2p;$p'`.
   - Count the feed lines per hour (same predicate as below, piped through `awk '{print $1, substr($2,1,2)}' | sort | uniq -c`). Look for hours with no lines inside a period when the user was active: those are rotation holes, not quiet hours.
2. **Save the window at once:**
   ```sh
   mkdir -p build/feedloss
   /usr/bin/log show --start '<period start>' --style ndjson --info --predicate 'subsystem == "org.liqui.kopiabrowser" AND (eventMessage BEGINSWITH "workingSet." OR eventMessage BEGINSWITH "FEED " OR eventMessage BEGINSWITH "FAULT exitAfterFeedReply")' > build/feedloss/rebase-<date>.ndjson
   (cd gokopiafp && go run ./cmd/feedloss -ndjson ../build/feedloss/rebase-<date>.ndjson) | tee build/feedloss/rebase-<date>.txt
   ```
   If the period is longer than about 6 hours, save it every few hours with non-overlapping `--start`/`--end` windows, and run feedloss over the joined file.
3. **Read the contents, not just the totals:**
   - The `window:` line printed by feedloss has to cover the rebase period. If it starts late, the early part rotated out.
   - `rebases` has to be > 0. If it is 0, check that the other client's commits actually reached this Mac: look for poll/rebase lines from the Provider in that window, and confirm that the commit times fall inside it.
   - Any `FEED GAP W2 W3` or `FEED LOST AT CRASH W3` line: note the Provider pid and the time. Then check the surrounding lines for the exit (crash, reload, memory limit) and whether the mount shows the items concerned (cross-check with `fileproviderctl`, not the store alone).
   - `unfinished replies` where the process kept logging may mean fileproviderd adopted `currentSyncAnchor` (see Limits). Inspect each one.
   - Also note the number of Provider processes and why each one started.
4. **Record** the counts and rates here (W3 = hits / rebases, plus crash losses and unfinished replies), with the window actually covered. Then propose: nothing, a narrow fix, or 147 §5's journal, for the user to decide.
