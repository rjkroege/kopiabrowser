---
id: 178
title: "repo.open adopting a session races repo.closeDomain and can return a handle that is already gone"
status: superseded
priority: low
type: bug
created: 2026-11-15
updated: 2026-11-16
tags: [writer, session-close, adoption, race]
related: [152, 156, 177]
---

Split from [[152-item-get-on-closing-session-answers-not-found]] (New bugs). Not observed live; found by reading the code. It can happen only during domain removal.

## Problem

In `opRepoOpen` (`gokopiafp/session/session.go`, the "adopting open session" path, around :907–944), `prev` is looked up under `Manager.mu`, but the adopt work runs after `m.mu.Unlock()`:

- `prev.st.Get(store.RootID)`, `itemFromRecordLive` and `hasPendingChanges` all run outside the lock;
- that work isn't counted in `Session.inflight` (152's in-flight counter).

So a `repo.closeDomain` running at the same moment can remove the session and close its store while the adopt is still building its answer. The open then returns `prevHandle`, which is already gone, and the Provider's next request gets `bad-handle` (see [[167-bad-handle-maps-to-not-authenticated-and-keeps-stale-handle]] for what Swift does with that). Since 152, a closed store answers an error, not a missing record, so the likely outcome is `op-failed` from the root lookup or a stale handle, not data loss.

## Proposal

Adopt through `Manager.enter` (count the adopt as in flight while the session is still registered, under `m.mu`), and re-check after building the answer that `m.sessions[prevHandle]` is still `prev`; if not, fall through to a fresh open.

## Verify

- Go test (`-race`): a `repo.open` adopting a session while `repo.closeDomain` closes it either returns a live handle or opens a new session; it never returns a handle that later answers `bad-handle`.
- `make test`, then the full runbook §10 list before merging.

## Superseded 2026-11-16

A duplicate of [[168-adopt-races-repo-closedomain]], which was filed on 2026-11-10 from the same 152 finding. The details found here that weren't in it were copied there. Work it there.
