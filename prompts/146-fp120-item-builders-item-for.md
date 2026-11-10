---
id: 146
title: "120 sub-prompt A: prove item(for:) returns the same item as every other path (three Go item builders, Item mapping), fix the UnderGit and makeItem read-only fallback divergences"
status: in-progress
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, consistency, item, item-for, 120]
---

## Goal

Prove item(for:) returns the same item as every other path (three Go item builders, Item mapping), fix the UnderGit and makeItem read-only fallback divergences. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompt A
  (the task text), invariants I1, I3, I7, the shared `NSFileProviderItem`
  table and its 2026-11-09 drift check.
- [[121-fileproviderd-contract-violations-found-reading-120]] items 7, 8, 12.
- `design.md` §4, §5.2; `runbook.md` §2, §4.
- SDK `NSFileProviderReplicatedExtension.h` (`itemForIdentifier`: noSuchItem
  semantics), `NSFileProviderItem.h`.
- Code: `gokopiafp/session/ops.go` (`itemFromRecord`, `itemFromRecordLive`
  ~:148-191, `itemFromDirEntry` :232-255, `opDirEnumerate` ~:755-760,
  `opItemGet`), `snapshots.go` (`neverIndexSentinelItemFor`),
  `app/KopiaExtension/Extension.swift` `makeItem` :605-607,
  `capsresync.go` :58-72, `Item.swift`. Existing tests:
  `ItemMappingTests.swift`, `ops_test.go`, `never_index_test.go`.

## Task

Do 120 sub-prompt A steps 1-5 as written, with these updates:
- Item 7 is believed unreachable (only files go dirty with a Base,
  `store.go`:1452). Pin that with a test instead of fixing.
- **Fix item 8** (failing test first): `itemFromDirEntry` sets `UnderGit`
  the same way the record path does.
- **Fix item 12**: `makeItem` must not fall back to read-only capabilities
  on a transient `session()` failure. Since 135, `session()` can block about
  30 s, and capsMode doesn't record the fallback. Pass the session (or its
  r/o state) in. Check `mapDeleteError`'s call (:1143) too.
- Step 4 (not-found audit) result goes to Findings as a list of cases.

## Acceptance criteria

- `session/consistency_test.go` compares `dir.enumerate` with `item.get`
  field by field on a fresh store and after reopen, and passes.
- A Swift test compares both through `Item` (via `make vm-test-swift`).
- Items 8 and 12 are fixed with tests. Item 7 is pinned or refuted.
- Not-found audit recorded.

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

**Step 1: builder inventory (2026-11-09, base d250c64f).** Every Go `Item`
comes from one of three builders:

| Field | `itemFromRecord` (+`Live`) | `itemFromDirEntry` | `neverIndexSentinelItemFor` |
|---|---|---|---|
| ID, Parent, Name, Type | record | registered ID, listed dir, `de` | `<parent>/.metadata_never_index`, `f` |
| Size, ModTime | Base if clean, else record | `de` | 0, 2020-01-01 |
| Version | `local:<gen>`; clean: ObjectID or kept `CommittedContentVersion`; package `pkg:<gen>` | ObjectID | `neverindex-2` |
| Dirty / Uploading | record / `markUploading` (not on create/modify/putback answers) | false | false |
| Mode, Xattrs | `EffectiveMode`/`EffectiveXattrs` (public only) | `de.Permissions`/`de.Attributes` (public only) | 0644 / none |
| UnderGit | `underGitLive(ParentID)` (Live only) | **was never set** | true |
| SymlinkTarget | local: record; clean Based: `ReadSymlink`; dirty Based: none | `ReadSymlink` | — |
| PackageType | record | n/a: a package child is answered from its record | — |

Callers: `itemFromRecordLive` serves item.get, dir.enumerate (store
children, registered packages), create, modify, put-back, the change feed,
capsresync and repo.open's root. The bare `itemFromRecord` is used only by
`ItemFromRecord` for `cmd/fpstate`. No other builder exists.

- **121 item 8 (UnderGit)**: **confirmed and fixed**, b2083d92.
  `TestConsistencyRecordStatesEnumerateMatchesItemGet` failed before the fix
  on its fresh-store-from-commit phase, with only this difference:
  `.git/annex.mp4: dir.enumerate and item.get disagree: UnderGit: false ≠ true`.
  `itemFromDirEntry` now sets `UnderGit: s.underGitLive(parentID)`, the same
  call the record path makes. Passes after.
- **I1 field by field (step 2)**: **confirmed to hold**, other than item 8.
  `session/consistency_test.go` (b2083d92):
  `TestConsistencyFixtureEnumerateMatchesItemGet` (whole P0 fixture: fresh
  store, second listing, reopen; all three walks equal) and
  `TestConsistencyRecordStatesEnumerateMatchesItemGet` (created file, dir and
  symlink, content-modified, renamed, reparented, metadata-modified,
  tombstoned, package, `.git` file and sentinel; dirty, committed, reopened,
  fresh store from the commit). Every `Item` field matched, including Mode
  and Xattrs from the two decoders and the version after the commit.
- **121 item 7 (dirty symlink with a Base)**: **refuted**, pinned by
  `TestDirtySymlinkWithBaseIsUnreachable` (b2083d92): `UpdateContent` and
  `item.modify` with contents both refuse a symlink, and the record stays
  clean with its target. The only other way to become dirty is reconcile,
  which needs a delta file named after the record, and only file content is
  ever written there. Reconcile doesn't check the type itself.
