---
id: 169
title: "A SYNCABLE+NO_EXPORT xattr from a snapshot (kMDItemWhereFroms, kMDItemFinderComment) is erased from the store on the next modifyItem with .extendedAttributes"
status: done
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-11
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

Fix accepted by the user (2026-11-11). See "Guest experiment" below for
why.

1. Test first: a record holding WhereFroms, then a modify that carries
   only a `#S` xattr. It fails before the fix.
2. Ship `NSExtensionFileProviderAdditionalSyncableExtendedAttributes` in
   `app/Provider/Info.plist`, listing `com.apple.metadata:kMDItemWhereFroms`
   and `com.apple.metadata:kMDItemFinderComment` (as branch
   `exp-169-syncable-xattrs`, without `org.example.plain169`).
3. `Item.fileProviderSyncs`:
   - true for a name on that list, read from the bundle's Info.plist so
     there is one list;
   - otherwise libSystem's rule, but false for a NO_EXPORT name, so an
     unlisted NO_EXPORT name is kept rather than erased.
4. Mirror the rule in fpcheck's xattr digest.
5. Update design.md Q5 Limits, and xattr.txt's `limits` in the fp120
   table.

## Acceptance criteria

- The test fails before and passes after; the fp120 table still agrees.

## Notes

- Swift tests only through `make vm-test-swift ARGS=--fixture`.


---

confirm:

- the set of xattr is arbitrary as in it's a KV on the fs item
- fileproviderd only tells us about some xattr keys
- and only lets us restore some xattr keys
- i.e. fileproviderd has a whitelist of xattr keys
- this bug is what happens when a file has a key outside of the fileproviederd whitelist?
### Answers (2026-11-11)

- **The set of xattrs is arbitrary, a KV on the fs item?** Yes. Each name
  maps to a byte value on the inode. The kopia fork stores all of them in
  `DirEntry.Attributes`, capped at 8 KiB per value.
- **fileproviderd only tells us about some xattr keys?** Yes. It sends a
  name only if it passes the sync rule, and the measurement says a
  NO_EXPORT name doesn't arrive even when it passes. The rule is libSystem's
  `xattr_preserve_for_intent(name, SYNC)`, which decides from flags. Those
  flags come from a built-in table of known `com.apple.*` names, plus a
  `#S`-style suffix on the name itself. So it is partly a fixed list and
  partly a naming convention anyone can opt into
  (`org.example.foo#S`).
- **And only lets us restore some?** Partly unverified. We only offer the
  synced names (`Item.extendedAttributes` filters with
  `fileProviderSyncs`), so we have never tested whether fileproviderd would
  write any other name onto the materialized file. The Task's last check
  covers the NO_EXPORT case. Names fileproviderd doesn't sync are still
  restored by `kopia restore`; they just never appear in the mount.
- **So fileproviderd has a whitelist?** Effectively yes, for both
  directions it handles: the sync rule above, minus NO_EXPORT names.

- **This bug is a key outside the whitelist?** No, it's the opposite edge.
  A name outside the rule is safe: `mergedXattrs` keeps every name for
  which `fileProviderSyncs` is false, because fileproviderd never sends it
  and so its absence means nothing. The bug is a name that our copy of the
  rule counts as synced (`xattr_preserve_for_intent` passes) but that
  fileproviderd never actually sends, because it is NO_EXPORT
  (kMDItemWhereFroms, kMDItemFinderComment). A `modifyItem` with
  `.extendedAttributes` replaces every name we count as synced. These
  names are missing from it, so we read the absence as a deletion and
  erase them. The fix brings our rule in line with fileproviderd's real
  one: NO_EXPORT names count as not synced.

So kMDItemFinderComment can't be stored to the repo and then recovered?

> **Answer (2026-11-11):** It splits into storing, getting it back through
> `kopia restore`, and getting it back through the mount.
>
> - **Stored in the repo:** only by a snapshot made outside the mount
>   (`kopia snapshot create` of a real directory). A comment set inside the
>   mount never reaches the extension, so it is never stored (design.md Q5
>   Limits).
> - **Recovered with `kopia restore`:** yes. The fork writes every stored
>   xattr back, and this bug is what currently loses it on the way. Today
>   a stored comment survives only until the first xattr modify of that
>   file in the mount.
> - **Recovered through the mount:** unknown.
>   - Today `item(for:)` does report it, since `fileProviderSyncs` counts
>     it as synced. Whether fileproviderd then writes it onto the
>     materialized file is the Task's unmeasured guest check.
>   - The Task's fix as written changes that. `fileProviderSyncs` drives
>     both the merge and `Item.extendedAttributes`, so treating NO_EXPORT
>     as not synced also stops us from reporting the name. The comment
>     would be kept in kopia but never shown in the mount.
>
> **Discussion: two decisions.**
>
> 1. **Split the predicate.**
>    - `fileProviderSends(name)`: the sync rule minus NO_EXPORT. It drives
>      the "missing means deleted" merge, which is the data-loss fix and
>      safe regardless.
>    - `weReport(name)`: what `item(for:)` offers. Keep reporting NO_EXPORT
>      names if the guest check shows fileproviderd writes them to disk;
>      otherwise drop them as noise.
>
>    I recommend the split, with the guest check deciding `weReport`.
> 2. **Make it sync both ways.** Try the Info.plist key
>    `NSExtensionFileProviderAdditionalSyncableExtendedAttributes` (untried,
>    design.md) with kMDItemWhereFroms and kMDItemFinderComment. If
>    fileproviderd then sends them, a comment set in the mount gets stored
>    too, and the comment round-trips like a tag. This is a short guest
>    experiment, worth doing before the fix so we know which rule to
>    encode.
>
> Caveat: Finder may also keep its comment in the folder's `.DS_Store`,
> not only in the xattr. I haven't verified this; it only matters for what
> Finder displays.

