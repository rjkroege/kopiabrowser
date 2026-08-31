---
id: 047
title: "Concurrent uploads within a single session can resurrect a committed delete with no external writer; fix by routing all repo writes/polls through one actor goroutine and purging tombstones only once a poll confirms them"
status: done
priority: high
type: bug
created: 2026-08-16
updated: 2026-08-31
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

- [x] New race test (above) is committed failing (red) before the fix, on
      its own, to document the bug independent of the rest of this issue.
      **Update (2026-08-16, see Implementation below): it did not go red.**
      `gokopiafp/session/actor_snapshot_race_test.go`
      (`TestConcurrentManualSnapshotRacesDebounceFire`) was written first,
      against pre-actor code, and passed clean (including under `-race`,
      repeated runs) — Part A and Part B, implemented first, already closed
      the observable data-loss shape this test targets. Kept as a permanent
      regression guard rather than discarded; its doc comment records the
      finding in full.
- [x] Actor refactor lands; `opSnapshotCreate` and poll/rebase both route
      through the single per-session goroutine; `go test -race ./...` clean.
- [x] The new race test goes green (it was already green — see above).
- [x] `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and
      `FuzzRebaseDeleteOrdering` (046) also go green. **Not via a
      poll-confirmed purge** — see Implementation below: the actual
      mechanism is manifest lineage tracking, which the investigation before
      implementation found a wall-clock recency check structurally cannot
      provide (a stale second writer's commit has no bound on how late it
      can arrive).
- [x] Live-domain note (carried over from 046): deployed live 2026-08-30
      (069's rebuild+reload). Re-verified 2026-08-31 — not via `actionaudit`
      (still can't get a lock on a live domain's `store.bbolt`, see the
      Implementation note below) but via a full disposable-domain replication
      of 046's precise two-writer mechanism against the running extension;
      see [[project_046_second_writer_resurrection]]. Deletes on the live
      domain are no longer treated as unverified.

## Notes

- This is intentionally not a small patch: expect to touch `debounce.go`,
  `session.go`, `ops.go`, `snapshots.go`, `store.go` (tombstone/`CommitSnapshot`
  changes), and add at least one new test file. Recommend starting in plan
  mode rather than diving straight into edits.
- Re-verify every file:line citation above against current `main` before
  relying on it — this doc was written from a specific commit
  (`76f00559`) and the code will have moved by the time this is picked up.

## Implementation (2026-08-16)

Landed as three independent fixes, each with its own TDD-first test,
implemented in this order because investigation before writing code found
two things this issue's original text didn't anticipate.

**Part A — ancestor `Base` refresh (new finding, not in the original scope).**
Tracing exactly how a purged tombstone protects an upload found a second,
independent bug: `commitSnapshotToStore` (`gokopiafp/createsnapshot.go`) only
refreshed the `Base` of records literally in the modified set, never their
ancestor directories. A directory never itself directly modified is served
by `BuildOverlay` as a `cleanDir` (its stored `Base` DirEntry reused
verbatim, unhashed — `overlay.go`) the moment nothing currently dirty lives
under it. So: delete a file, commit (correct — the parent directory *is*
walked dirty this round), then commit anything unrelated elsewhere — the
parent is no longer dirty, gets served from its stale, never-refreshed
`Base`, which still contains the deleted child. This reverted the delete in
the repository's own manifest tree, sequentially, with **no race and no
second writer involved** — a plain single-session usage pattern. Regression
test `TestDeleteSurvivesSubsequentUnrelatedCommit`
(`gokopiafp/createsnapshot_test.go`) confirmed this failed against pre-fix
code before the fix (extending `commitSnapshotToStore` to refresh every
ancestor directory up to root via the same `listChildren`/`dirCache`
resolution the leaf loop already used) was applied.

**Part B — manifest lineage tracking, replacing "purge on commit" (and
superseding this issue's literal "poll-confirmed purge" framing).** Before
writing code, working through `FuzzRebaseDeleteOrdering`'s event ordering
found that a **wall-clock recency check cannot close 046**: a poll can
confirm our own delete's commit is visible and purge its tombstone, and only
*afterward* can a second writer's stale-content commit (built before it ever
saw the delete) arrive with a later timestamp — nothing bounds how late a
stale writer's commit can land. So instead of a time-based purge, every
snapshot `Repo.CreateSnapshot` creates is now tagged with the manifest ID
its store base was built from (`ManifestInfo.Parent`, kopia manifest tag
`kb.parent`). A tombstone is never purged on commit anymore — it's tagged
with the manifest that captured it (`Record.TombstoneManifest`) and kept
(indexed in a new `bucketTombstones`, mirroring the existing `bucketChildren`
pattern) until `rebaseDir` finds the name reappearing upstream and can prove,
by walking the reappearing manifest's own lineage chain
(`Repo.LoadManifestInfo`, bounded-depth walk), that it genuinely descends
from the delete's capture manifest — a legitimate downstream recreation,
safe to clear and re-register. A manifest whose lineage can't prove that
(the common stale-writer case, or an untraceable/CLI-made manifest) is
blocked; the collision is surfaced as `conflict.detected` rather than a
silent `Added` (delete-wins, matching 046's own "safer first pass" note).
Both `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and all 60
`FuzzRebaseDeleteOrdering` seeds go green under this design (52/60 previously
reproduced the bug). A new positive-case test,
`TestRebaseAllowsLegitimateRecreationProvenByLineage`
(`gokopiafp/rebase_fake_test.go`), confirms a manifest that *does* genuinely
descend from the delete is allowed through — without it, "never resurrect a
deleted name" would be indistinguishable from "a deleted name can never be
reused again," which isn't the intended policy. Known accepted follow-up:
confirmed-tombstone bookkeeping now persists indefinitely (no automatic GC
beyond a lineage-confirmed recreation clearing it); a candidate hardening is
pinning the capturing manifest via kopia's existing `Manifest.Pins` so
retention can never thin away a manifest a live tombstone's lineage check
still needs.

