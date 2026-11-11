---
id: 168
title: "Adopting a session in repo.open isn't counted as in flight, so an adopt racing repo.closeDomain can return a handle that is already gone"
status: backlog
priority: low
type: bug
created: 2026-11-10
updated: 2026-11-10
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


