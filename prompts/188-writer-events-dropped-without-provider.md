---
id: 188
title: "KopiaWriter drops a session's events while no Provider is attached: commits leave no log line, and commit.blocked / source.missing / source.restored never reach the app's flags"
status: done
priority: medium
type: bug
created: 2026-11-27
updated: 2026-11-29
tags: [writer, xpc, events, observability, backing, picker, 156, 075]
related: [183, 156, 075, 124, 160]
---

## Restart notes (2026-11-29)

**State.** Nothing started on 188, and there is no branch. main is at
b7872c01 (187 closed), not pushed. The host runs Release 680d200d (build
3742) with bins, debugexercise and vmimages mounted. The guest runs
ff031416 (fix-187; same code as main), fixture fresh, healthy. Start with
`git checkout -b fix-188 main`, then `make vm-deploy && make vm-health`.

**Read first:** this whole file, including any Update sections at the
bottom; prompts/075 (backing states and the picker's flags); 156 (a
session outlives its Provider); 160 (`pendingChanges` on the adopt);
runbook §10 (the merge gate).

**Decide before coding.** The fix options below are still "to decide".
The recommendation is 1 + 4. Ask the user. Don't start on 2 or 3
without their say.

**Code, checked against main on 2026-11-29:**
- **The writer drops events.** `app/Writer/main.swift`:
  - `Peers.deliver` (~line 86) sends an event with a handle only to the
    handle's owner. `Peers.detached` (~66) and `Peers.remove` (~56) clear
    the owner.
  - `wlog` (line 29) is the writer's unified-log Logger, and it stays on
    in Release. Only the Go log is turned off there:
    `KopiaFFI.setLoggingEnabled(false)`, line 39, under `#if !DEBUG`.
- **The Provider acts on events.** `Extension.handleGoEvent`
  (`app/KopiaExtension/Extension.swift`, ~288).
  - `source.missing` and `source.restored` set or clear
    `Shared.setSubpathMissing` only when `what == "subpath"`.
  - `source.restored` with any other `what` clears
    `Shared.setCommitsBlocked`.
  - `commit.blocked` sets `Shared.setCommitsBlocked`.
  - The flag setters are in `app/Shared/` (~115, ~133). They no-op
    when the value doesn't change.
- **The state lives in the store's meta bucket.**
  `gokopiafp/session/backing.go`:
  - `metaBackingMissing`, `metaCommitsBlocked`, `metaSubpathMissingIn`.
  - `noteBacking` (~97) reports each transition once.
  - `commitsBlocked()` (~199) and `backingMissing()` (~90) read the state.
  - `metaBackingMissing` doesn't record *which* backing went missing.
    For option 1 the subpath flag is `s.subpath != "" &&
    s.backingMissing()`, but check `noteBacking`'s callers first: a
    subpath domain may also see `what == "source"` (no snapshots at all).
- **repo.open's answer is built in two places.**
  `gokopiafp/session/session.go`: `Manager.adopt` (~251, the map at
  ~288–292) and a fresh open (~1153–1155). Both carry `capsResync` and
  `pendingChanges` today. Add the backing fields to both.
- **Swift reads repo.open's answer** in `DomainSession.open`
  (`app/KopiaExtension/DomainSession.swift`, ~175–190; the result struct
  is at ~79–82). Make the new fields optional (`?? false` is wrong here:
  absent means "unknown", so leave the flag alone). When present, set
  and clear the Shared flags on every open.

**Option 4 (writer logs):** in `Peers.deliver`, before the owner lookup,
`wlog` the kinds that matter: `snapshot.completed`, `snapshot.failed`,
`conflict.detected`, `commit.blocked`, `source.missing`,
`source.restored` and `rename.parked.unresolved`. Log them whether or not
an owner exists, with kind, source and handle `privacy: .public`. Use
`.error` for conflict, blocked and missing, so the persisted log keeps
them. 162 found that the log store only holds hours.

