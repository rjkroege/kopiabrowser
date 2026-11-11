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

## Findings

2026-11-10, group B of prompts/164 (worktree branch, base main 97063e95).

- **Both shapes confirmed independently**, plus three more of the same root
  cause (pairing a record with the upstream listing by its *current* name).
  Named tests, `gokopiafp/session/rebase_moves_test.go`, all red before the
  fix:
  ```
  --- FAIL: TestRebaseKeepsUncommittedReparent      moved file i2 was forgotten by the rebase      (vanish)
  --- FAIL: TestRebaseKeepsUncommittedRename        the renamed file i1 was lost by the rebase     (vanish)
  --- FAIL: TestRebaseKeepsRenameOntoDeletedName    A reads X = "x content", want Y's content     (swap)
  --- FAIL: TestRebaseMovedDirectoryTakesUpstreamEdits  A reads e/d/in = "old", want the upstream edit
  --- FAIL: TestRebaseKeepsMoveIntoUpstreamDeletedDir   file moved into an upstream-deleted directory was lost
  ```
  The swap path is real: Y took X's Base (`AdvanceBase` also reset its
  `BaseParentID`, so it stopped being Moved), and A read X's bytes under X.
- **A sixth shape, found by the property test** once moves stayed
  uncommitted: delete directory `d`, create a new `d`. The new record has no
  Base, so the rebase paired it with the upstream `d` (the deleted one),
  gave it that Base and registered the deleted children under it.
  `TestRebaseNewDirOverDeletedNameStaysEmpty`, red with that branch
  disabled (`the new d lists map[old:…]; want it empty`), green with it.
