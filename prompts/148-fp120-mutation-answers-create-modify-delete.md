---
id: 148
title: "120 sub-prompts H, I, J: prove create, modify and delete answers match the header (unknown-item delete success, stillPendingFields fidelity, recursive-delete reporting, options and baseVersion)"
status: in-progress
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, createItem, modifyItem, deleteItem, error-mapping, 120]
---

## Goal

Prove create, modify and delete answers match the header (unknown-item delete success, stillPendingFields fidelity, recursive-delete reporting, options and baseVersion). A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompts H,
  I, J; invariants I3, I6, I7.
- [[121-fileproviderd-contract-violations-found-reading-120]] items 1, 5,
  10, 11. [[143-touch-t-mtime-reverted-on-mount]] (item 5, confirmed live).
  [[119-never-index-sentinel-mtime-loop]] (the mtime loop shape). Item 9 is already fixed by 135.
- `design.md` §5.2, §7, Q5 "Limits", Q8; `runbook.md` §2 "Diagnosing lost
  moves/renames" (the error-mapping history, the 2026-08-11 storm).
- SDK `NSFileProviderReplicatedExtension.h` (`createItemBasedOnTemplate`,
  `modifyItem`, `deleteItem` "Error cases"), `NSFileProviderModifyItemOptions.h`.
- Code: `gokopiafp/session/ops.go` `opItemDelete` :1397-1456;
  `gokopiafp/store/store.go` :1656-1720 (`Delete`, `purgeChildrenLocked`);
  `Extension.swift` `createItem` :671-730, `modifyItem` :732-790,
  `mapError` :1163-1204, `mapDeleteError` :1140-1146. Tests: `ops_test.go`,
  `metadata_test.go`, `ExtensionErrorMappingTests.swift`, `ExtensionTests.swift`.

## Task

1. **Fix item 1** (failing Go test first): `Store.Delete` returns an
   `ErrUnknownItem` sentinel, and `opItemDelete` reports success for it.
   Swift maps that to success. Check the never-index short-circuit stays.
2. **Item 10**: quote the header on recursive deletes. If it requires
   reporting, call `markItemsRemoved` for purged descendants (test first).
   Otherwise refute it with the quote.
3. H/I table: every template field vs stored vs returned (H step 1, I steps
   1, 2, 5). Pin chmod (117) and `packageType` for files with tests.
4. **Decision proposals, not implemented:** `stillPendingFields` for
   unstored fields vs storing mtime alone (143; check whether 143 already
   chose); `.mayAlreadyExist` matching; `.deletionConflicted`; baseVersion
   and `.failOnConflict` vs LWW (Q8); the cycle-break test (I step 4) can
   land as a test.

## Acceptance criteria

- Item 1 fixed with Go and Swift tests.
- Item 10 fixed or refuted with the header quote.
- I6 field table plus pinning tests in `make test` / `vm-test-swift`.
- Decision proposals in Findings.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### Findings

_(confirmed: test + commit; refuted: evidence; decision: proposal awaiting the user)_

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_
