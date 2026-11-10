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
