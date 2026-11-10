---
id: 160
title: "Persist the pending working-set changes when a session closes, reload them on open, and have the open/adopt reply tell the Provider to signal (147 journal stage 1: fixes loss windows W1, W1b, W4)"
status: backlog
priority: high
type: feature
created: 2026-11-10
updated: 2026-11-10
tags: [fileprovider, working-set, writer, session, 120]
---

## Goal

A graceful session close loses no working-set change. After a writer restart,
a domain reload or a Provider exit, every change that was marked but not yet
delivered reaches fileproviderd once the next session opens. The new Provider
is also told to signal the working set, so delivery doesn't wait for
fileproviderd to ask on its own.

## Context

- The user approved this on 2026-11-10 ("stage 1 is good", inline in 147
  Findings §5).
- [[147-fp120-working-set-feed-anchors-lifecycle]] Findings §1 and §5. Loss
  windows:
  - **W1:** `repo.close` drops the in-memory `itemUpd`/`itemDel` sets. This
    happens on writer SIGTERM, on redeploy, and on `Extension.invalidate()`.
  - **W1b:** the close-time flush commits edits that are still pending and
    never reports their clean transition.
  - **W4:** an adopted session with pending changes gives the Provider no
    reason to signal.
- Tests that currently assert each gap (`gokopiafp/session/feed_loss_test.go`):
  - `TestFeedLossRepoCloseDropsMarkedCleanTransition` (W1)
  - `TestFeedLossCloseFlushCommitIsNeverReported` (W1b)
  - `TestFeedLossAdoptGivesNoSignalForPendingChanges` (W4)
- [[156-invalidate-closes-writer-session]]: the most common W1/W1b trigger.
  Its fix (don't `repo.close` a writer session on `invalidate`) and this
  issue should land together. 156 narrows how often the trigger happens.
  This issue makes the close itself safe, whatever caused it.
- Code: `gokopiafp/session/session.go` (`markItems*`/`drain*` ~:196-314,
  adopt ~:796-813, close ~:1118); `app/KopiaExtension/Extension.swift`
  (open/adopt path, `signalEnumerator(.workingSet)`); `app/Writer/main.swift`.
- `design.md` Q3, §5.2; `runbook.md` §0.1.
- W2 and W3 (and whether 147 stage 2, a change journal, is needed) are
  measured first in [[162-measure-working-set-loss-windows-w2-w3]].

## Task

1. Flip the W1, W1b and W4 tests so they assert delivery. They should fail
   on the current code.
2. In `Session.close`, after the close-time flush has marked its clean
   transitions, write the pending updated and removed ID sets to a meta key
   in `store.bbolt`. Do it before `st.Close`, in the same bbolt transaction
   as other close-time state if possible.
3. On open, merge that key back into the pending sets (removed beats
   updated, as now) and delete it.
4. Add `pendingChanges: true` to the open and adopt replies whenever the
   sets aren't empty. In Swift, call
   `signalEnumerator(for: .workingSet)` when it's set.
5. Do it for both r/w (writer-hosted) and r/o (in-appex) sessions.
6. Update `design.md` §5.2 and `runbook.md` §0.1 in the same commit.

## Acceptance criteria

- The W1, W1b and W4 tests assert delivery and pass. `make test` is green.
- A Go test: mark changes, close, reopen with a fresh Manager. The first
  `workingset.changes` after the reopen returns exactly the marked IDs, and
  the open reply carries `pendingChanges`.
- Guest live check: edit a file in KopiaTest and restart the writer (or
  reload the domain) inside the 30 s debounce. The file's "waiting to
  upload" state clears without further edits, and the Provider log shows
  `workingSet.changes` reporting it after the reopen.
- The full runbook §10 gate on the branch, plus `actionaudit` (this touches
  the write path).

## Notes

- This doesn't cover W2 (the reply is lost after the drain) or W3 (a r/o
  Provider dies after a rebase). Those are 162.
- Never answer `.syncAnchorExpired` as part of this ([[144-sync-anchor-expired-tight-loop]]).

## Findings

Worked 2026-11-10 with [[156-invalidate-closes-writer-session]] (group A of
[[164-fp120-decisions-and-followup-fixes]], decision 1), branch
`worktree-agent-a9cc7623c6af95a39` from main 97063e95.

**What changed.**
- `Session.close`, after the close-time flush, writes the pending sets as
  JSON `{"updated":[…],"removed":[…]}` to meta key `pendingWorkingSet`, in
  the same drain batch as `lastGracefulCloseAt` (new `Store.SetMetas`: both
  keys queued under one lock). It merges with a key that is still set (a
  session closed before its open reloaded it). Removed beats updated.
- `opRepoOpen` calls `loadPendingChanges()` (merge into the sets, clear the
  key) for every session, r/w (writer) and r/o (in-appex) alike.
- The open and adopt replies carry `pendingChanges` when the sets aren't
  empty. Swift (`DomainSession.pendingChanges`, `Extension.session()`)
  signals the working set on it (after `capsResync`, which already signals).
- design.md §5.2 and runbook.md §0.1 updated in the same commit.

**Tests.** Before the fix (flipped asserts, stub loader):
```
--- FAIL: TestFeedLossRepoCloseDropsMarkedCleanTransition  lost across repo.close: [i1] (fileproviderd keeps isUploaded=false)
--- FAIL: TestFeedLossCloseFlushCommitIsNeverReported      committed by the close-time flush, never reported: [i1]
--- FAIL: TestFeedLossAdoptGivesNoSignalForPendingChanges  adopted session 1 holds pending i1, and the reply gives the Provider no reason to signal the working set
--- FAIL: TestPendingChangesSurviveCloseAndReopen          open reply lacks pendingChanges after a close with pending changes (rw and ro)
```
After: all pass, plus `TestNoPendingChangesOnCleanReopen`.
`TestPendingChangesSurviveCloseAndReopen` is the acceptance test: mark
(updated, and one updated-then-removed), close, fresh Manager, reopen. The
reply has `pendingChanges`, the first feed is exactly the marked IDs (removed
beats updated), a second feed is empty, the key is cleared. W2 and W3 still
assert their gap (162). Swift: `ExtensionTests.testCloseFlushCommitIsReportedAfterReopen`
(create, close → flush commits, reopen → `pendingChanges`, the feed carries
the item clean) passes on the guest.

`make test`: green on the rerun (session 195 s). The first full run timed out
the session package at 10 min while it shared the host with the guest build
and other agents. No dump was kept. `go test ./session/ -v` alone passed in
200 s, so the hang wasn't reproduced. If it recurs, take the goroutine dump.

**Live, guest (2026-11-10 PST):** 15:11:24 `createItem done item=i10
name=live160.txt`; 15:11:27 `pkill -x KopiaWriter` (inside the 30 s
debounce): `SIGTERM: closing 1 sessions`, Go `close: persisting pending
working-set changes: 1 updated, 0 removed` (the flush committed i10,
`snapshot.completed`), Provider `KopiaWriter went away`. 15:11:32 the new
writer: `cold start: graceful=true`, `repo.open: reloaded pending
working-set changes: 1 updated, 0 removed`; Provider `session has pending
working-set changes …; signalling the working set`, then
`workingSet.changes: +1 -0`. The "waiting to upload" state cleared with no
further edit. `actionaudit` clean (156 Findings).

### New bugs

- None.