## Guest experiment: `NSExtensionFileProviderAdditionalSyncableExtendedAttributes` (2026-11-11)

Branch `exp-169-syncable-xattrs` (79f0676a, experiment only, not merged)
adds the key to `app/Provider/Info.plist` NSExtension, as an array of
names: `com.apple.metadata:kMDItemWhereFroms`,
`com.apple.metadata:kMDItemFinderComment`, and `org.example.plain169` (a
custom name with no sync flag). The header documents the key
(NSFileProviderItem.h, `extendedAttributes`).

Script: `exp169.sh <tag>` (scratchpad, not committed). It sets four names:
WhereFroms, FinderComment, `org.example.plain169`, and
`org.example.sync169#S` as the control. Three paths:

- **A1:** set in the mount after the create.
- **A2:** `cp -p` into the mount of a file that already has them.
- **B:** in a CLI snapshot of the fixture source, then the file is looked
  at in the mount, dataless and after materializing.

A1 and A2 are checked by `kopia restore` from the next snapshot. B is
checked with `xattr -l`.

| name | A: mount→repo, main (24322756) | A: mount→repo, with key | B: repo→mount, main | B: repo→mount, with key |
|---|---|---|---|---|
| `kMDItemWhereFroms` | lost | **stored** | not on disk | **on disk** |
| `kMDItemFinderComment` | lost | **stored** | not on disk | **on disk** |
| `org.example.plain169` | lost | **stored** | not on disk | not on disk (*) |
| `org.example.sync169#S` | stored | stored | on disk | on disk |

A1 and A2 agree in every case. The log shows the same calls in both
runs: `createItem`, then `modifyItem fields=512` for A1, and a
`createItem` for A2. With the key, those same calls carry the declared
names.

(*) We don't report `plain169`: `Item.extendedAttributes` filters with
`fileProviderSyncs`, which is libSystem's rule and doesn't know about the
key. Main shows that fileproviderd writes to disk only names it considers
syncable. Main reported WhereFroms from `item(for:)`, yet it wasn't on
disk. That settles the Task's open guest check.

**What this means for 169:**

- With the key, fileproviderd sends WhereFroms and FinderComment. Their
  absence from a modify is then a real deletion, so `mergedXattrs`'s rule
  becomes correct for them, and the data loss goes away.
- They also become fully two-way, like tags. A "Where from" set in the
  mount is now stored, and one from a snapshot shows in the mount.
- Proposed fix, replacing the Task's NO_EXPORT rule:
  1. Ship the key with WhereFroms and FinderComment.
  2. Make `fileProviderSyncs` true for a name on that list, read from the
     bundle's Info.plist so there's one list. Otherwise keep the current
     rule, minus NO_EXPORT names not on the list, so any other NO_EXPORT
     name is kept rather than erased.
  3. Mirror the rule in fpcheck's xattr digest.
  4. Update design.md Q5 Limits.
- Open: whether to list more names (any `com.apple.metadata:*` that Finder
  or Spotlight writes and that we want in snapshots). Each listed name
  counts toward fileproviderd's ~32 KiB per-item syncable cap (header).

This seems reasoanble.
## Result (2026-11-11)

Fixed on branch `fix-166-169` (5dcd691c), as in Task:

- The Info.plist key lists WhereFroms and FinderComment.
- `Item.additionalSyncableXattrs` and `fileProviderSyncs` count a listed
  name as synced, and any other NO_EXPORT name as not synced.
- fpaudit's copy is `cmd/fpaudit/disk.go`; the Task's "fpcheck digest" was
  a misnaming, since fpcheck's digest covers every xattr.
- `TestAdditionalSyncableMatchesInfoPlist` keeps the three lists equal.
- design.md Q5 is updated, and fp120's `xattr.txt` limit is removed.

The test uses a constant, not the bundle's Info.plist at run time: unit
tests run under xctest, where `Bundle.main` isn't the Provider.

Tests and gate:

- Red/green: `testNoExportNameIsKeptUnlessListed`. Three assertions failed
  before the fix.
- The §10 gate passes: ext 214/1/0, app 91/0.
- fp120: 326 agree, 4 known-limit, 0 MISMATCH. `xattr.txt` now agrees, so
  WhereFroms round-trips.
