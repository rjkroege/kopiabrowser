---
id: 155
title: "Rebase forgets or corrupts uncommitted moves and renames: a moved record is not Dirty, so rebaseDir treats it as clean and drops or re-bases it (data loss)"
status: backlog
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [rebase, data-loss, rename, reparent, second-writer, store, 120]
---

## Goal

An uncommitted local move or rename must survive a rebase onto another
writer's snapshot, the same way an uncommitted content edit does (LWW).

## Context

- Found by [[150-fp120-enumeration-and-actions]] (120 sub-prompt B step 1),
  using the property test `gokopiafp/session/enumerate_property_test.go`.
  Setting `propCommitMovesBeforeRebase = false` fails about 11 of 12 seeds.
  The merged test keeps it `true`, so `make test` stays green until this is
  fixed.
- Code: `gokopiafp/rebase.go` `rebaseDir` (~:194). It matches store children
  to the new snapshot **by current name**, and only `rec.Dirty` counts as a
  local edit. A renamed or reparented record keeps `Dirty=false`, so:
  - **Vanish:** an external commit changes the move's destination directory
    before the move is committed. The moved name isn't upstream, and
    `!rec.Dirty && rec.Base != nil` sends it to `forgetSubtree`. Its old
    placement already holds a tombstone, so the item is gone everywhere, and
    the next commit deletes it from the repository.
  - **Swap:** delete X, rename Y to X, then an external snapshot arrives in
    which X still exists. Y matches X by name, takes X's Base and lists X's
    children. Y's own content is lost at the next commit.
- Trigger: another Mac or the kopia CLI commits the same source within the
  debounce window. Related: prompts/046, 047 lineage tombstones,
  `design.md` §5.2 (Moved state), Q8 (LWW), [[126-rebase-before-commit-simplify-rebase]].

## Task

1. Turn both shapes into named, deterministic Go tests (vanish, swap), using
   the property test's generator or hand-written steps. They must fail now.
2. Fix it: in `rebaseDir`, a record whose placement differs from its base
   placement is a local edit. Keep it, and flag a conflict if its upstream
   ObjectID changed. Match by base identity, not by the current name, when
   pairing a moved record with upstream entries.
3. Flip `propCommitMovesBeforeRebase` to `false` (or remove it) and run
   the property test with many seeds.
4. `actionaudit` (runbook §9) on a KopiaTest two-writer run on the guest.

## Acceptance criteria

- The vanish and swap tests fail before the fix and pass after.
- The property test passes with uncommitted moves across rebases.
- design.md §5.2 states how a Moved record behaves under rebase.

## Notes

- Not observed live. The reproduction is deterministic in Go (fakeRepo).
- Verify the claim independently before fixing. The coordinator read
  `rebaseDir` and the vanish path matches the description; the swap path
  hasn't been re-derived yet.
