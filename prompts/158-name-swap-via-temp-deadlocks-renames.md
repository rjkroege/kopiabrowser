---
id: 158
title: "Swapping two names through a temp name deadlocks: fileproviderd coalesces it into a rename onto a name still held, we answer filenameCollision, and it retries forever while the store keeps the old names"
status: backlog
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, modifyItem, rename, filenameCollision, error-mapping, 120]
---

## Goal

A swap of two names (safe-save editors, `git checkout`) ends with the store,
the snapshot and the disk all agreeing. No rename is retried forever.

## Context

- Found by [[151-fp120-z-audit-tooling]]'s guest KopiaTest dry run
  (fpaudit MISMATCH 1: swapA.txt and swapB.txt, 5 rows). Area:
  [[148-fp120-mutation-answers-create-modify-delete]] (I7),
  [[121-fileproviderd-contract-violations-found-reading-120]].
- Repro (guest): `printf 'A\n' >swapA.txt; printf 'BB\n' >swapB.txt`,
  settle, then `mv swapA.txt swap.tmp; mv swapB.txt swapA.txt; mv swap.tmp swapB.txt`.
  fileproviderd sends one `modifyItem`, "rename i33 → swapB.txt", while i32
  still holds that name. `opItemModify` returns `already-exists` →
  `.filenameCollision`. fileproviderd retried 8 times in 22 min (FPCK:
  throttled, -1001) and never sent i32's rename. The store and the snapshot
  keep the old names, so the contents are swapped relative to the disk.
- SDK `NSFileProviderReplicatedExtension.h`, `modifyItem` error cases: quote
  what it expects for `filenameCollision` on a rename.
- runbook §2 "Diagnosing lost moves/renames" (the history of the
  `already-exists` split).

