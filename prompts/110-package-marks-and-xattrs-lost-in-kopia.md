---
id: 110
title: "Package marks and extended attributes are not preserved in kopia"
status: done
priority: medium
type: bug
created: 2026-10-15
updated: 2026-10-31
tags: [package, xattr, fileprovider, kopia, snapshot, fidelity]
---

> **Done 2026-10-31 by prompts/112** (live check on `making`, release
> 43ccc667). After an unmount and remount, a fresh store faulted the `.nib`s
> in as packages again: `fetchContents` went through `package.materialize`
> (`bytes=0`) and the contents and a custom xattr came back. The mark is the
> private xattr `org.liqui.kopiabrowser.packageType` on the package
> directory, and `Store.Register`/`Graft` read it. Package xattrs
> (FinderInfo, xattrs on the files inside) are stored and restored. Limits:
> design.md Q5.

> **Folded into prompts/112 (2026-10-29).** The fix is planned and tracked
> there (branch `112-adopt-kopia-fork-with-xattrs`); the findings and notes
> below still apply. Close this file when 112 is done.

## Goal

A directory that was created as a package (a `.nib`, `.rtfd`, `.app`, …)
should still be served to fileproviderd as that package after the domain is
remounted, on another machine, or after the store is rebuilt from the
snapshot. Extended attributes (xattrs) written into a mounted domain should be
stored in kopia and restored when the item is downloaded.

## Context: how package marks work today

Background is in prompts/074 (fixed on branch
`074-package-create-stores-contents`, commits 03cd53a8 and 64e62ff5).

- fileproviderd decides which directories are packages, not us. When it
  decides a bundle is a package it sends ONE `createItem` (or `modifyItem`)
  for the bundle with a contents URL that is a directory, and never creates,
  enumerates or fetches the bundle's children on their own.
- The extension recognises this by the request's shape (a directory that
  arrives with contents), not by name. The name is not a reliable signal: in
  the same `git clone`, the `.nib`s arrived as packages but `Blot.xcodeproj`
  arrived as a plain directory, although
  `UTType(filenameExtension:conformingTo: .directory)` calls both packages
  (`com.apple.interfacebuilder.document`, `com.apple.xcode.project`).
- The Go side stores the bundle as an ordinary directory tree, so snapshots
  stay browsable kopia directories, and marks the package's top-level record
  with `store.Record.PackageType` (the UTType identifier). That mark drives
  everything else: the item reports the package type instead of `.folder`,
  gets file capabilities, is evictable, is fetched whole through
  `package.materialize`, and hides its children from the change feed.

## The problem

**The mark lives only in the local bbolt store.** A kopia snapshot records
plain directories; it has no field for "this directory is a package". So the
mark is lost whenever the store is rebuilt from the snapshot:

- Unmounting deletes the domain and its state directory. Mounting again
  creates a new domain with a new, empty store, filled from the snapshot.
- Mounting the same source on another machine, or a second mount of it.
- Any future store rebuild or repair.

Seen live, 2026-10-15: after an unmount and remount of `making` (new domain,
state directory `4B0DBBE9…`), the new store had no `packageType` on any
record. The three `.nib`s in `_drafts/supragenius-hybrid-74b/English.lproj`
came back as plain `dir` items, each with three dataless children at the
right sizes. Reading still works (fileproviderd fetches each child on its
own), but:

1. **Edits are untested and may fail.** fileproviderd treats a `.nib` it
   writes itself as a package. If an app saves into one of these `.nib`s,
   fileproviderd may send a package-shaped `modifyItem` for an item we call a
   folder — or reject our `.folder` answer with `itemKindMismatch`, the
   prompts/074 failure in the other direction. Needs a live test.
2. **Behaviour depends on history.** The same snapshot is served as packages
   on the machine that created them (until it remounts) and as folders
   everywhere else.

## Extended attributes are lost too

kopia does not store xattrs at all: the vendored fork (`kopia/`) has no xattr
support in `snapshot` or `fs`, and design.md Q5 chose deliberately not to
mirror them. Anything written into a mounted domain loses its xattrs at the
next snapshot: Finder tags and comments, quarantine flags,
`com.apple.ResourceFork`, and any app-specific attributes. These do not come
back on download.

This matters here too: an xattr is one way to persist a package mark, but
only if kopia can store xattrs in the first place.

## Possible approaches (not decided)

- **Infer from the name**, on the Swift side, for a directory with no mark:
  `UTType(filenameExtension:conformingTo: .directory)?.conforms(to: .package)`.
  Cheap and needs no format change, but it disagrees with fileproviderd for
  `.xcodeproj` (see Context), so it could introduce the mismatch it is meant
  to prevent. Needs a test of which types fileproviderd treats as packages,
  and whether it follows our `contentType` for downloaded items.
- **Store the mark in the snapshot**, e.g. a small sidecar file inside the
  package or a kopia manifest label listing package paths. A sidecar is
  visible to users and other tools; a label survives only for whole
  snapshots.
- **Add xattr support to kopia** (snapshot + restore) and keep the mark as
  an xattr on the directory. Fixes both problems at once, but changes the
  vendored kopia and the repository format, which upstream kopia may not
  read.

## Acceptance criteria

1. After unmount and remount, a `.nib` created through the mount is served
   as a package again (`pkg` in the fileproviderd log, not `dir`).
2. Editing a `.nib` from a fresh mount (e.g. in Interface Builder or with
   `cp` into it) succeeds without `itemKindMismatch`, and the edit is in the
   next snapshot.
3. An xattr set on a file in the mount (e.g. a Finder tag) is in the
   snapshot and is restored when the file is downloaded again — or the
   decision not to support xattrs is recorded with its consequences.

## References

- prompts/074 — package support and the live findings.
- prompts/design.md Q5 — the earlier decision not to mirror xattrs.
- `gokopiafp/session/package.go`, `gokopiafp/store/store.go`
  (`Record.PackageType`, `MarkPackage`), `app/KopiaExtension/Item.swift`
  (`isPackage`).