**The Verify section below needs one correction.** On a whole-source
domain (KopiaTest), deleting the source's snapshots raises
`source.missing` with `what == "source"`, which sets **no** flag.
`commit.blocked` needs more: the source must have no snapshots **and**
the contents its unchanged files point at must have been collected
(`ErrCommitsBlocked`), so a repository maintenance run, not just a
deletion. The easier guest repro is a **subpath** domain: commit a
snapshot without the slice's directory with the kopia CLI, so the next
rebase raises `source.missing` with `what == "subpath"`. Do this while
the Provider is detached (`repo.detach` after idle, or `pkill -KILL -x
Provider`), then attach and check the picker's flag.
`tools/vm/ui-picker-check.sh` and `tools/vm/race124.sh` already set up
subpath domains on the guest; start from one of them. Go-side backing
tests are in `session/backing_test.go`, and an adopt test belongs beside
them.

**Gotchas from 2026-11-28:**
- **The Bash tool's shell is zsh.** In a `for t in "make-target ARGS=x"`
  loop, `make $t` passes one word, and make takes it for a variable
  assignment and runs its default target. That silently skipped
  `vm-test-swift` once. Run gate loops with `bash script.sh`, or one
  `make` per line.
- **The guest's /bin/bash is 3.2:** no associative arrays.
- **Use `/usr/bin/log`:** bare `log` is shadowed. Add `--info` for
  `.info` lines.
- **On Release the Go log is off,** so on the host only the unified log
  (and the stats log, runbook §5) shows what the writer did.
  `/usr/local/bin/kopia snapshot list <source>` is the ground truth for
  commits.
- **Merge gate:** `make test`, `make vm-test-swift ARGS=--fixture`,
  `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e`, then `vm-fixture`, all
  on the branch's own deployed build. Add `cmd/actionaudit` (runbook §9)
  if the change touches the commit path. Option 1 alone only reads state
  in open, so it doesn't.

## Seen (host, 2026-11-24, during the 183 live check)

Two slices of `rjkroege@adaskin:/a` mounted r/w, host Release 2db2b9f9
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

## Update 2026-11-29: fixed (options 1 + 4, the user's choice)

Branch fix-188, commit 6ffbcdc6.

- **Go:** repo.open's answer, adopted (`Manager.adopt`) and fresh, carries
  `subpathMissing` (`metaSubpathMissingIn != ""`, not `metaBackingMissing`,
  which doesn't say which backing went missing) and `commitsBlocked`
  (`Session.backingAnswer`, `session/backing.go`).
- **Provider:** `DomainSession.applyBackingState`, called from
  `DomainSession.open`, sets and clears the Shared flags from the answer.
  When a field is absent the flag is left alone. A flag the open changes
  is logged ("repo.open: … (was not reported by an event)").
- **Writer:** `logEvent` in `app/Writer/main.swift` writes each
  event that matters to `wlog` before routing it, whether or not a Provider
  owns it. snapshot.completed, snapshot.failed and source.restored go at
  .info; conflict.detected, commit.blocked, source.missing and
  rename.parked.unresolved go at .error.

**A correction to the repro in the restart notes.** `rebaseToLatest`
runs only from a working-set feed (`workingSetChangesFrom`), which only a
Provider asks for. So a `source.missing` / `source.restored` transition
can't happen while detached, and the subpath repro can't produce the bug.
The detached cases that do happen:
- a debounced commit: snapshot.*, conflict.detected, and commit.blocked
  with its `noteBacking(source, true)`;
- a writer restart, where the fresh open re-reads the state the store
  kept.
Both now reach the flags on the next open.

**Tests.**
- Go: `TestOpenAnswerCarriesBackingStateAfterDetachedTransition`
  (`session/backing_adopt_test.go`) covers adopt, fresh open, set and
  clear. It fails without the fix.
- Swift: `testOpenAnswerSetsBackingFlags188` (set, nil leaves it, clear)
  and `testOpenClearsStaleBackingFlags188` (a real open clears stale
  flags).

**Gate, on guest build 6ffbcdc6:** all passed.
- `make test`
- `vm-test-swift --fixture`: ext 227 tests, app 104, 0 failures
- `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e` (accept and
  write-accept)
- `vm-fixture`, then `vm-health`: healthy

actionaudit didn't run, because the commit path is unchanged.

**Live, guest:** wrote `detached188.txt` into KopiaTest and ran `pkill -KILL
-x Provider` 3 s later. No Provider was running afterwards. The debounced
commit landed at 02:03:16, and the writer logged `event
snapshot.completed handle=4 … manifest=8a1f3a69…`. The Provider had no
line for it. Before this fix that commit left no trace.

Not done: the host deploy.