- **User decision (2026-11-10, [[164-fp120-decisions-and-followup-fixes]] #23):** approach (a): accept the rename and move the colliding sibling to a hidden temporary name until its own rename arrives. A parked item whose rename never comes is reported under its temporary name at the next commit, logged at .error, never lost.

## Task

1. Write a Go test: rename A onto B's name before B moves, then B onto A's
   old name. Assert the final state.
2. Read the header and decide between:
   - accepting the rename by parking the colliding sibling under a hidden
     temporary name until its own rename arrives;
   - answering differently, so fileproviderd sends i32's rename first.
3. Fix it and re-run the scenario's swap step on the guest (fp120-scenario).

## Acceptance criteria

- The Go test passes. The guest swap step ends with fpaudit agreeing on
  swapA/swapB.
- No `modifyItem` retry loop in the log for the swap.

## Notes

- Not checked on the host; observed on guest macOS 27.2, 2026-11-09.

## Findings

- **2026-11-10 (group C, prompts/164), decision 23 approach (a).** The
  header (MacOSX 27.2 SDK, `NSFileProviderReplicatedExtension.h`,
  modifyItem "Error cases") says: "the extension can chose to either resolve
  the collision by moving one of the items away, or reject the modification
  with the NSFileProviderErrorFilenameCollision error code. In that error
  case, the system will be responsible for resolving the collision, by
  renaming one of the colliding items." The guest shows fileproviderd doesn't
  do that, so we move the item away ourselves.
- Implementation:
  - `store.RenameParking` (`gokopiafp/store/rename.go`): when the target
    name is held by another live item, that item is first renamed to
    `.kopiabrowser-parked-<itemID>-<name>` (cut to 255 bytes, `-N` if taken)
    in the same directory, with the new `Record.ParkedFrom` set to the name
    it left. Its base placement is tombstoned as for any rename. Its own next
    rename clears `ParkedFrom`. `opItemModify` uses it, so a rename never
    answers `already-exists` any more (create still does).
  - Excluded from snapshots: `overlayDir.buildEntries` skips parked
    records. `commitSnapshotToStore` leaves them pending without counting a
    commit skip, so there is no `STUCK RECORD` after an hour.
  - Not reported while parked: the working-set feed and the capability
    re-report skip parked records.
  - A parked item whose rename never comes: `createSnapshotChecked` calls
    `releaseParked` before every commit (debounced, Snapshot Now, the close
    flush). `Store.UnparkAll` clears `ParkedFrom`. The item keeps its
    temporary name, **goes into that commit** (so its bytes stay in the
    lineage), and is marked changed for the working-set feed. Go logs
    `[session] PARKED ITEM NEVER RENAMED: …`, and the event
    `rename.parked.unresolved` makes Swift log `PARKED ITEM NEVER RENAMED`
    at `.error`. The decision says "report it at the next commit". Putting
    it into that same commit, rather than one commit later, is my reading of
    "rather than losing it".
  - Not changed: `item.get` and `dir.enumerate` show a parked item under its
    temporary name. Hiding it from a listing would read as a deletion to
    fileproviderd. The window is normally milliseconds, because the holder's
    rename follows at once.
- Old tests that expected `already-exists` on a rename were updated:
  - `TestOpItemModifyErrors`: now a move under a file → `refused`;
  - `TestOpItemModifyRenameAlreadyExistsCode` →
    `TestOpItemModifyRenameOntoHeldNameParksTheHolder`;
  - `TestWriteOpEventModifyRenameCollisionIsDuplicate` →
    `…OntoHeldNameIsNew`;
  - the `TestDirEnumerateProperty` model: a collision parks the holder.
- Tests before the fix: `TestNameSwapThroughTempName`,
  `TestNameRotationOfThree` and `TestParkedItemNeverRenamedIsReportedAtCommit`
  all failed with `op item.modify failed: already-exists: renaming:
  "swapB.txt" already exists under "root"`. `TestParkedRecordExcludedFromSnapshot`
  and the store tests (`TestRenameParkingMovesOccupantAway`,
  `TestUnparkAll`) failed with `already exists`. All pass after.
- **Guest, 2026-11-10 (build 0d3ab43b, macOS 27.2).**
  - `make vm-test-swift ARGS=--fixture`: PASS. ext: 193 tests, 1 skipped,
    0 failures. app: 91 tests, 0 failures. The three new Swift tests passed.
  - fp120 scenario (`fp120-20261110T233112Z`): **the swapA/swapB
    MISMATCH rows are gone.** fpaudit: 321 agree, 7 known-limit,
    2 MISMATCH. The two left are 159 (`tagged.txt` tag) and the
    `kMDItemWhereFroms` xattr (Q5, decision 22). Pending anywhere in the
    domain: 0. I didn't change `limits`.
  - Writer log: `item.modify rename: parked id="i32" from=("i8","swapB.txt")
    as ".kopiabrowser-parked-i32-swapB.txt"`. i32's own rename to
    `swapA.txt` arrived in the same second (15:31:40). No `rename failed`
    after the deploy, so no retry loop. The 14:42–15:04 failures in the log
    are from the build that ran before this one.
  - Snapshot `40339cc5…` holds swapA.txt = 3 bytes and swapB.txt =
    2 bytes, which is right.
  - actionaudit on the scenario window (store via `cp -c`): 4 uploads,
    0 UNEXPLAINED, 0 MISMATCH, 17 MISSING. 16 are the known-benign
    descendants of the new scenario directory in the first upload. The 17th
    is new: see "New bugs".

## New bugs

- **A content edit racing `BuildOverlay` puts an error entry into the
  snapshot.** Seen in the guest fp120 run above, not caused by this change.
  `append.txt` (i42) was created at 15:31:43 as `delta/i42.1`. Snapshot Now
  at 15:31:46 logged it going into the upload at gen 1. The append's
  `item.modify content ok` landed in the same second and replaced the file
  with `i42.2`. Manifest `40339cc5…` then holds an error entry: `kopia ls`
  shows `Error in "…/append.txt": unable to open file: opening delta content
  for "append.txt": open …/delta/i42.1: no such file or directory`. The
  commit skipped i42 ("not found among siblings"), and the next commit
  (`551b7169…`) has the right 8 bytes. So the edit isn't lost, but one
  snapshot lacks the file, and actionaudit reports it as MISSING. The likely
  cause: `freezeContent`'s hard link fails because `UpdateContent` unlinked
  `i42.1` after `ModifiedRecords` was read, and the fallback to the live
  delta path finds the file gone. Suggest: on a failed link, re-read the
  record and link the current generation, or skip the item for this
  commit. Needs a number.
