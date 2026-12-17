---
id: 168
title: "Adopting a session in repo.open isn't counted as in flight, so an adopt racing repo.closeDomain can return a handle that is already gone"
status: done
priority: low
type: bug
created: 2026-11-10
updated: 2026-11-16
tags: [session, writer, lifecycle, race, 164]
---

## Goal

`repo.open` never returns a handle a concurrent close has removed.

## Context

Found by group E (prompts/152 Findings), not fixed there. See design.md §5
"Close ordering" and gokopiafp/session/lifecycle.go (prompts/156).

- The adopt path in `opRepoOpen` reads the previous session outside
  `Manager.mu`, and the adopt isn't counted as an in-flight request.
- So adopting a session that `repo.closeDomain` is closing can return a
  handle that is already gone. The next request then gets `bad-handle`
  (see 167).
- Only during domain removal.

## Task

Take the adopt decision under `Manager.mu` (or count it with
`Manager.enter`), and fall through to a fresh open when the session is
closing. Test first, racing an adopt against `repo.closeDomain`.

## Acceptance criteria

- The race test fails before and passes after; `go test -race` clean.

## Notes

- Same area as 167; can be one group.

---

- when does a close happen?
- which component does this?
- which component is calling open?

### Answers (2026-11-11)

All of this happens in KopiaWriter's Go `session.Manager`
(`gokopiafp/session/lifecycle.go`, `session.go`). A writer-hosted session
outlives the Provider.appex that opened it.

**When does a close happen, and which component starts it?**

| Trigger | Sent by | Go entry |
|---|---|---|
| Domain removal | KopiaBrowser.app, after removing the domain and before deleting its state dir (`KopiaBrowserApp.swift:394` → `WriterClient.closeDomainSession`) | `opRepoCloseDomain` (`lifecycle.go:245`) |
| Same domain reopened with a different config (source, subpath, r/o, manifest) | Provider.appex's `repo.open` | `opRepoOpen` closes the old session (`session.go:~945`) |
| Idle: detached for 30 min with nothing left to commit | KopiaWriter itself (`reapLoop`) | `reapIdle` |
| Writer exit (SIGTERM) | launchd / KopiaWriter | `Manager.Close` |

Provider.appex's `invalidate()` doesn't close the session. It sends
`repo.detach`, and the session stays open for the next Provider to adopt.

**Which component calls open?** Provider.appex, through
`Extension.session()` → `DomainSession.open` → XPC `repo.open` to
KopiaWriter. It does this on the first request after the extension starts
or after it dropped its cached session (writer lost, reopen through the
writer). If KopiaWriter already holds a session for that stateDir with
the same config, `opRepoOpen` adopts it (`session.go:~914`) instead of
opening a new one.

**The 168 race:**

- KopiaBrowser.app removes domain D, which sends `repo.closeDomain` to
  KopiaWriter.
- At the same moment, a Provider.appex for D (still alive, or relaunched
  by fileproviderd during the removal) sends `repo.open`.
- `opRepoOpen` finds the session in `byStateDir`, drops `m.mu`, and
  returns its handle.
- Meanwhile, `opRepoCloseDomain` closes that session.
- The Provider now holds a dead handle, which leads to 167 case 2.

`reapIdle` is already guarded: it re-checks `detachedAt` under `m.mu`.
`closeDomain` isn't. Only domain removal can trigger the race, which is
why it's low priority.



## Update 2026-11-16

[[178-adoption-races-repo-closedomain]] (filed 2026-11-15) was a duplicate and is superseded by this issue. It added:
- Where: `opRepoOpen`'s adopt path (`session.go` about :907–944). `prev` is looked up under `Manager.mu`, but `prev.st.Get(store.RootID)`, `itemFromRecordLive` and `hasPendingChanges` run after `m.mu.Unlock()`, outside `Session.inflight`.
- Since 152, a closed store answers an error rather than a missing record. So the likely outcome is `op-failed` from the root lookup, or a stale handle. It doesn't lose data.
- Concrete fix: adopt through `Manager.enter` while the session is still registered (under `m.mu`). After the answer is built, re-check that `m.sessions[prevHandle]` is still `prev`, and if not, fall through to a fresh open.
- Verify: the `-race` test above, `make test`, then the full runbook §10 list.

## Done 2026-11-16

Merged with 167 (main d9df0129), not pushed.
- `opRepoOpen` decides to adopt under `Manager.mu` and counts the adopt in `prev.inflight` there. So `Session.close`'s `waitInflight` waits for the answer.
- `Manager.adopt` builds the answer, then re-checks `m.sessions[prevHandle] == prev`. If a close removed the session, adopt releases its count, waits for that close through `closeOnce` (so the store is closed before it is reopened), and the open falls through to a fresh session.
- `adopt_race_test.go` (`TestAdoptRacingCloseDomainNeverReturnsAClosedHandle`) uses the `adoptPauseHook` test hook.
  - On the old code it fails: it answered the closed handle 1 with an empty root.
  - Now it passes 3 out of 3 runs with `-race`, answering a fresh handle.
- Gate: as in 167.
