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
