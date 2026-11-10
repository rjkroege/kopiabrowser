---
id: 156
title: "Extension.invalidate() closes the KopiaWriter session: every graceful Provider exit drops the working-set feed, commits pending edits with no report, and holds sessionLock across an upload"
status: backlog
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, writer, working-set, invalidate, lifecycle, 120]
---

## Goal

A graceful Provider exit (`invalidate()`) must not lose working-set changes
or block on an upload. The writer session should outlive the Provider, as
designed.

## Context

- Found by [[147-fp120-working-set-feed-anchors-lifecycle]], loss windows
  W1 and W1b (`gokopiafp/session/feed_loss_test.go`).
- `app/KopiaExtension/Extension.swift` `invalidate()` (~:334-343) sends
  `repo.close` to the writer. `session.go` close (~:1118) flushes and commits,
  then drops `itemUpd`/`itemDel`. The clean transition of the flushed edits is
  never reported, and `sessionLock` stays held while the flush waits on the
  upload.
- [[120-sanity-check-extension-fileproviderd-communication]] I5. 147's
  journal proposal, stage 1 (persist pending sets on graceful close, reload
  on open, `pendingChanges` in the open/adopt reply so the Provider signals),
  covers W1, W1b and W4 together.
- 147's live check on the guest: no idle invalidate happened within 75 s, so
  how often this occurs is still unmeasured.

- **User decision (2026-11-10, [[164-fp120-decisions-and-followup-fixes]] #3):** invalidate no longer closes a writer session. The writer closes a session on domain removal or reconfiguration, on writer exit (after 160 has saved the pending sets), and after 30 min with no Provider attached and nothing pending.

## Task

1. Land together with [[160-persist-pending-working-set-changes-on-close]] (147 stage 1, approved 2026-11-10). The candidate minimal fix:
   for writer-hosted sessions, `invalidate` drops the handle without
   `repo.close`. The writer keeps the session, and the next Provider adopts
   it (the existing adopt path).
2. Use 147's W1/W1b tests as the failing tests. They currently assert the gap.
   Flip them to assert delivery.
3. Measure invalidate frequency on the guest (log `invalidate` at `.error`
   for a day of normal use).

## Acceptance criteria

- The W1/W1b tests assert delivery and pass.
- No `repo.close` from `invalidate` for writer sessions, or a documented
  reason it stays.
- A live check on the guest: an edit made just before a Provider exit has
  its badge cleared after the commit.

## Notes

- Interacts with [[152-item-get-on-closing-session-answers-not-found]]:
  closing while requests run.

## Findings

Worked 2026-11-10 (group A of [[164-fp120-decisions-and-followup-fixes]],
with [[160-persist-pending-working-set-changes-on-close]]), branch
`worktree-agent-a9cc7623c6af95a39` from main 97063e95. Decision 3 done as
written.

**What changed.**
- `Extension.invalidate()` calls `DomainSession.release()`: a writer session
  gets `repo.detach` (no flush, no upload wait under `sessionLock`); an
  in-process (r/o) session still gets `repo.close`.
- Go (`session/lifecycle.go`): `repo.detach` marks the session detached;
  adoption in `repo.open` re-attaches it under `Manager.mu`. The writer closes
  a session:
  - on domain removal: new op `repo.closeDomain {stateDir}`. The app sends
    it through `WriterClient.closeDomainSession` after `NSFileProviderManager
    .remove` succeeds and before it deletes the state dir
    (`WriterAgent.closeSessionThenRemoveState`, used by `removeDomain`,
    `removeDomains` for a repository switch, `--reset-domains`,
    `--remove-domain-id`). For a switch, the next removal waits for the
    close, so the flush still lands in the outgoing repository;
  - on a reconfigured open (unchanged, `opRepoOpen`);
  - on exit (SIGTERM → `repo.close` per session, persisting the pending sets, 160);
  - idle close (`reapIdle`, ticker every minute, started by the first
    detach): detached for ≥ 30 min and nothing to commit.
- KopiaWriter (`Writer/main.swift`): tracks `repo.detach`/`repo.closeDomain`
  in `Peers`; a peer whose connection goes invalid while still owning
  sessions (a Provider that died without invalidate) gets them detached, so
  the idle close applies.

**Interpretation to confirm:** "nothing pending" for the idle close means no
uncommitted edits (dirty records, excluding records stuck failing commit as
at open) and no upload in flight. Pending working-set changes don't keep a
session open: with 160 the close persists them, so they would otherwise block
the close forever (no Provider drains them).

**Tests (failing first, then passing).** Before the fix (stubs only):
```
--- FAIL: TestRepoDetachKeepsSessionAndAdoptReattaches  op repo.detach failed: unknown-op
--- FAIL: TestRepoCloseDomainClosesByStateDir           op repo.closeDomain failed: unknown-op
--- FAIL: TestIdleCloseDetachedSession                  op repo.detach failed: unknown-op
--- FAIL: TestIdleCloseWaitsForUncommittedEdits         op repo.detach failed: unknown-op
```
After: all pass (`session/lifecycle_close_test.go`, plus
`TestIdleCloseKeepsAttachedSession`). The idle tests were first written on
the fakeRepo and moved to the fixture: on the fake the hydrated root has an
empty base name, so it counts as moved (dirty) forever, a fake-only artefact.
Swift: `ExtensionTests.testInvalidateDetachesAWriterSessionAndTheNextProviderAdoptsIt`
(an in-process stand-in transport records ops: `repo.detach`, no
`repo.close`, the next Extension adopts the same handle) passes on the guest.

**Live, guest (build 97063e95-dirty = this branch's tree, 2026-11-10 PST):**
- 15:09:10 `createItem done item=i9 name=live156b.txt`, then
  `--reload-domains`: 15:09:11 `invalidate: detaching session 2`, writer
  `repo.detach handle 2 … session stays open`. No `repo.close`. The writer
  committed i9 by the debounce with no Provider attached. 15:10:51 the next
  Provider: `repo.open: adopting open session 2 … (pendingChanges=true)`,
  `session has pending working-set changes …; signalling the working set`,
  `workingSet.changes: +1 -0`: the badge-clear for the edit made before the
  exit reached fileproviderd.
- Domain removal (vm-test-swift's `--reset-domains`, 15:06:03): Provider
  `invalidate: detaching session 1`, then the app's `repo.closeDomain closed
  handle 1`. vm-package-roundtrip (remounts) and vm-e2e also pass.
- **Invalidate frequency (Task 3, partial):** a Provider started only by a
  working-set signal was invalidated 5.3 s after its last request (15:10:51 →
  15:10:57). The long-lived KopiaTest Provider (pid 57312) was not idle-
  invalidated in ~3 min of quiet. A day-long count is still open (162 counts
  log lines).

**Gate on this build:** `make test` (see 160 Findings), `make vm-test-swift
ARGS=--fixture` (ext 192 tests, 1 skipped, 0 failures; app 91, 0 failures),
`vm-ui-smoke` PASS, `vm-package-roundtrip` PASS, `vm-e2e` PASS (accept,
write-accept), `actionaudit` on the guest writer log: 0 missing, 0
unexplained, 0 mismatch (158 info: rebase prev manifests from earlier fixture
resets). The guest ran the uncommitted tree; main should redeploy the
committed branch for its own merge gate.

### New bugs

- None found. Note for 152 (group E): the idle close and `repo.closeDomain`
  close a session that has no Provider, so no request should be in flight,
  but a request racing `repo.closeDomain` would still get `bad-handle`.
