---
id: 152
title: "item.get (and other ops) on a session that is closing answer not-found, which makes fileproviderd delete the item's disk copy"
status: done
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-15
tags: [fileprovider, not-found, session-close, writer, invariants, 120]
---

## Goal

A request that is already running when its session closes must never answer
`not-found`. It must finish first, or fail with a transient code.

## Context

- Found by [[146-fp120-item-builders-item-for]] (120 sub-prompt A, Findings
  "not-found audit" case 3). Invariant I3 in
  [[120-sanity-check-extension-fileproviderd-communication]]: `not-found`
  only ever means "really gone".
- `NSFileProviderReplicatedExtension.h`, `itemForIdentifier`: on
  `noSuchItem` "the system will consider the item has been removed from the
  domain and will attempt to delete it from disk".
- Code:
  - `gokopiafp/store/store.go` `getLocked` turns any `db.View` or decode
    error into "not found".
  - `gokopiafp/session` `withSession` hands out the session pointer without
    counting requests in flight.
  - Close paths: `Extension.invalidate()` and `reopenThroughWriter()` (both
    off `queue`); the writer's SIGTERM close-all (`app/Writer/main.swift`
    ~:212-221); repo.open's "reopened with a different configuration"
    close.
- Also affected: `dir.enumerate`, `content.ensure` and the write ops'
  lookups.

## Task

1. Turn the throwaway reproduction from 146 into a real Go test: take the
   `*Session`, `repo.close` the handle, then `opItemGet` must not answer
   `not-found`.
2. Fix it:
   - Add an in-flight counter (RWMutex or WaitGroup) on Session that
     `close` waits on.
   - `getLocked` reports "store closed" and "read error" as errors distinct
     from "no such record", and the ops map those to a transient code
     (`op-failed`/unreachable), not `not-found`.
3. Check every op that can answer `not-found` from a store lookup.

## Acceptance criteria

- The Go test fails before the fix and passes after, in `make test`
  (with `-race`).
- No op answers `not-found` for a store or read error.
- `design.md` §4 or §5 notes the close ordering.

## Notes

- Not observed live. Read from code, plus a reproduction in a throwaway test.
- Follow the 121/120 rules: failing test first; live check with the user
  before calling it done.

## Findings

Worked 2026-11-10 (group E of [[164-fp120-decisions-and-followup-fixes]]),
branch `worktree-agent-aa7d09e1328f68177` from main a177d75a (after group A).
Done as proposed.

**What changed.**
- `Session.inflight` (WaitGroup): `withSession` and `Manager.Read` count a
  request under `Manager.mu` while the session is registered (`Manager.enter`).
  Every close path (`repo.close`, `repo.closeDomain`, reconfigured
  `repo.open`, `reapIdle`, `Manager.Close`) removes the session from the
  table under `Manager.mu` first, so a later request gets `bad-handle` and no
  count is added after the wait. `Session.close` then waits up to
  `inflightCloseGrace` (15 s) before the debounce flush and store close.
- `store.ErrClosed` and `Store.Lookup`/`Store.Err`: `Close` sets `closed`
  first; `lookupLocked` answers `ErrClosed`, a read/decode error, or
  `ErrUnknownItem` only for a real absence. `Register`, `Graft`,
  `CreateFile/Symlink/Dir`, `Rename`, `DeletePurged` and `MarkEnumerated`
  pass a closed/read error through instead of `ErrParentNotFound` /
  `ErrUnknownItem` / nil.
- Ops: every `not-found` from a store lookup goes through
  `Session.lookupLive` (item.get, content.ensure, dir.enumerate,
  hierarchy.evictable, debug.subtree, package.materialize,
  history.putback.resolve, item.modify): not-found only for absence or a
  tombstone, else `op-failed` (Swift default → `.serverUnreachable`).
  item.create/rename answer op-failed via the store change; item.delete no
  longer answers "already gone" success on a closed store. dir.enumerate
  checks `Store.Err()` after listing (ChildrenOf can't report it; an empty
  listing would read as every child deleted). `kfp_read` answers -5, not -3.
- `Session.close` is idempotent (`closeOnce`). Found while writing the test:
  a second close wrote meta to the closed store and hung in `Store.Flush`.
- No Swift change: `op-failed` and `read--5` already map to
  `.serverUnreachable`; `bad-handle` maps to `.notAuthenticated` (not "gone";
  see New bugs).

