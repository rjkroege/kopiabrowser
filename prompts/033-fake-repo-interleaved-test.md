---
id: 033
title: "Fake-repo test for interleaved mutation/snapshot/cull sequences"
status: done
priority: medium
type: refactor
created: 2026-07-22
updated: 2026-08-12
tags: [testing, session, fake-repo, go]
---

## Goal

A fast, fixture-free, deterministic Go test that plays a scripted timeline
of filesystem mutations interleaved with snapshots and simulated
maintenance culls, covering session-orchestration branches the existing
fixture-backed tests never reach (they're skipped without a real repo, and
never drive a long interleaved timeline).

## Context

`session/session.go`, `snapshots.go`, and `debounce.go` orchestrate poll,
rebase-to-latest, the working-set change feed, and the debounced
auto-snapshot — but existing tests all skip without `tools/mkrepo.sh`'s
fixture, and none exercises: `poll()`'s `Removed` branch, `rebaseToLatest()`
when the recorded `baseManifest` has been culled, `ManifestRoot`/`ReadDir`
erroring because a browsed snapshot got culled mid-browse, or the
`snapshots.changes` working-set feed emitting `Removed` folder IDs.

**The seam.** `Session` used a concrete `*gokopiafp.Repo`, used through
exactly nine methods — eight pure content-addressed reads plus
`CreateSnapshot` (the one real write) and `Rebase` (touches the repo through
only `ReadDir`). This narrows what a fake needs to model: everything except
`CreateSnapshot` is a read against a content-addressed store, so a fake can
serve the whole read/list/rebase/poll surface with an in-memory model, and
the real `Rebase` logic runs unchanged against the fake.

## Task

1. **The seam** (the only production change, behavior-preserving): a
   `repoBackend` interface in package `session`, `*gokopiafp.Repo` satisfies
   it via one added thin `Rebase` wrapper method.
2. **The fake**: `fakeRepo` — in-memory content-addressed store (`files`,
   `dirs`, `snaps`, `culled`), minting deterministic ObjectIDs (a
   directory's OID hashes its sorted children; a file's OID hashes its
   bytes) so real dedup/pruning behavior holds.
3. **Driving it**: a tiny timeline interpreter (`step{op, a, b}` —
   `write`/`mkdir`/`rm`/`mv`/`snapshot`/`cull`/`poll`/`rebase`/`assert`)
   over the existing op layer (`item.create`, `snapshot.create`, etc.), so
   the test exercises real dispatch/store/debounce/change-feed code, not a
   reimplementation.
4. **Culling**: `fakeRepo.cull(keepLast)` removes manifests deterministically
   at scripted points; a separate `-race` concurrent-cull variant runs
   `cull` from a goroutine between ops.
5. **Test**: `TestInterleavedMutationsSnapshotsAndCulling`, asserting: poll
   reports culled manifests as `Removed`; `.snapshots` browse of a culled
   folder returns `CodeOpFailed`, not a panic; `rebaseToLatest` succeeds
   when older bases are culled but the latest survives, and errors
   (surfaced, not fatal) when the recorded base itself was culled; the
   mutable top is untouched by history culling; item IDs stay stable across
   the whole timeline; the working-set change feed drains coherently.

## Acceptance criteria

- `repoBackend` interface, `fakeRepo`, and
  `TestInterleavedMutationsSnapshotsAndCulling` exist and pass —
  confirmed: `gokopiafp/session/session.go` (interface),
  `fakerepo_test.go`, `interleaved_test.go`.
- No production behavior change from the seam (existing tests stay green).

## Notes

**Deliberate fidelity boundary, kept honest**: the fake models what a
commit *produces* (a manifest over a content-addressed tree), not *how*
kopia uploads it — it does not run the real uploader, blob packing,
encryption, or GC. Those stay the job of the existing fixture-backed
integration tests (`createsnapshot_test.go`, `session/*_test.go` against
`mkrepo.sh`). This test targets a different layer — session orchestration —
and buys deterministic, CI-runnable coverage of the interleaved-lifecycle
and cull-tolerance paths that layer owns.
