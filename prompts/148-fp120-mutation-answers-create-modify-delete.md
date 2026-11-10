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

Test runs (2026-11-09, build 4998f974): `make test` (all Go) green on the
host; `make vm-test-swift ARGS=--fixture` on the guest: ext 176 tests,
1 skipped, 0 failures; app 91 tests, 0 failures. The new Swift tests pass,
and the 143 pin reports its expected failure. The Swift tests weren't run
before the fix (one VM slot), so their red state is shown only by the Go
tests.

Headers quoted from MacOSX27.2.sdk, `NSFileProviderReplicatedExtension.h`
unless named otherwise. Code read at d250c64f.

- **121 item 1 / J step 1 (unknown-item delete retried forever):
  confirmed and fixed** in 4998f974. Header (`deleteItem`, "Error cases"):
  "If the deletion targets an item that is unknown from the extension
  because that item may have already been deleted remotely, then the
  extension should report a success." Before: `Store.Delete` returned a
  plain `unknown item` error, `opItemDelete` → `op-failed`, Swift `mapError`
  default → `.serverUnreachable`. Now `store.ErrUnknownItem` (never
  allocated, removed, or a tombstone) → `item.delete` returns success
  (stats outcome `duplicate`), so Swift sees success with no mapping change.
  The never-index short-circuit still runs first, and a r/o domain still
  refuses first (`read-only` → `.deletionRejected`). Deleting `root` stays
  `op-failed`. Tests: `TestDeleteUnknownItemIsErrUnknownItem` (store),
  `TestDeleteUnknownItemReportsSuccess`,
  `TestDeleteUnknownItemOnReadOnlyDomainIsRefused` (session; the first
  failed before the fix with `op-failed: deleting: unknown item
  "i-never-allocated"`), `TestOpItemDeleteErrors` (had pinned the old
  `op-failed`; now expects success), Swift
  `ExtensionTests.testDeleteUnknownItemReportsSuccess`.
- **121 item 10 / J step 2 (recursive delete not reported): confirmed and
  fixed** in 4998f974. Header (`deleteItem`): "Unless the
  NSFileProviderDeleteItemRecursive options is passed, the deletion of a
  directory should be non-recursive. If the deletion is recursive the
  provider should take care of reporting the deletion of all the deleted
  items through the working set." So it is required, not optional.
  `Store.DeletePurged` returns the purged descendants, leaving out anything
  below a package (design §5.2), and `opItemDelete` passes them to
  `markItemsRemoved`, so they go out as `didDeleteItems`. The deleted item
  itself is not re-reported (fileproviderd started that delete). Tests:
  `TestDeletePurgedListsVisibleDescendants` (store),
  `TestRecursiveDeleteReportsPurgedDescendants` (session; before the fix,
  removals were `[]`). Not checked live; the feed is still memory-only (147).
- **I step 5 (`packageType` sent on every contents change, files
  included): refuted as a bug, pinned.** `opItemModify` only uses
  `PackageType` when the record is a directory and the content path is a
  directory. `TestModifyFileContentsIgnoresPackageType` (local and snapshot
  files: type stays `f`, no package type, new bytes stored).
- **I step 2 (chmod, 117): consistent, pinned.** Any non-zero owner bits
  asked for come back exactly, group/other zeroed, `item.get` agrees:
  `TestChmodOwnerBitsRoundTrip`; Swift `testModifyItemAnswersTheRequest`
  (r, rw, rx, rwx). Known deviations in the table below.
- **I step 4 (cycle): test landed, skipped; it found a new bug** (see New
  bugs). A rebase can't create a cycle: kopia has no moves, so an external
  rename is a remove plus an add with a new ID, and existing IDs are never
  reparented by a rebase. A cycle can only come from a `modifyItem` that
  asks for one, which the header says the system never sends for local
  changes. `TestReparentIntoOwnDescendantIsRefused` (skipped).
- **121 item 5 / 143 (`touch -m` alone): confirmed** (live in 143). Swift
  pin `testModifyDateAloneIsAnsweredAsStoredKnownGap143` with a strict
  `XCTExpectFailure`, so it flags once 143 lands. Fix not made here (see
  decision 1).
- **121 item 9**: already fixed by 135; not touched.

#### I6 field table (H step 1, I steps 1, 2, 5)

"Stored" = what the store keeps; "returned" = the completion's item.
Every completion today returns `stillPendingFields = []` and
`shouldFetchContent = false`.

