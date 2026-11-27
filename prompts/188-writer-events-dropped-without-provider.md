---
id: 188
title: "KopiaWriter drops a session's events while no Provider is attached: commits leave no log line, and commit.blocked / source.missing / source.restored never reach the app's flags"
status: open
priority: medium
type: bug
created: 2026-11-27
updated: 2026-11-27
tags: [writer, xpc, events, observability, backing, picker, 156, 075]
related: [183, 156, 075, 124, 160]
---

## Seen (host, 2026-11-24, during the 183 live check)

Two slices of `rjkroege@adaskin:/a` mounted r/w, host Release c1bbbbfa
(build 3692). A commit ran in KopiaWriter right after fileproviderd had
invalidated the Provider (`repo.detach`). The snapshot is in the
repository (`/usr/local/bin/kopia snapshot list 'rjkroege@adaskin:/a'`),
but no log anywhere records it: no `go event: snapshot.started` /
`snapshot.completed` in the Provider's log, nothing in
`writer-stderr.log` except the startup line. A CONFLICT at that moment
would have gone unreported the same way.

## Mechanism

Since 124 the Go session layer runs in KopiaWriter, and since 156 a
session outlives its Provider: `invalidate()` sends `repo.detach`, the
session stays open, uploads and debounced commits keep running, and the
next `repo.open` of the domain adopts it.

Events go writer → Provider only (`app/Writer/main.swift`,
`Peers.deliver`): an event with a session handle goes to the peer that
owns that handle, and `Peers.detached` / `Peers.remove` clear the owner.
The comment says so: "events of a session whose Provider is gone are
dropped: its next repo.open adopts the session and re-reads state". There
is no queue and no replay.

The Provider is where events take effect (`Extension.handleGoEvent`,
`app/KopiaExtension/Extension.swift`):

| Event | What the Provider does | Lost while detached means |
|---|---|---|
| `snapshot.started` / `snapshot.completed` | signals the working set (badges) | no log line; badges catch up on the adopt's own working-set signal (`pendingChanges`, 160) — probably harmless |
| `snapshot.failed` | not handled (default) | no log line |
| `conflict.detected` | logs `CONFLICT` | conflict not reported anywhere (stats records `ConflictEvent`, see below) |
| `commit.blocked` | `Shared.setCommitsBlocked(domain, true)` | **the picker never says commits are blocked** |
| `source.missing` (subpath) | `Shared.setSubpathMissing(domain, true)` | **the picker never says the subpath is missing** |
| `source.restored` | clears those flags | **a flag set earlier stays set** |
| `rename.parked.unresolved` | logs an error | not reported |

The backing transitions are the real bug. `session/backing.go` reports
each transition once and keeps the state in the store's meta bucket so a
relaunch doesn't re-report it. So when a transition happens while
detached, the adopt (`Manager.adopt`, `session/session.go`) returns
`handle`, `root`, `baseManifest`, `readOnly`, `capsResync` and
`pendingChanges`, but no backing or commit-blocked state, and the Shared
flag stays wrong until the next transition.

Making it worse on Release: `KopiaFFI.setLoggingEnabled(false)` (under
`#if !DEBUG` in `app/Writer/main.swift`) turns off the Go log, so the
writer's own record of a commit is gone too. The stats log
(`s.rec.Record`, runbook §5) does record snapshots and conflicts in the
writer; check whether that's enough to tell a commit happened (it wasn't
looked at on 2026-11-24).

How often a session is detached: fileproviderd invalidates the Provider
whenever it's idle and relaunches it under load (design §8), so detached
windows are common, and a debounced commit (30 s quiet, 5 min cap) lands
in one easily.

## Fix options (to decide)

1. **Carry the state on the adopt.** `adopt` adds the current backing
   state (`backingMissing`, subpath missing, commits blocked) to
   repo.open's answer; the Provider sets the Shared flags from it on every
   open, adopted or fresh. Fixes the flags, not the log lines. Small.
2. **Writer sets the flags itself.** The writer is in the App Group too;
   it could call `Shared.set…` when it sees these events, owner or not.
   Then the Provider's handling becomes redundant for them. Also small,
   but splits the event handling across two processes.
3. **Queue per session while detached, replay on adopt.** Bounded queue
   in `Peers`; flush to the adopting peer. Fixes everything including
   CONFLICT logging, but replaying `snapshot.*` late is noise, and a
   session that is idle-closed loses its queue anyway.
4. **Writer logs its own events** to the unified log (`wlog`, which isn't
   disabled on Release) for the kinds that matter (snapshot.completed,
   conflict.detected, commit.blocked, source.*). Pure observability,
   complements 1 or 2.

Recommendation: 1 + 4. 1 makes the flags right on every open; 4 means a
commit or conflict always leaves a trace.

## Verify

- Go test: a backing transition while no Provider holds the session
  shows up in the next adopt's answer.
- Swift test (`handleGoEvent` / open path): repo.open's answer sets and
  clears the Shared flags.
- Guest: KopiaTest r/w; let the Provider be invalidated (or `pkill
  -KILL -x Provider`), delete the source's snapshots with `make vm-kopia`
  so the next commit raises `source.missing`, then attach again: the
  picker shows it. Then restore and check the flag clears. With 4: the
  writer's unified log has the commit and the transition.
- Full runbook §10 list before merging.

## Workaround until fixed

When the Provider log is quiet about a commit, ask the repository:
`/usr/local/bin/kopia snapshot list 'rjkroege@adaskin:/a'`.
