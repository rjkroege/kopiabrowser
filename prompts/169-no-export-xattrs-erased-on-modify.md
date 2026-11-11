---
id: 169
title: "A SYNCABLE+NO_EXPORT xattr from a snapshot (kMDItemWhereFroms, kMDItemFinderComment) is erased from the store on the next modifyItem with .extendedAttributes"
status: backlog
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-10
tags: [xattr, metadata, item, data-loss, 164]
---

## Goal

An xattr fileproviderd never syncs is never removed from the store because
fileproviderd left it out of a modify.

## Context

Found by group J2 (prompts/164, decision 22), not fixed there. See design.md
Q5 "Limits" (SYNCABLE+NO_EXPORT names are never sent, measured 2026-11-10)
and `app/KopiaExtension/Item.swift` (`fileProviderSyncs`, `mergedXattrs`).

- `kMDItemWhereFroms` and `kMDItemFinderComment` have xattr flags 0x9
  (SYNCABLE | NO_EXPORT). fileproviderd never sends them in
  `createItem`/`modifyItem`, though `xattr_preserve_for_intent(SYNC)` is
  true for them.
- `Item.fileProviderSyncs` treats them as synced, so `Item.mergedXattrs`
  drops any such name missing from a `modifyItem` with
  `.extendedAttributes`.
- Effect: a WhereFroms or FinderComment that came from a snapshot made
  outside the mount is erased from the store, and so from the next
  snapshot, as soon as fileproviderd sends any other syncable xattr change
  for that file.

## Task

Test first (a record holding WhereFroms, then a modify carrying only a
`#S` xattr). Fix: also treat a name with `XATTR_FLAG_NO_EXPORT` as not
synced, so it is kept. Update fpcheck's xattr digest, which mirrors the
rule. Check on the guest whether fileproviderd writes such names to disk
when `item(for:)` reports them.

## Acceptance criteria

- The test fails before and passes after; the fp120 table still agrees.

## Notes

- Swift tests only through `make vm-test-swift ARGS=--fixture`.