**Tests (failing first, then passing):** `session/closing_test.go`,
`store/closed_test.go`. Before the fix (with stubs so they compile):
```
--- FAIL: TestOpsOnClosedSessionNeverAnswerNotFound
    item.get on a closed session answered not-found (no item "i1")
    dir.enumerate root ... not-found (no item "root")
    content.ensure / hierarchy.evictable / debug.subtree / package.materialize ... not-found
    item.create on a closed session answered not-found (creating item: "root": unknown parent)
    item.modify rename / content ... not-found
    item.delete on a closed session succeeded; want a transient error
--- FAIL: TestCloseWaitsForInFlightRequest
    repo.close returned while a dir.enumerate was still running on the session
--- FAIL: TestCloseGivesUpOnStuckRequestWhichThenFailsTransiently
    dir.enumerate on the store closed under it succeeded; want op-failed
--- FAIL: TestLookupDistinguishesAbsentFromClosed
    Lookup after Close = unknown item; want ErrClosed
    CreateFile/CreateDir/CreateSymlink/Register on a closed store = "root": unknown parent
    Delete on a closed store = item "i1": unknown item
```
(The last case of the third test is the enumeration hazard: an empty listing
answered OK on a store closed mid-request.) After: all PASS; `make test`
PASS (session 308 s); `go test -race ./session/ ./store/` PASS (session 917 s, no race reports).

**Guest (build bbed65f7 = this branch):** `vm-test-swift ARGS=--fixture`
ext 192 tests, 1 skipped, 0 failures; app 91, 0 failures. `vm-e2e` PASS
(accept, write-accept). `actionaudit` on the writer log over a fresh
create/modify/rename/delete window (15:54:41–15:55:25 PST, manifest
213bf58b): 0 missing, 0 unexplained, 0 mismatch. No `still has requests
running` or `answering op-failed, not not-found` line in the guest logs
across the run (7 `repo.closeDomain` closes). `vm-fixture` restored.
Not checked live: a request actually racing a close (it needs a request in
flight at the close instant; the Go tests cover it).

### New bugs

- **`bad-handle` maps to `.notAuthenticated`, and the Provider keeps the
  stale handle** (Swift, `Extension.mapError`). A request that took the
  `DomainSession` before `reopenThroughWriter()` closed it (in-process r/o →
  writer), or before `repo.closeDomain`/a reconfigured open closed a writer
  session, reaches Go after the removal and gets `bad-handle`. That is not
  "item gone", but `.notAuthenticated` tells fileproviderd the domain needs
  sign-in, and nothing calls `signalErrorResolved` for it. For domain
  removal it doesn't matter; for `reopenThroughWriter` the window is narrow
  (cachedSession is already nil, so the next request reopens). Proposal: on
  `bad-handle` for the cached session's handle, drop `cachedSession` and
  answer `.serverUnreachable`. Not changed here (Swift, outside 152's scope).
- **Adoption racing `repo.closeDomain`** (`opRepoOpen`): the adopt path
  reads `prev` outside `Manager.mu` and isn't counted in flight, so an open
  adopting a session that `closeDomain` is closing returns a handle that is
  already gone (next request: `bad-handle`). Only during domain removal.

## Update 2026-11-12

- Unchanged in code since the merge (67fafc3e). No later commit touches `inflight`/`lookupLive`/`ErrClosed`. It is in the host Release c707c79f, deployed 2026-11-11 (89cb1086), so a host check is now possible.
- Live check left (user): after normal use plus one domain unmount or remove on the host, grep the writer log for `answering op-failed, not not-found` / `still has requests running`, and confirm no local copy vanished. Then mark it done.

## Live check 2026-11-15 (host, Release 3e1d7c6b): done

The user did some ops and then unmounted debugexercise (06:47:04). Unified log, 05:40–06:50:

- No `answering op-failed, not not-found`, `still has requests running`, `not-found`, `noSuchItem` or `bad-handle` line in any process.
- Three closes:
  - Writer `repo.closeDomain`: handle 3 (06:23:18) and handle 1 (06:40:07, a Provider up since 05:45). Both Providers were idle at the close.
  - debugexercise (9EA40F28): the Provider never opened a session (it only answered trash enumerator calls). `Extension.invalidate()` closed it, and the writer's closeDomain answered `closed:false`. Unmount check: entries=13379 linked=0 failed=0.
- So nothing went wrong, but no request actually raced a close live. That race is covered by the Go tests (`session/closing_test.go`, `store/closed_test.go`).
- `no DomainConfig for domain …` bursts at 06:36:35 and 06:40:15 on two newly added domains are the known startup race (013, 065). Their sessions opened about 1 s later.

The two New bugs above (`bad-handle` → `.notAuthenticated` keeping a stale handle; adoption racing `repo.closeDomain`) were filed as 177 and 178 (2026-11-15), but those duplicate 167 and 168 (filed 2026-11-10 from the same finding) and are superseded by them.