**Part C — single-writer actor, implemented as designed, but not for the
reason originally believed.** `gokopiafp/session/debounce.go`'s existing
single-goroutine `run()`/`select` pattern was generalized (kept the
`debouncer`/`s.deb` names — a rename to `actor`/`sessionActor` was
considered but would have touched 11 files purely for cosmetics, for a
recommendation the issue itself only weakly urged) with `acquire()`/
`release()`: `opSnapshotCreate`, `Session.poll`, and `Session.rebaseToLatest`
now all take the same single execution slot a debounce-fire holds, so at
most one of {debounce-fire, manual snapshot, rebase/poll} ever runs at a
time per session — implemented via the standard Go "nil channel disables
this select case" idiom, no explicit queue needed. This is what the issue
asked for and is still valuable (avoids two redundant concurrent uploads,
serializes poll/rebase against writes as the issue's design explicitly
wanted), **but the TDD-first reproduction test for it
(`TestConcurrentManualSnapshotRacesDebounceFire`,
`gokopiafp/session/actor_snapshot_race_test.go`) did not go red** — written
and run against pre-actor code, it passed clean, repeatedly, under `-race`.
Parts A and B, landed first, had already closed the *observable* data-loss
shape of two overlapping `CreateSnapshot` calls (mid-upload stragglers are
left dirty for the next round rather than silently dropped, and tombstone
protection no longer depends on commit ordering at all). The test is kept as
a permanent regression guard, not evidence the actor fixed a reproducible
bug — its own doc comment records this finding for whoever reads it next.
A small, genuinely-new unit-level test suite for the actor's own mutual-
exclusion mechanics was added directly (`gokopiafp/session/debounce_test.go`:
`TestActorAcquireExcludesDebounceFire`,
`TestActorGrantsAreMutuallyExclusive`, `TestActorAcquireErrorsAfterClose`,
`TestActorNilDebouncerIsANoop`).

**Verification.** `go test -race ./...` is clean across the whole
`gokopiafp` module. Deployed live 2026-08-16 (`make app` + graceful
`--reload-domains`; `fileproviderctl dump` confirmed `stream reset: no` on
both live domains).

**Live verification found a second, real bug** (2026-08-16, post-deploy).
`gokopiafp/cmd/actionaudit -store` cannot get a lock on the live domain's
`store.bbolt` while the extension holds it open (`bolt.Open` with a 3s
`Timeout` never succeeds against an exclusive flock held for the writer's
entire process lifetime, confirmed via repeated `kvdump`/`actionaudit`
attempts) — it degrades gracefully to raw `parentID/name` output instead of
resolved paths, which floods the report with findings that are really just
unresolved-path noise, not genuine anomalies. Manually correlating the raw
IDs against the log and the diff for every manifest created since the
deploy confirmed all of them were legitimate, fully-explained actions
(including a live re-run of 046's own original incident — `alice`,
`carol`, `random-contacts` deleted again and, this time, correctly staying
deleted across the following unrelated commit — and a large rename+reparent
reorganization). But that same correlation surfaced a real bug: a
rename-created masking tombstone (`Store.Rename`'s synthesized `ts :=
&Record{..., Tombstone: true}`, which — unlike `Delete`'s tombstone — never
gets a `Base`) kept reappearing in "modified going into upload" across six
consecutive commits over 17+ minutes. Root cause: `Record.Modified()`
checked `Dirty || Base == nil` *before* the `Tombstone`/`TombstoneManifest`
check, so a Base-less rename-tombstone could never leave `s.modified` once
confirmed. Fixed by checking `Tombstone` first
(`gokopiafp/store/store.go`). **Not a correctness/data-loss bug** —
`TombstoneManifest` and the `bucketTombstones` lineage-protection index were
set correctly regardless; this only affected `DirtyCount()`/repeated
re-inclusion in every future commit's ancestor-dirty walk (efficiency and
log noise, not resurrection risk). Regression test:
`TestRenameTombstoneStopsCountingAsModifiedOnceCommitted`
(`gokopiafp/store/store_test.go`), confirmed red against the pre-fix
ordering before restoring the fix. `go test -race ./...` clean again after
this fix. **Redeployed 2026-08-30** (069's rebuild+reload) — confirmed
present in the running build's source (`Record.Modified()`'s `Tombstone`
check precedes the `Dirty || Base == nil` check, `gokopiafp/store/store.go`)
during 2026-08-31's live verification of the rest of this issue.
