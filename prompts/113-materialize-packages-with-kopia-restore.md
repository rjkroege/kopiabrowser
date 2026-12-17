---
id: 113
title: "Materialize a package with kopia's restore (FilesystemOutput) instead of our own tree walk, so xattrs, flags and times come back for free"
status: done
priority: medium
type: refactor
created: 2026-10-30
updated: 2026-11-03
tags: [package, kopia, fork, restore, xattr, fetch-contents, part-of-112]
---

## Finished 2026-11-02: flags and birth time captured on import

**The gap.** Restore writes whatever the snapshot holds, but a package made
through the mount never stored its BSD flags or birth time: `importTree` read
only xattrs, and `EffectiveAttributes` took flags and birth time from the
Base alone. Seen live on `debugexercise` (release 6fc8df28): `Gap113.nib`
copied in with `info.nib` `hidden` and `classes.nib` born 2020. The
snapshot (`4e5ec2d2…`) kept the xattr on `classes.nib`, but neither the flag
nor the birth time. The user chose to capture them.

**The fix.**
- `store.Record` gains `BSDFlags` and `BirthTime` (Unix ns, JSON, omitempty,
  so old stores load). `Store.SetDiskAttributes` sets them on a record
  without a Base. `CommitSnapshot` clears them once folded into the new
  Base, like `Xattrs`.
- `EffectiveAttributes` (overlay.go) uses them over the Base's when set.
- `session/package.go`: `bundleAttributes` reads xattrs, flags and birth time
  through kopia's localfs. `importDiskAttributes` stores flags and birth time
  for each new record: every imported file, and the package root when it is
  created. A re-imported root keeps its Base's.
- Restore treats a flag or birth time it can't set as a warning, so a flag
  the sandbox can't set (`SF_*`) doesn't fail a fetch.

**Tests.** `TestPackageFlagsAndBirthTimeSurviveSnapshotAndRemount`: `hidden`
on `info.nib` and an old birth time (with a later mtime) on `classes.nib`
reach the snapshot, then come back when the package is materialized, both
in the same session and after a remount. Against the unfixed code, all
six checks fail. Symlinks inside a package were already covered:
`writeBundle` makes one, and every materialize test compares it.

**Live, 2026-11-03** (release 9ab0b801, `debugexercise` r/w): `Gap113b.nib`
copied in with `info.nib` `hidden` and `classes.nib` born 2020 (mtime 2022).
The snapshot (manifest `360d560b…`) stores `flags: 32768` (UF_HIDDEN) on
`info.nib` and `btime 2020-01-02T08:04:00Z` on `classes.nib`.
`FileManager.evictUbiquitousItem` evicted it; the next read ran
`fetchContents item=i5 bytes=0` (package.materialize), and the files came
back `hidden` and born 2020, with the 2022 mtime. Materialized files still
carry `com.apple.quarantine`: that's prompts/118.

**Other acceptance items.**
- "Freezes only dirty content under that package" holds by design.
  `OverlayEntry` freezes nothing and needs no staging dir; a local edit that
  races a fetch can fail it, and fileproviderd retries.
- A Finder tag is the xattr `com.apple.metadata:_kMDItemUserTags`, so the
  xattr tests cover it.
- Quarantine on materialized files: prompts/115 and 118.

## Progress 2026-10-30: Tasks 1–3 and 5 are done on the 074 branch

At the user's request, the materialize work moved onto
`074-package-create-stores-contents`, which uses the vendored kopia. That
copy already has `restore.Entry` and `FilesystemOutput`.
- `gokopiafp/materialize.go`: `Repo.Materialize` builds
  `OverlayEntry(rep, st, id)` and restores it with `SkipOwners: true` and
  `RestoreDirEntryAtDepth: math.MaxInt32`. At 0, everything below the top
  level becomes a kopia shallow placeholder; a test confirmed this fails.
- `OverlayEntry` (overlay.go) replaces the planned `BuildOverlayAt`. It
  shares the O(delta) dirty marking with `BuildOverlay` (`markModified`)
  but freezes nothing, so no staging dir is needed. A local edit racing a
  fetch can fail the fetch, and fileproviderd retries.
- `materializeTree` and `materializeFile` are deleted.
- Test `TestPackageMaterializeMergesSnapshotAndLocalEdits` covers a modify
  after a snapshot (tombstoned base children plus dirty ones), a `0755`
  mode and an mtime.

**Done on the 112 branch (f46edf66, after the rebase onto main):** the
fork's restore writes xattrs, flags and birth time by default, through the
overlay's `ExtendedAttributes`. Task 4 is done: `Repo.Materialize` removes
`org.liqui.kopiabrowser.packageType` from `destDir` after the restore. The
mark sits only on the package root; private xattrs are never imported from a
bundle. Task 5's xattr parts: `TestPackageXattrsAndMarkSurviveSnapshotAndRemount`.
Only Task 6 (live) is left, in 112 Task 9.

**Left for 112 (as of the morning of 2026-10-30):** after 112 is rebased onto 074, the fork's restore writes
xattrs, flags and birth time with no further code. Task 4 (keep
`org.liqui.kopiabrowser.packageType` off the disk) and the xattr parts of
Task 5's test remain. Task 6 (live) is part of 112 Task 9.

## Goal