- **Fix** (`gokopiafp/rebase.go`, `store/store.go`):
  - `Record.Moved()` (live, base-backed, placement ≠ base placement; a Graft
    isn't Moved) and `Record.BaseName()`.
  - Rebase collects the Moved records by `BaseParentID` once
    (`movedByBaseParent`, O(delta)). Where a Moved record sits now it's
    skipped; at its base parent (`movedHere`) it's paired with the upstream
    entry at its base name. Gone upstream: kept, conflict. Changed upstream:
    conflict, and if its content is clean and the kind unchanged, its Base
    advances in place (`Store.AdvanceMovedBase`, keeps `BaseParentID`), a
    directory reconciled first, so the next commit keeps the other writer's
    edit at the new place. The base name is marked seen, so the move's own
    tombstone no longer produces a spurious conflict and the entry isn't
    re-registered.
  - A local-only record on a name whose base entry was deleted or moved
    away (tombstone, or a Moved record's base) is never paired by name.
  - A record occupying a name upstream also has gets a conflict, unless
    the upstream entry is the one it replaced locally (the Delete tombstone
    holds the same ObjectID).
  - Vanish/kind-change forget now checks `Store.SubtreeModified` (any
    `Record.Modified` record below) instead of `SubtreeDirty`, so a record
    moved (or renamed, or metadata-edited) inside a directory another client
    deleted keeps that directory (conflict) instead of being forgotten.
- **After the fix:** the six named tests pass.
  `propCommitMovesBeforeRebase` is removed (moves stay uncommitted across
  rebases). `TestDirEnumerateProperty` passes with 12 seeds and with
  `KFP_PROP_SEEDS=300` (80 steps each, 526 s). `go test .` and
  `./store/` pass.
- design.md §5.2 "Transitions" gains a **Rebase** bullet.
- **Guest (build 7d911fd0, 155+157):** `make vm-deploy`, `vm-health`
  healthy; `vm-test-swift ARGS=--fixture` ext 190 tests (1 skipped, 0
  failures), app 91 (0 failures); `vm-e2e` PASS (accept, write-accept).
  A write+rebase exercise with uncommitted moves (mount commit 4a0d459d →
  `mv b155/f1 b155/sub/f1`, `mv b155/f2 b155/g2` → CLI snapshot 0e7a8e1a
  adding `b155/sub/ext.txt` → `--poll-now`): the rebase kept both moves
  (`stats rebase … updated 6, added 41, removed 0, conflicts 0`; no
  forget), but the following commit failed, see New bugs. So `actionaudit`
  over a landed move commit was not possible this round.

## New bugs

- **165: any commit after a rebase onto another client's snapshot fails with
  `uploading: object not found` and stays stuck** (pre-existing, not from
  155). Control without moves on the guest: mount commit c3df8f32 → CLI
  snapshot aba7ffa4 adds `c1/ext.txt` → rebase (ext.txt visible in the
  mount) → local create `c1/new.txt` → every debounce and Snapshot Now
  upload fails (`stats snapshot … "err":"uploading: object not found"`);
  nothing commits until the session reopens. Likely cause (code reading):
  `createsnapshot.go` refreshes the upload handle only on the subpath path
  (prompts/092), so a long-lived KopiaWriter session's upload handle never
  sees the index blobs another client wrote, and the overlay's clean,
  rebased entries fail `VerifyObject`. vm-e2e misses it: write-accept
  reattaches (`--reset`) before writing.
- **This is bug 165** (number assigned by the coordinator; its own file is
  created at integration). **Fixed in group B:**
  - Test first: `session.TestCommitAfterRebaseOntoAnotherClientsSnapshot`
    (real fixture repository; B is a second `Manager` with its own
    connection). Before the fix:
    `commit after a rebase onto another client's snapshot: uploading: object not found`.
    Green after.
  - Fix (`createsnapshot.go`): both handles are refreshed at the top of
    every `CreateSnapshot`. The subpath branch's own refresh (prompts/092)
    is removed, so whole-kTLD and subpath commits share the one code path.
  - Race check: the upload handle is used only inside `CreateSnapshot`
    (`BuildOverlay`, the `WriteSession`, `commitSnapshotToStore`'s reads),
    which runs under `lockSourceCommit(source)` for the whole commit, and
    each session has its own `Repo` (read + upload). So no upload is in
    flight on the handle being refreshed. The read handle is shared with
    reads, but `Refresh` there was already called concurrently with reads
    (every poll and listing).
  - design.md §8 "Concurrency" says so.
- **Guest rerun on 0b48623d (155 + 157 + 165):** `vm-health` healthy;
  `vm-test-swift ARGS=--fixture` ext 190 tests (1 skipped, 0 failures), app 91
  (0 failures). The same exercise: mount commit ecc64187 (b155/f1, f2,
  sub/) → `mv b155/f1 b155/sub/f1`, `mv b155/f2 b155/g2` → CLI snapshot
  77336421 adding `b155/sub/ext.txt` and `ext-root.txt` → `--poll-now` →
  mount commit **2593236f**, which holds exactly `ext-root.txt`,
  `b155/g2`, `b155/sub/f1`, `b155/sub/ext.txt` (no `b155/f1`, `b155/f2`):
  both moves kept, both external additions kept, and the commit after the
  rebase landed (165 fixed).
- **actionaudit** over the window (writer log, `cp -c` store clone): 0
  UNEXPLAINED; all findings understood:
  - 3 MISSING in ecc64187 (`b155/f1`, `b155/f2`, `b155/sub`): descendants of
    the newly added `b155`, the known benign case (SnapshotDiff doesn't
    recurse into an added subtree);
  - 1 MISMATCH on the rebase to 77336421 (logged updated 6 + added 41, diff
    2 entries): an artifact of how the exercise made the external tree
    (`kopia restore` then `rsync` into the source). That rewrote mtimes and
    birth times on 67 files (`kopia diff`:
    `sameContentButDifferentMetadata 67`, `directoryEntries modified 14`),
    so every directory's ObjectID changed and the rebase advanced them and
    registered their not-yet-faulted-in children. actionaudit counts only
    add/remove/content entries;
  - 2593236f (the move commit): 0 findings.