- **Step 3, Swift through `Item`**: `EnumeratorTests.
  testEnumeratedItemsMatchItemForOnFreshAndReopenedStore` (0be182f4) walks
  the fixture through `DirectoryEnumerator` and compares every
  `NSFileProviderItem` property with `item(for:)`, on a fresh store and
  after a reopen. **Passes** (VM, guest macOS 27.2, 2026-11-09, both on
  the pre-fix and the fixed tree).
- **VM runs** (`make vm-test-swift ARGS=--fixture`, deploy a7309f9d,
  healthy): on 0be182f4's app sources, ext 174 tests, 1 failure, which is
  `testMakeItemKeepsTheSessionsModeWhenTheSessionCannotReopen`
  (ExtensionTests.swift:273, XCTAssertFalse failed); app 91 tests, 0
  failures. On fca0588b: ext 175 tests, 0 failures (1 skip, the
  source-tree check); app 91 tests, 0 failures. `make vm-fixture` afterwards.
- **121 item 12 (`makeItem` r/o fallback)**: **confirmed and fixed**,
  fca0588b. `makeItem(ffi)` called `session()` a second time and answered
  read-only when it threw. That happens when the cached session was dropped
  between the two calls (`invalidate`, `writerLost`, `reopenThroughWriter`
  run off `queue`) and the reopen fails. Since 135 that reopen can also wait
  ~30 s for the writer. capsMode records only the session's own mode, so a
  r/w item answered read-only was never re-reported. Failing test
  `ExtensionTests.testMakeItemKeepsTheSessionsModeWhenTheSessionCannotReopen`
  (0be182f4). Fix: `makeItem(_:from:)` takes the session the item came from,
  at every call site (item(for:), fetch, partial fetch, create, modify, the
  directory enumerator, which now caches the session with its pages, and
  the working-set baseline/feed). `mapDeleteError` takes the refusing
  session and reads the item from it (`testMapDeleteErrorUsesTheRefusingSession`).
  design.md P7 "Mode changes" updated.

**Step 4: not-found audit of `opItemGet` and its callees.** fileproviderd
deletes the disk copy on `noSuchItem` (`NSFileProviderReplicatedExtension.h`,
`itemForIdentifier`: "the system will consider the item has been removed from
the domain and will attempt to delete it from disk").

1. **Unknown ID** (`!ok`): never existed, a local-only item deleted outright,
   descendants purged by a recursive delete, clean records a rebase dropped
   because another client deleted them. All really gone.
2. **Tombstone**: a deleted Based record keeps its ID as the tombstone,
   so its item.get is not-found: really gone. A rename plants a **new** record
   (new ID) as the tombstone at the old placement, so the moved item's ID
   still resolves. Checked in `Store.Rename` (store.go ~1620) and by the
   rename/reparent cases in the consistency test.
3. **Store read error answered as not-found: wrong.** `Store.getLocked`
   returns "not found" for any `db.View` error or record decode error. In
   particular, once the session's store is closed, every item.get on it
   says `not-found`. Reproduced with a throwaway test: take the `*Session`,
   `repo.close` the handle, then `opItemGet` returns
   `{"error":{"code":"not-found","message":"no item \"i2\""}}` for README.txt.
   Nothing orders a running request against `close`: `withSession` hands
   out the pointer with no in-flight count. Paths that close while requests
   run: `invalidate()` and `reopenThroughWriter()` (not on `queue`), the
   writer's SIGTERM close of all sessions, and repo.open's "reopened with a
   different configuration" close. Filed below under New bugs.
4. **The `.metadata_never_index` sentinel never says not-found.** item.get
   answers `<anything>/.metadata_never_index` without checking the parent:
   reproduced for a parent renamed away from `.git` (dir.enumerate no longer
   lists it), for a deleted parent, and for a parent ID that never existed.
   The opposite of a wrong not-found. It breaks I3 (a deleted item comes
   back from item(for:)) and I1 (item(for:) answers what the listing
   dropped), but it causes no data loss. Decision proposal below.
5. **Swift side**: `.trashContainer` → `noSuchItem` (no trash, Q9, correct);
   the Debug `Faults.itemNotFound` injection. `mapError` maps only the Go
   code `not-found` to `noSuchItem`, so a session-open failure never becomes
   noSuchItem.

**Decision proposals**

- **D1, sentinel lookup**: have item.get (and item.modify) return the
  sentinel only while its parent record exists and is named `.git`, and
  `not-found` otherwise. Risk: fileproviderd then deletes a sentinel on
  disk, which is the intent.
- **D2, symlink target read failure**: `itemFromRecordLive`/`itemFromDirEntry`
  log a `ReadSymlink` error and answer the symlink with no
  `symlinkTargetPath`: the prompts/065 failure shape, on a transient repo
  error. Proposal: fail the op with `op-failed` (retryable) instead of
  answering an item without its target.

### New bugs

- **item.get on a closing session answers `not-found`** (audit case 3
  above). A request that is already inside `withSession` when its session
  closes reads a closed bbolt, and `Store.getLocked` turns the error into
  "not found". fileproviderd then deletes the item's disk copy, or creates it
  again if it has local changes. The same applies to `dir.enumerate`,
  `content.ensure` and the write ops' lookups. Fix sketch: an in-flight
  counter (RWMutex) on Session that `close` waits on, plus `getLocked`
  returning an error that the ops map to a transient code instead of
  `not-found`. Reproduction: the throwaway test in Findings case 3. Not
  observed live.
