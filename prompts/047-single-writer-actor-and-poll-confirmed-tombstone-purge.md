---
id: 047
title: "Concurrent uploads within a single session can resurrect a committed delete with no external writer; fix by routing all repo writes/polls through one actor goroutine and purging tombstones only once a poll confirms them"
status: backlog
priority: high
type: bug
created: 2026-08-16
updated: 2026-08-16
tags: [rebase, tombstone, concurrency, actor, snapshot-upload, data-loss]
---

## Goal

Two changes, designed together because the second makes the first trivially
correct to implement:

1. **Stop purging a tombstone the instant our own upload commits.** Purge it
   only once a poll/rebase pass, reading back through the normal manifest
   listing, confirms the delete's own manifest is now durably visible.
2. **Route every repo write (debounced auto-upload, manual "Snapshot Now")
   and every poll/rebase through one single actor goroutine per session**,
   generalizing the pattern `gokopiafp/session/debounce.go` already uses
   successfully for debounce scheduling. This eliminates the concurrent-
   upload race that motivates change 1, and makes change 1's bookkeeping
   need no cross-goroutine synchronization at all.

## Context — read these first, in order

1. [[034-rebase-resurrects-deleted-item-after-upload-commit]] — original
   resurrection bug: `store.CommitSnapshot` purges a deleted item's
   tombstone the instant our own upload commits; a stale *own* read handle
   landing in the gap before it catches up can then re-diff against the
   pre-delete manifest and resurrect it. Fixed by a `StartTime`-based
   recency guard in `rebaseToLatest` (`gokopiafp/session/snapshots.go`).
2. [[043-rebasetolatest-livelock.md]] — introduced `store.Store.BaseManifestTime`,
   persisted alongside `baseManifest` on every `Hydrate`/`CommitSnapshot`/`Rebase`,
   which 034's guard and this issue's Part 1 both depend on.
3. [[046-second-writer-resurrects-committed-delete]] — found and confirmed
   (via `gokopiafp/session/rebase_second_writer_resurrection_test.go` and a
   60-seed fuzz test, `gokopiafp/session/rebase_delete_ordering_fuzz_test.go`,
   52/60 reproduce it) that 034's guard only protects against **our own**
   stale read handle. It does nothing against a manifest that is genuinely
   newer by wall-clock `StartTime` but was built from content that predates
   our delete — because `CommitSnapshot` purges **every** outstanding
   tombstone store-wide on **any** commit, not just the ones that commit
   concerns. 046's reproduction used two independent `*Session`/`*store.Store`
   pairs on a shared fake repo (modeling two real kopia clients).
4. **This issue's finding**: 046's mechanism does not require a second real
   client at all. Confirmed by code inspection (2026-08-15/16 session, no
   test written yet — see Task below) that a single KopiaBrowser session can
   race **itself**: two genuinely concurrent calls into
   `Repo.CreateSnapshot` (`gokopiafp/createsnapshot.go:39`, the actual
   network upload) can happen, with zero synchronization between them.

## The concurrency finding, precisely

(Line numbers as of commit `76f00559` on `main` — re-verify before citing
further, code may have drifted.)

- `app/KopiaExtension/Extension.swift:18` dispatches work on a **concurrent**
  `DispatchQueue` (`attributes: .concurrent`). Multiple Finder-triggered
  operations genuinely run on different platform threads simultaneously,
  each independently calling into the Go FFI.
