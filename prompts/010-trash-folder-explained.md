---
id: 010
title: "Why is there a .Trash folder? (explain/verify)"
status: done
priority: low
type: research
created: 2026-08-07
updated: 2026-08-12
tags: [fileprovider, trash]
---

## Goal

Explain why a `.Trash` folder appears under every domain's mount, and
confirm it's inert.

## Context

`~/Library/CloudStorage/<domain>/.Trash` is system scaffolding, not
application data. Every `NSFileProviderReplicatedExtension` domain gets a
reserved trash container from the FileProvider framework itself
(`NSFileProviderItemIdentifier.trashContainer`); `fileproviderd` creates the
on-disk `.Trash` folder as part of the standard domain layout and tags it
with the `com.apple.fileprovider.trash` xattr — independent of whether the
extension implements trashing.

## Task

KopiaBrowser explicitly opts out (design.md Q9, "no trash — feature cut"):
`Extension.swift` returns `.noSuchItem` for `item(for: .trashContainer)` and
an `EmptyEnumerator` for enumerating it, and `capabilities` never advertises
`.allowsTrashing`.

## Acceptance criteria

- `.Trash` exists (system boilerplate) but stays permanently empty —
  nothing ever gets routed into it.
- Deletes in Finder go straight through `deleteItem`/`DomainSession.deleteItem`
  as real deletes; recovery is via `.snapshots/<older-timestamp>/` instead
  (design.md Q3), not the trash can.
- Covered by `testItemForTrashContainerReturnsNoSuchItemWithoutTouchingFFI`
  and `testEnumeratorDispatchForWorkingSetTrashAndDirectory` in
  `ExtensionTests.swift`.

## Notes

Verified via `mdls`/`xattr -l` on a live mount, confirming the xattr and
system-scaffolding origin.
