---
id: 191
title: "A debounce snapshot that fails is never retried: the edit stays only on this Mac until some other edit, Snapshot Now or a writer restart"
status: open
priority: high
type: bug
created: 2026-12-02
updated: 2026-12-02
tags: [writer, debounce, snapshot, commit, retry, observability, 047, 075, 088, 156, 188]
related: [047, 075, 088, 156, 183, 188]
---

## Restart notes (2026-12-02)

**State.** Nothing started, no branch. main is past 5a2b8722 (190 filed),
not pushed. The host runs Release 7c5abc77 (build 3742), which predates
188: the writer drops session events while no Provider is attached, and
the Go log is off. So the failure below left no error text anywhere.

**Read first:** this whole file; `gokopiafp/session/debounce.go` (run
loop, `startFire`, `doSnapshot`); `session/backing.go`
(`createSnapshotChecked`); `session/lifecycle.go` (detach, `reapIdle`);
088 (stuck records and chains of identical snapshots); 075 E2 (commits
blocked); 188 (writer events while detached).

**Decide before coding:** the retry policy below (backoff, cap, what
counts as retryable). Ask the user.

**Second question, still open:** *why* the 07:07 commit failed. See
"Cause of the failure: not found" below. Reproduce it on a build with
188 (main) so the error is logged.

## Seen (host, debugexercise slice of `rjkroege@adaskin:/a`, 2026-12-02)

| time (EST) | what |
|---|---|
| 07:06:32 | `createItem xattr-probe-20261202.txt` (39 B, xattr `liqui-binbuild#S`), item `i13398`; writer `repo.open → handle 13` |
| 07:06:38 | Provider `repo.detach handle 13`; "session stays open" |
| 07:06:54 | the Provider process exits (writer: `Connection invalid`) |
| 07:07:03 | debounce fires: `store.bbolt` and `staging/` touched (07:07:03/04); the writer makes 4 TLS connections to the repository host in 0.32 s, then nothing |
| 07:07–07:56 | no `/a` snapshot (latest stays 06:43:34, a `bins` commit); `i13398` stays `dirty`, the only dirty record; `evictUbiquitousItem` refuses it (-2008, `isUploaded=false`) |
| 07:56:15 | the user makes a folder in the mount; a new Provider adopts handle 13 |
| 07:56:54 | debounce fires, `snapshot.completed` k4c0320d…, files +1 dirs +1: the folder *and* the probe file |

Ruled out for 07:07: commits blocked (no `commitsBlocked` meta), subpath
missing, the hold (181: 39 B < 200 MiB), `FirstCommitSkipAt` (zero), a
sibling slice's newer commit (183: commits anyway). The other rw `/a`
slices (bins, making, software, vmimages) had no dirty records.

## Mechanism: no retry

- `debouncer.startFire` clears `firstDirty` and runs `doSnapshot`. When
  `createSnapshotChecked` fails, `doSnapshot` records a stats event and
  emits `snapshot.failed`, and returns. Nothing re-arms the timer.
- The next attempt comes only from: a new mutation (`schedule`), a manual
  Snapshot Now, the shutdown flush (`flushAndClose`), or a session reopen
  that finds dirty records (`session.go` ~1123, after a writer restart).
- While detached, `reapIdle` never closes a session with uncommitted
  edits, so the shutdown flush doesn't come either. The edit waits for
  the next edit in that slice, however long that is.
- `createSnapshotChecked`'s comment says "Any other failure ... is
  returned as is, so the next commit tries again": true only if there is
  a next commit.

Meanwhile the user sees nothing wrong: the file shows the "not uploaded"
state, which is also what a normal edit shows for its first 30 s.

## Cause of the failure: not found

The release build recorded nothing: `stats.Recorder` only writes to the
Go logger (`io.Discard`), and the 7c5abc77 writer drops
`snapshot.failed` with no Provider attached (188).

What the logs do show: the failed run and the successful 07:56 run both
start with the same 4 requests to the same host within ~0.3 s; the
successful run continues with ~8 more (one to a second host) and
commits, the failed run stops after the 4th. So it failed after the
initial repository reads (the conflict check and latest-manifest read)
and before any upload. Two candidates:

1. A transient repository/network error on the 4th request.
2. Something tied to a session with no Provider attached. Nothing obvious
   in code: `repo.detach` only records `detachedAt`, and `snapCtx` is
   session-scoped. No host log shows a detached commit succeeding in this
   window (the 06:35–06:43 `bins` commits had their Provider attached).

To settle it: on the guest with a build from main (188 logs `event
snapshot.failed` in the writer category), make an edit and let
fileproviderd invalidate the Provider before the 30 s debounce fires.
Repeat a few times; also with a Provider attached as the control.

## Fix options (to decide)

1. **Retry with backoff in the debouncer.** On a failed fire with dirty
   records left, re-arm with a growing delay (e.g. 1, 2, 5, 15, 30 min,
   then every 30 min). A new mutation resets to the normal 30 s quiet.
   Don't retry `ErrCommitsBlocked` or `ErrSubpathGone` (075 E2, 142:
   they have their own recovery), and keep stuck records out of the
   count (088, `DirtyCountExcludingStuck`) so a permanently failing
   record can't produce a retry loop.
2. **Say so.** A failed debounce commit is logged by the writer
   whatever the attach state (188 already does the logging on main) and
   sets a Shared flag the app can show, like commits-blocked.
3. **Both.** Recommendation: 3.

## Verify

- **Go test:** a debounce fire whose `CreateSnapshot` fails once
  (injected error) commits on its own at the first backoff, with no new
  mutation. `ErrCommitsBlocked` is not retried. A record stuck past
  `StuckRecordThreshold` doesn't keep re-arming.
- **Go test:** a new mutation during backoff resets to the 30 s quiet.
- **Guest:** inject a failure (e.g. block the repository host for one
  fire) with no Provider attached; after the block is lifted the edit
  commits without further edits (`kopia snapshot list`).
- Full runbook §10 list before merging.

## Workaround until fixed

If a file in a mount stays "not uploaded" for more than a few minutes,
use Snapshot Now on its domain, or make any edit in the same slice. Check
with `/usr/local/bin/kopia snapshot list 'rjkroege@adaskin:/a'`.
