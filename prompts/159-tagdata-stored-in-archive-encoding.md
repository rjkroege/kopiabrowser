---
id: 159
title: "Finder tags are stored in fileproviderd's tagData encoding (NSKeyedArchiver) as the _kMDItemUserTags xattr, so snapshots and restores carry tags Finder can't read"
status: backlog
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, tags, xattrs, metadata, restore, 120]
---

## Goal

Tags round-trip in both directions: the snapshot holds the real
`com.apple.metadata:_kMDItemUserTags` xattr encoding, and fileproviderd
gets the `tagData` encoding it expects.

## Context

- Found by [[151-fp120-z-audit-tooling]]'s guest dry run (fpaudit MISMATCH
  2: tagged.txt, tag field). Seen in the store and in the `makeItem`
  output. The restore half is inferred, not run.
- `Item.mergedXattrs` (`app/KopiaExtension/Item.swift`) writes `tagData`
  verbatim as the tag xattr. `tagData` comes from the `_kMDItemUserTags`
  xattr on the way out.
- prompts/112 (xattrs), [[148-fp120-mutation-answers-create-modify-delete]],
  `design.md` Q5 "Limits".
- SDK `NSFileProviderItem.h`, `tagData`: quote its encoding contract.

## Task

1. Pin both encodings with a Swift test: a tag set via `modifyItem tagData`
   → the stored xattr bytes (must be the binary plist array of strings
   Finder writes), and the stored xattr → returned `tagData`.
2. Convert at the boundary in both directions.
3. On the guest, tag a file, snapshot it, restore it with the kopia CLI,
   and check `mdls -name kMDItemUserTags`.

## Acceptance criteria

- The Swift test passes on the VM. A guest restore shows the tag.
- fpaudit agrees on `tagged.txt`.

## Notes

- Existing snapshots may already hold archive-encoded tags. Decide whether
  a reader should also accept that form.

## Findings

_(group D of prompts/164, 2026-11-10)_

- **The two encodings.** `tagData` from fileproviderd (guest macOS 27.2,
  fp120 `tagged.txt`, 408 bytes) is an NSKeyedArchiver plist of
  `{v: 1, t: [["Red", 6]]}`: a version and an array of `[name, color]`.
  The `com.apple.metadata:_kMDItemUserTags` xattr is a binary plist array
  of `"name\ncolor"` strings; Finder writes the color even when it is 0
  (`NSURLTagNamesKey` `["Foo","Red","Bar Baz"]` on the host gave
  `["Foo\n0","Red\n6","Bar Baz\n0"]`). The SDK (`NSFileProviderItem.h`,
  `tagData`): "An abstract data blob representing the tags associated with
  the item … Starting in macOS 12 and iOS 15, the system suppports the
  value of the `com.apple.metadata:_kMDItemUserTags` xattr as a valid
  `tagData` blob input." Only that direction is documented.
- **Fix (Swift only, `Item.swift`).** `Item.tagXattr(fromTagData:)`
  converts the archive (secure decode: NSDictionary, NSArray, NSString,
  NSNumber) to the xattr's plist; an archive with no tags clears the
  xattr; any other blob (already the xattr's encoding, or an unknown shape)
  is stored as it came. `mergedXattrs` stores tags through it, and also
  rewrites a stored archive whenever extendedAttributes changes.
  `Item.tagData` answers the stored xattr bytes (the documented input), so a
  tag written by a kopia client outside the mount reaches fileproviderd
  unchanged; a stored archive is converted on the way out. Go is unchanged:
  it stores whatever Swift sends. The `item metadata` log line gained
  `storedTagBytes=`.
- **Old snapshots (the Notes question).** Readers accept the archive: inside
  the mount it is converted on the way out and rewritten in the store at
  the item's next tag or xattr change, so the next commit carries the right
  bytes. Snapshots taken before the fix can't be rewritten: a `kopia
  restore` of one writes a tag xattr Finder can't read. Likewise a package
  root tagged through `modifyItem` before the fix gets the archive written to
  disk by `package.materialize` until its next metadata change.
- **Tests.** New: `ItemMetadataTests.testArchivedTagDataStoredAsFinderXattr`,
  `testFinderXattrTagDataStoredVerbatim`, `testStoredFinderXattrIsTagData`,
  `testLegacyArchivedTagReadAndMigrated` (fixture `TagFixtures.archivedRed` is
  the real bytes from the guest), and
  `ExtensionTests.testModifyItemStoresArchivedTagDataAsFinderXattr`
  (modifyItem with the archive → stored xattr and answered tagData are
  `["Red\n6"]`). `make vm-test-swift ARGS=--fixture` with only the tests
  (7c9daa53): `ext: Executed 200 tests, with 1 test skipped and 11
  failures`, all in the three archive tests (e.g. `stored tag xattr:
  YnBsaXN0MDDUAQIDBAUGBwpYJHZlcnNpb25ZJGFyY2hpdmVyVCR0bw==`, the archive).
  With the fix: `ext: Executed 200 tests, with 1 test skipped and 0
  failures`, `app: Executed 91 tests, with 0 failures`.
- **fp120 on the guest** (`fp120-20261111T000132Z`): `322 agree, 7
  known-limit, 1 MISMATCH`; the one MISMATCH is `xattr.txt` xattrs
  (decision 22, group J). `tagged.txt` tag: `audit=Red disk=Red
  expected=Red store=Red`. Guest log, Provider: `tagData=true tagBytes=408
  storedTagBytes=50`, one modify, no repeat after the answer.
- **Restore (Task 3).** `kopia restore
  k42f7b91c…/fp120-20261111T000132Z/tagged.txt ~/restore159/tagged.txt` on
  the guest: the xattr is the bplist `["Red\n6"]`, `mdls -name
  kMDItemUserTags` shows `(Red)` (after `mdimport`; under `/tmp` Spotlight
  doesn't index and shows null), and `NSURLTagNamesKey` gives `Red`.
- actionaudit not run: the Go write path is unchanged (Swift converts before
  the FFI call).

## New bugs

None.