`package.materialize` writes a package's tree with code we own
(`materializeTree` / `materializeFile` in `gokopiafp/session/package.go`).
It writes files, directories, symlinks, modes and mtimes, but no xattrs, BSD
flags or birth times. 112 Task 7 needs all of those written back. The fork's
restore already writes them, in the right order. Make `package.materialize`
hand the package's subtree, as a kopia `fs.Entry`, to `restore.Entry` with a
`restore.FilesystemOutput` aimed at the destination fileproviderd gives us,
and delete our own walk.

This is **part of 112**. It is the write-back mechanism for 112 Task 7 (the
third option listed there), and it replaces the "x/sys/unix in gokopiafp" and
"export the fork's helpers" options if it works. It needs no kopia change.

## Context

- Came from the user's review of 074 (2026-10-30): a package materialize is
  "fetch whole directory", and package support should reuse the existing
  read/write paths rather than repeat them. 074's refactor (7f9d1859) got
  package.go down to one copy of each per-item step: `createEntry`,
  `registerBaseChildren`, `readContent`. The recursion and the attribute
  writing are still ours. kopia has both.
- What the fork gives us
  (`github.com/rjkroege/kopia@41c60ef2a82e`, `snapshot/restore/`):
  - `restore.Entry(ctx, rep, output, rootEntry fs.Entry, options)`.
  - `FilesystemOutput{TargetPath, SkipOwners, OverwriteDirectories,
    WriteFilesAtomically, WriteSparseFiles, ...}`.
  - `setAttributes` (local_fs_output.go) does, per entry: chown, xattrs
    (`restoreXattrs`, before and after chmod), chmod, ACL, birth time, mtime
    last, then BSD flags. That is the order 112 Task 7 asks for.
    Darwin-specific code is in `local_fs_output_attrs_darwin.go`.
- What we would hand it: the package as an `fs.Entry`.
  - **Clean package** (no modified record under it): `rec.Base` →
    `snapshotfs.EntryFromDirEntry(rep, de)`. That is pure kopia.
  - **Dirty package**: an overlay node. `gokopiafp.BuildOverlay` (overlay.go)
    builds an overlay for the **whole store**. Its cost is O(delta), not
    O(tree): it walks `ModifiedRecords()` and hard-links every dirty file
    into a staging dir. That is a snapshot's freeze, and materialize should
    not pay for dirty files outside the package. Build a node rooted at the
    package that marks and freezes only records under it.
  - 112 Task 3 makes overlay nodes implement `ExtendedAttributes`
    (clean = `Base.Attributes`, dirty = the store's). restore reads
    attributes through that.

## Task

1. **Prototype first, throwaway** (does `restore.Entry` + `FilesystemOutput`
   work inside the extension, into fileproviderd's temporary directory?).
   On a test repo fixture with a `.nib` that has xattrs, call `restore.Entry`
   on the clean package's `snapshotfs` entry, with `SkipOwners: true` (the
   sandboxed extension cannot chown). Check the result with `xattr -l`,
   `ls -lO` (flags) and `stat -f %SB` (birth time). Record what fails, if
   anything (sandbox, a destination that already exists, symlinks inside
   the package).
2. **Subtree overlay.** Add a way to get an `fs.Directory` rooted at any
   directory record (e.g. `BuildOverlayAt(rep, st, id)`) that marks dirty
   ancestors and freezes content only for modified records under `id`. The
   existing `BuildOverlay` becomes `BuildOverlayAt(rep, st, store.RootID)`.
   Remove the staging dir after the restore.
3. **Switch `package.materialize`.** `opPackageMaterialize` builds the
   subtree entry and restores it to `destPath`. Delete `materializeTree` and
   `materializeFile`. The response (`item`) and the Swift side stay as they
   are.
4. **Private xattr.** 112 Task 7 stores the package mark as
   `org.liqui.kopiabrowser.packageType` on the package directory. restore
   must not write it to disk. Filter it in the overlay's
   `ExtendedAttributes` for this view, or with the fork's restore options if
   one fits. Do not change the fork without asking.
5. **Tests** (in `gokopiafp/session/package_test.go`): a package with
   (a) a file xattr, (b) a Finder tag on the root, (c) a `0755` file,
   (d) a symlink, (e) a dirty child, (f) a deleted (tombstoned) child.
   Materialize, then check bytes, modes, xattrs and mtimes. Check that the
   private xattr is absent. Run with `-count=1` (the fixture is outside the
   module).
6. Live check: this is part of 112 Task 9's `.nib` round trip (evict,
   re-open, compare `xattr -l` against the original clone).

## Acceptance criteria

- `package.materialize` writes a package's xattrs, BSD flags, birth time,
  mode and mtime, using kopia's restore rather than our own walk.
- `materializeTree` and `materializeFile` are gone.
- Materializing a package freezes only dirty content under that package.
- `org.liqui.kopiabrowser.packageType` never reaches the disk.
- `go test -count=1 ./...` and `make test-swift` pass.

## Notes

- The import side has the same shape. `importTree` could walk
  `localfs.Directory(srcDir)` (whose entries carry `ExtendedAttributes`)
  instead of `os.ReadDir`. That is 112 Task 7's first bullet. It still ends
  in `createEntry` per entry, so the gain is smaller. Decide while doing
  Task 7.
- Keep package file bytes off the prefetch cache: it holds 64 files
  (`prefetch.DefaultMaxFiles`), and a large package would push out
  everything else. restore reads straight from the repository, so this
  holds by default.
