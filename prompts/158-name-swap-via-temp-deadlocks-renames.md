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