| Field | createItem: stored / returned | modifyItem: stored / returned | I6 |
|---|---|---|---|
| `filename` | name / same | `Rename` / same | holds; collision → `.filenameCollision` |
| `parentItemIdentifier` | parent / same; unknown parent → `.noSuchItem` (header: "must fail the creation using the NSFileProviderErrorNoSuchItem") | `Rename` / same | holds. Rename into a tombstone, a file, or own descendant is accepted (New bugs) |
| `contents` | file → delta, dir+URL → package, symlink → target / `documentSize`, new version | `UpdateContent` or package replace / new version | holds; `packageType` ignored for files (pinned) |
| `contentModificationDate` | always the template's, even when not in `fields` / same | **only with `.contents`**; alone ignored / old date | **violated** for date-only modify (143) |
| `creationDate` | not stored (packages: birth time from disk, 113) / not returned (nil) | ignored / nil | unknown: whether nil counts as "does not match" is unverified; 119 notes fileproviderd keeps its own `ct` |
| `lastUsedDate` | not stored / nil | ignored / nil | same as creationDate |
| `favoriteRank` | not stored (design Q9 declined) / nil | ignored / nil | same |
| `typeAndCreator` | not stored as a field (FinderInfo xattr only if a snapshot had it) / nil | ignored / nil | same |
| `tagData` | xattr `_kMDItemUserTags` / same | merged xattrs / same | holds (Swift tests) |
| `extendedAttributes` | syncable names stored / filtered by `fileProviderSyncs` | merged, unseen names kept / same | holds for syncable names |
| `fileSystemFlags` | owner bits → `modeForUserBits` / file: `.userReadable` always + w/x from mode; dir: always rwx | `narrowedMode` / same rule | holds for files with read set. **Deviates:** no-read (`chmod 200`) returns readable; directories always rwx; `chmod 000` keeps the old mode; `.hidden` / `.pathExtensionHidden` are never stored or returned |

#### Decision proposals (not implemented)

1. **`stillPendingFields` vs storing the mtime alone (143).** 143 already
   chose for `contentModificationDate`: store it on its own (Swift forwards
   `modTime` whenever `.contentModificationDate` is in `changedFields`; Go
   updates only the record's mtime and marks it dirty). Proposal: do that.
   For the fields we don't store (`creationDate`, `lastUsedDate`,
   `favoriteRank`, `typeAndCreator`, `.hidden`), be careful with
   `stillPendingFields`. The header: "If the provider is not able to apply
   all the fields at once, it should return a set of stillPendingFields ...
   the system will attempt to modify the item later by calling modifyItem
   with those fields", and "if the set of stillPendingFields returned by the
   provider is identical to the set of fields passed to modifyItem, then the
   system will consider that these fields are not supported". So pending a
   strict subset (e.g. `fields=192`, mtime stored, `creationDate` pending)
   asks for a retry, which could loop like 119. Only the "pending ==
   changedFields" case means "unsupported". Recommendation: after 143 lands,
   check on the guest whether `fields=192` repeats. If it does, either
   store `creationDate` (BirthTime already exists for package files, 113)
   or answer with the template's own value for the unstored fields. Don't
   return a partial pending set blindly.
2. **`.mayAlreadyExist` matching (H step 2).** Today the option is
   ignored: a reimport makes a second record or hits `already-exists` →
   `.filenameCollision` → fileproviderd renames ("(restored)" copies).
   Proposal, cheapest first, as the option's doc asks: same parent and
   name, same type, then for a file the same size and mtime (to the
   second) against a **clean** record → return that record (its ID and
   version). A directory matches by name and type (the header merges its
   children with `.mayAlreadyExist`). No match and `contents == nil`
   (dataless on disk) → return a nil item, as the header says: "you should
   return a nil item if you are not able to match the created item with an
   existing item from the provider." Content hashing against the ObjectID
   needs the repository's keyed hash, so it's a later, more expensive step.
   `importDidFinish` isn't needed for this. See New bugs for the nil-content
   case today.
3. **`.deletionConflicted` (H step 3).** The template carries the ID we
   deleted. Proposal: keep minting a new ID (I3: IDs are never reused;
   `createdItem` carries our ID anyway, which the header allows: "the
   itemIdentifier which should be the identifier assigned to that item by
   the provider"). Add a Go test once a fake caller can set the option.
4. **`baseVersion` and `.failOnConflict` vs LWW (Q8; I step 3, J step 3).**
   `.failOnConflict` is only sent when the Info.plist declares
   `NSExtensionFileProviderSupportsFailingUploadOnConflict`
   (`NSFileProviderModifyItemOptions.h`); ours doesn't, so it never comes.
   Proposal: keep LWW for `modifyItem` (design Q8), and return our content
   (consistent, no `shouldFetchContent`). For `deleteItem` the header names
   the answer: fail "because the baseVersion is out of date ... with the
   NSFileProviderErrorDeletionRejected error code which will cause the
   system to re-create the deleted item". Proposal: for a clean record
   whose Base ObjectID changed through a rebase after `baseVersion`
   (`baseVersion.contentVersion` ≠ the current content version), answer
   `.deletionRejected` with the item, so a remote edit isn't silently
   dropped by a stale local delete. This departs from LWW only for
   deletes; the user decides.

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_

- **`Store.Rename` accepts a move under the item's own descendant.** No
  ancestor check (`store.go` `Rename`). The two directories leave the tree
  (a detached cycle), so their subtree drops out of the next snapshot.
  Reproduced by `TestReparentIntoOwnDescendantIsRefused` (skipped until the
  fix). The header says the system never sends this for local changes, so
  it is low-likelihood, but the store should refuse it (or break the cycle,
  per "Cycle handling"). The same function only checks that the new parent
  record exists: a tombstone or a file is accepted as a parent too.
- **`createItem` with `.mayAlreadyExist` and no contents for a file
  retries forever.** The header: "the content may be nil if the item is
  found by the system without any associated content". `createEntry` then
  does `os.Open("")` → `op-failed` → `.serverUnreachable`. Only reached on a
  reimport. Fix with decision 2 (return a nil item when there's no match).
- **Deleting the root answers `op-failed` → `.serverUnreachable`.** It
  should be a permanent code (`.deletionRejected`). The root's capabilities
  should keep fileproviderd from asking; minor.