- **Path 1 — `Session.doSnapshot`** (`gokopiafp/session/debounce.go:200`):
  invoked *only* by the debouncer's own single `run()` goroutine
  (`debounce.go:69`, comment at `debounce.go:8-11`: "All debounce state is
  owned by a single goroutine... so nothing needs a mutex"). This path *is*
  internally serialized: `startFire` sets `d.running = true`
  (`debounce.go:166`), and a timer firing while one is already running just
  sets `d.pending = true` instead of starting a second one
  (`debounce.go:84-89`).
- **Path 2 — `Session.opSnapshotCreate`** (`gokopiafp/session/ops.go:253`,
  the `"snapshot.create"` FFI op — Finder's "Snapshot Now" action,
  `tools/testsnap.sh`, any other direct caller): calls
  `s.repo.CreateSnapshot(ctx, s.st, s.source, a.Trigger, s.rec)` **directly**
  (`ops.go:270`). **No synchronization with Path 1, and none against a second
  concurrent call to itself.** It doesn't check or set `s.uploading` at all
  (that field is a plain `.Store(true)` informational UI flag set only by
  Path 1, not a compare-and-swap gate — see `debounce.go:214`).
- `Repo.CreateSnapshot` itself (`gokopiafp/createsnapshot.go:39` onward) is a
  long, multi-step, **non-atomic** sequence with no internal lock: read the
  store's current dirty state (`st.ModifiedRecords()`, `BuildOverlay`),
  freeze content into a staging dir, run a network upload
  (`repo.WriteSession`/`u.Upload`), only *then* commit back into the store
  (`commitSnapshotToStore` → `store.CommitSnapshot`).

**Consequence**: if the debounce timer fires Path 1 at the same moment
something invokes Path 2 (or two Path-2 calls overlap), both can call
`CreateSnapshot` concurrently against the *same* `*store.Store`. Each
independently reads an overlapping-but-different view of dirty state, each
uploads a *separate* manifest, and both eventually call `CommitSnapshot` on
the same store — whichever commits second wins (advances `baseManifest`
last), regardless of which upload was actually more complete or correct.
Since `CommitSnapshot` (`gokopiafp/store/store.go`, the
`for _, id := range sortedKeys(s.modified) { if rec.Tombstone { ... } }`
loop, ~line 1309-1318) purges tombstones unconditionally on *every* commit,
this reproduces 046's exact resurrection shape — **with no external writer
required.**

## Relationship to existing tests — none of them cover this

- `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and
  `FuzzRebaseDeleteOrdering` (046) use **two independent
  `*Session`/`*store.Store` pairs**, each called only sequentially on its
  own handle. They model two real, separate clients converging via rebase —
  never two goroutines racing calls on the *same* session/store.
- `TestContinuousWriteDuringConcurrentPolling` (also 046) races continuous
  **writes** against concurrent **polls** on one session, under `-race` —
  but never races two `CreateSnapshot`/upload calls against each other. It
  passed clean precisely because nothing in it exercises Path 1 vs. Path 2
  concurrency.

## Task — not started

**Write the reproduction test first**, before any fix, same TDD-as-regression
pattern as 034 and 046: a test in `gokopiafp/session/` that races
`opSnapshotCreate`-equivalent calls (direct `"snapshot.create"` op) against
the debouncer's own `doSnapshot` firing — and/or two overlapping manual
`"snapshot.create"` calls — on **one** session, run under `go test -race`.
Check for:
- No data race (the `-race` report itself).
- No lost/corrupted commit — every upload's content ends up either fully
  reflected or correctly superseded, never silently dropped.
- The specific 046 shape: a delete committed via one of the two racing
  paths must not be resurrected by the other path's overlapping-but-stale
  read finishing after it. This is the concrete falsifiable claim behind
  "no external mutator is needed" — prove it fails today (red) before
  starting the fix, exactly like `rebase_second_writer_resurrection_test.go`
  did for 046.

**Then implement, in this order** (Part 2 first — it makes Part 1 need no
extra synchronization):

1. **Single actor goroutine per session**, generalizing
   `gokopiafp/session/debounce.go`'s existing pattern (a `select` loop over
   channels, all state touched only by that one goroutine, no mutex). It
   should own:
   - Mutation-triggered debounce scheduling (existing `schedule()`/`arm()`
     behavior, unchanged).
   - Manual "snapshot now": `opSnapshotCreate` (`ops.go:253`) should send a
     request to the actor (a new message type meaning "fire immediately,
     skip the quiet-period timer, but still take the single execution
     slot") instead of calling `s.repo.CreateSnapshot` directly. This alone
     guarantees only one upload is ever in flight, from either trigger.
   - Poll/rebase (`rebaseToLatest`, `poll`, `snapshotsChanges` — currently
     invoked from whatever goroutine Swift's concurrent queue happens to
     call them on) should also be routed through the actor, so writes and
     reads-that-decide-purge-safety never interleave unpredictably either.
   - Close/flush (existing `flushAndClose` behavior, unchanged in spirit).
2. **Poll-confirmed tombstone purge.** Remove the unconditional tombstone
   purge from `store.CommitSnapshot`. Instead, tag each tombstone with the
   manifest ID (or equivalent marker) of the commit that captured its
   deletion. Purge a given tombstone only once the actor's own poll/rebase
   pass (`gokopiafp/rebase.go`, the same place `baseManifestTime` recency is
   already tracked) confirms a manifest at least as new as that marker is
   now visible as latest via the normal `ListSnapshotManifests` read path —
   not merely "some `CommitSnapshot` call returned locally."

## Acceptance criteria

- [ ] New race test (above) is committed failing (red) before the fix, on
      its own, to document the bug independent of the rest of this issue.
- [ ] Actor refactor lands; `opSnapshotCreate` and poll/rebase both route
      through the single per-session goroutine; `go test -race ./...` clean.
- [ ] The new race test goes green.
- [ ] `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and
      `FuzzRebaseDeleteOrdering` (046) also go green — the poll-confirmed
      purge should fix both the single-session race *and* the original
      two-real-client scenario, since both stem from the same
      "purge on write, not on confirmed-read" root cause.
- [ ] Live-domain note (carried over from 046): continue treating any
      delete performed in Finder on the live domain as unverified until
      this lands and all four tests above are green.

## Notes

- This is intentionally not a small patch: expect to touch `debounce.go`,
  `session.go`, `ops.go`, `snapshots.go`, `store.go` (tombstone/`CommitSnapshot`
  changes), and add at least one new test file. Recommend starting in plan
  mode rather than diving straight into edits.
- Re-verify every file:line citation above against current `main` before
  relying on it — this doc was written from a specific commit
  (`76f00559`) and the code will have moved by the time this is picked up.
