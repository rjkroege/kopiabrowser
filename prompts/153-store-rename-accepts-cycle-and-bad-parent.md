---
id: 153
title: "Store.Rename accepts a move under the item's own descendant, a tombstone or a file as the new parent, and the subtree drops out of the tree and the next snapshot"
status: backlog
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, modifyItem, store, rename, tree-shape, 120]
---

## Goal

`modifyItem` reparenting must keep invariant I2 (no cycles; every item
reaches the root). Refuse, or break, a move that would violate it.

## Context

- Found by [[148-fp120-mutation-answers-create-modify-delete]] (120
  sub-prompt I step 4). The test `TestReparentIntoOwnDescendantIsRefused`
  (`gokopiafp/session/mutation_answers_test.go`) is landed but skipped.
- [[120-sanity-check-extension-fileproviderd-communication]] I2.
- `NSFileProviderReplicatedExtension.h`, `modifyItem`: the provider must
  handle cycles. The system never sends one for local changes, so this is
  low likelihood. A rebase can't create one either: kopia has no moves, and
  an external rename arrives as a remove plus an add with a new ID.
- Code: `gokopiafp/store/store.go` `Rename` (no ancestor check, no type or
  tombstone check on the new parent).

## Task

1. Un-skip the test. Add cases for a tombstone parent and a file parent.
2. Make `Rename` refuse these moves with a sentinel error, and map that to a
   permanent Swift code (not `.serverUnreachable`).

## Acceptance criteria

- All three cases fail before the fix and pass after, in `make test`.
- The error mapping is pinned in `ExtensionErrorMappingTests.swift`.

## Notes

- Also from 148, minor, can go in the same change: deleting `root` answers
  `op-failed` (`.serverUnreachable`). It should be a permanent code.
- Also found by [[150-fp120-enumeration-and-actions]]: a cycle would make
  the ancestor walks (`packageRootOf`, the underGit walk) loop forever.

## Findings

- **2026-11-10 (group C, prompts/164).** Fixed on the group C worktree
  branch, together with 158 (both change `Store.Rename`).
- `Store.Rename` and the new `Store.RenameParking` share
  `checkMoveLocked` (`gokopiafp/store/rename.go`). The new parent must be a
  live directory (not a tombstone, not a file or symlink), and neither the
  item nor one of its descendants (an ancestor walk from the new parent,
  bounded by `store.MaxAncestorDepth`). Moving the root is refused too. All
  wrap the new sentinel `store.ErrInvalidMove`, and `opItemModify` answers
  the new code `refused`. Deleting the root wraps `store.ErrDeleteRoot` →
  `refused`.
- Swift: `refused` → `.cannotSynchronize` (keeps the local change, stops
  retrying), or `.deletionRejected` on deleteItem. `mapDeleteError` now
  carries the item for a refused root delete as it does for a read-only one
  (`isReadOnlyRefusal` renamed `isDeletionRefusal`). Pinned in
  `ExtensionErrorMappingTests` (`testRefusedMapsToCannotSynchronize`,
  `testRefusedDeleteMapsToDeletionRejected`).
- A choice: a tombstone parent answers `refused`, not `not-found`. The
  header allows `.noSuchItem` "with the parent item", but our mapping can't
  attach the parent, and a bare `.noSuchItem` on modifyItem tells
  fileproviderd the *item* is gone, so it deletes it on disk (cf. 152).
- Ancestor walks bounded: `packageRootOf` and `underGitLive` stop at
  `store.MaxAncestorDepth`, for stores written before the fix.
- Tests. Before the fix, `TestReparentIntoOwnDescendantIsRefused`
  (un-skipped, plus grandchild and self cases) crashed the whole test
  binary: the debounce committed the accepted move, and
  `commitSnapshotToStore`'s `listChildren` recursed forever (`fatal error:
  stack overflow`, createsnapshot.go:348). That is this issue's "ancestor
  walks can loop" note, seen in practice. `TestReparentUnderFileOrDeletedDirIsRefused`:
  `op item.modify succeeded, want error refused`. `TestDeleteRootIsRefused`:
  `error code = op-failed (deleting: cannot delete the root), want refused`.
  Store level, `TestRenameRefusesInvalidMoves`: 5× `Rename = <nil>, want
  ErrInvalidMove`. All pass after.
