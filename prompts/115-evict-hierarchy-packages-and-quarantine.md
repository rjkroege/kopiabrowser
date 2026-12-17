---
id: 115
title: "EvictHierarchy skips packages (plus: .git/objects never stored, moved to 116; package quarantine, moved to 118)"
status: done
priority: medium
type: bug
created: 2026-10-30
updated: 2026-10-31
tags: [eviction, package, quarantine, xattr, hardlink, git]
---

## Update 2026-10-31: live check; quarantine strip removed

- **Problem 1 verified live** (release 05191be8, domain `making`). The
  user ran Evict Downloaded Files on the whole
  `_drafts/supragenius-hybrid-74d` (item i40) at 11:37:39:
  `EvictHierarchy done: evicted=227 skippedDirty=0 failed=0`. All four
  `.nib` packages became dataless as one item each (`ls -lO`:
  `compressed,dataless` on the package directory); the files inside were
  not listed separately. Re-reading `MainMenu.nib` ran
  `package.materialize` (`fetchContents done item=i82 bytes=0`).
- **Problem 3's strip removed** (reverted 509889c5 and 05191be8). Live:
  - Release 8abf9768: `Lremovexattr` on the restore root failed with EPERM,
    which failed every package fetch (`fetchContents failed item=i73…i76`).
  - Release 05191be8, EPERM tolerated: the re-read `MainMenu.nib` files
    still had `0086;6ae5548c;Provider;`, and the strip logged nothing, so
    it found no tag to remove when it ran.
  - The approach is out. Problem 3 is now prompts/118: build package files
    the way plain-file fetches are built (clone from the cache), which
    don't get the tag.
- **Resolved 2026-10-31 12:13 (build with prompts/119):** Finder's
  Remove Download is offered on the downloaded clone and works, and one
  Download marks the whole clone downloaded. The `.metadata_never_index`
  loop (prompts/119) was the likely cause of both problems below.
  Merged to main 2026-10-31.
- **Was open: Finder's own Remove Download was not offered** on the downloaded
  clone (the user had to use Evict Downloaded Files). Historically that
  has meant something in the folder can't be evicted. Not diagnosed:
  download the clone again, try Finder's Remove Download on its
  subfolders to narrow it down, and check fileproviderd's log for a
  non-evictable reason. Candidates: a plain directory's `contentPolicy` is
  `.inherited`; the `i67/.metadata_never_index` `modifyItem` loop seen
  11:29:50–11:31:14 (414 calls, `fields=128`).

## Update 2026-10-31: rebased onto main after 112

- Rebased onto main (d413fd4e + 8c869e24), as 89027a0d, 509889c5 and
  293a139f. Problem 1's commit applied cleanly.
- Problem 3, adjusted for 112. Since 112, restore writes an item's stored
  xattrs, and its `setxattr` overwrites the sandbox's tag. So after a
  restore, a quarantine that the item really had names the downloading app
  as its agent. Every other restored file has one that names the Provider
  (`0086;…;Provider;`). `stripSandboxQuarantine(root, agent)` now removes
  only a quarantine whose agent is this process (`sandboxQuarantineAgent`,
  the executable's name). It runs after 112's removal of the package mark
  from `destDir`. The test adds a `…;Safari;…` quarantine that must stay.
  `go.mod` keeps main's direct `golang.org/x/sys v0.49.0`.
- Problem 2 is a separate bug, not part of 115: the hard-linked
  `.git/objects` files never reached the store. It is prompts/116.

- `make test-swift`: only the known 114 failure. Still pending: deploy, and the live re-check: a
  whole-clone Remove Download evicts the `.nib` packages as one item each,
  and a re-read `.nib` has no `com.apple.quarantine`.

## Goal

Make the EvictHierarchy custom action ("Evict Downloaded Files") evict
packages, explain why `.git/objects` files were never candidates, and stop
materialized package files from coming back quarantined.

## Context

All three problems come from the 2026-10-30 live check on domain `making`,
recorded in prompts/074 ("Live check, 2026-10-30"). The user cloned
supragenius-hybrid into `_drafts/supragenius-hybrid-74c` (item `i179`) and
ran Remove Download on the whole clone, then on each `.nib`.

Cross-references:
- prompts/076: EvictHierarchy, `opHierarchyEvictable` in
  `gokopiafp/session/ops.go`, the Swift driver in
  `app/KopiaExtension/Extension.swift` (`performAction`, case
  `org.liqui.kopiabrowser.action.EvictHierarchy`).
- prompts/074: packages. `Record.PackageType`, `gokopiafp/session/package.go`,
  `Repo.Materialize` in `gokopiafp/materialize.go`.
- prompts/112: the kopia fork that stores xattrs. It will make stored
  xattrs authoritative.

### Problem 1: EvictHierarchy is not package-aware

Live: the whole-clone action reported `evicted=68`. That was 59 plain
files plus the 9 files inside three `.nib` packages. fileproviderd does
not know items inside a package, so `evictItem` on them "succeeded" and did
nothing. The packages themselves were never candidates, because
`opHierarchyEvictable` listed only type "f" records and walked into every
directory. The packages stayed materialized.

### Problem 2: 164 `.git/objects/*` files were never candidates

Same run: `evicted+failed=68` with `skippedDirty=0`. None of the 164 files
under `.git/objects` (loose objects plus the pack's `.idx`/`.pack`) were
listed in either bucket.

They were almost certainly hard links. A local `git clone` hard-links
`objects/*`, the missing set is exactly those files, and a `--no-hardlinks`
clone of the same repository was stored completely. The link counts on the
mount were not measured; prompts/116 does that.

### Problem 3: materialized package files gain `com.apple.quarantine`

Remove Download on each `.nib`, then reading it, ran `package.materialize`
live for the first time. Every file it wrote came back with
`com.apple.quarantine` = `0086;6ae432df;Provider;`. The sandbox tags files
the sandboxed Provider creates. Plain files fetched through the
prefetch-cache clone path did not gain it. Harmless for a `.nib`, but a
materialized `.app` package would be quarantined by Gatekeeper.

## Task

1. Make `opHierarchyEvictable` treat a package root as one item.
2. Find why the `.git/objects` files were never candidates. Fix it if it is
   an eviction bug.
3. Strip the sandbox's quarantine after a materialize.

## Root causes and changes

### Problem 1

Root cause: `opHierarchyEvictable` (`session/ops.go`) classified only
`Type == "f"` and descended into every `Type == "d"`, packages included.

Change (`session/ops.go`, `opHierarchyEvictable`):
- A directory with `PackageType != ""` is classified like a file: a
  candidate, or `skippedDirty` if anything under it is dirty. The walk never
  descends into it.
- Called on a package, the result is that package. Called on an item
  inside a package (fileproviderd should never do this, since it doesn't
  know those items), the target is redirected to the package root
  (`packageRootOf`).
- New `store.(*Store).SubtreeDirty` (`store/store.go`): is the item, or
  any live record under it, Dirty. One lock for the whole walk.
  `subtreeHasDirtyContent` in `rebase.go` now delegates to it, so there is
  one implementation.

Swift side, read but not changed: `Item.contentPolicy` is already
`.downloadLazily` for a package, and the EvictHierarchy handler passes each
candidate ID to `evictItem` as-is, so a package ID works. Live, Remove
Download on a single `.nib` already evicted it. The prefetch-cache cleanup
after eviction gets package IDs too. Those are never in that cache, so the
call does nothing.

### Problem 2: not addressed here

Not an eviction bug. The eviction walk is correct for what is in the store,
and the 164 files were never in the store: snapshot
`k82cb2880c555846424e541af862e7e8b` has the clone's `.git/objects/`
subdirectories, all empty, and fileproviderd sent no `createItem` for any
file in them. The cause is the hard links (Problem 2 above), which is
prompts/116. No code change in 115.

### Problem 3

Root cause: the sandbox tags every file the Provider creates.
`Repo.Materialize` writes through kopia's `FilesystemOutput` inside the
sandbox, so every restored file and directory gets the tag. The
prefetch-cache path hands fileproviderd a clone of a cache file, which
evidently does not get it.

Change (`gokopiafp/materialize.go`): after `restore.Entry`, and after
112's removal of the package mark from `destDir`, `Materialize` calls
`stripSandboxQuarantine(destDir, sandboxQuarantineAgent())`. It walks destDir
with `filepath.WalkDir` (does not follow symlinks) and removes
`com.apple.quarantine` with `unix.Lremovexattr` where the quarantine's
agent field is this process's executable name (`Provider`). A quarantine
with another agent was stored with the item and restored by 112, so it
stays. An absent attribute is fine. A read-only file or directory (git writes objects 0444) refuses the
removal with EACCES, so the helper adds owner-write for the removal and
puts the mode back. Checked by hand first: `xattr -d` on a 0444 file
fails with EACCES. A failure fails the materialize, and fileproviderd
retries.

`golang.org/x/sys` moved from an indirect to a direct requirement in
`go.mod`. Same version, no `go.sum` change.

## Tests

- `session/hierarchy_evict_test.go`:
  - `TestHierarchyEvictablePackageIsOneItem`: a clone-like tree (plain
    file, plus a package in a subdirectory), snapshotted. Candidates are
    exactly the plain file and the package root. Nothing inside the package
    is listed. The action on the package, or on any item inside it, gives
    `[package]`.
  - `TestHierarchyEvictableDirtyPackageSkipped`: a new package goes in
    `skippedDirty` as one item. After a snapshot and an `item.modify` (root
    record clean, a file inside dirty) it still goes in `skippedDirty`.
  - Both fail on main's `opHierarchyEvictable` and pass with the fix.
- `materialize_quarantine_test.go`, `TestStripSandboxQuarantine`: tags set
  by hand with `Lsetxattr` on the root, directories, a plain file, a 0444
  file in a 0555 directory, and a symlink pointing outside the tree, plus
  one file with a `…;Safari;…` quarantine. After the strip only the Safari
  one keeps its tag, the symlink's target outside the tree keeps
  its tag (not followed), and the 0444/0555 modes are restored. The sandbox
  itself can't be reproduced in a Go test.

Results on this branch: `go build ./... && go vet ./...` clean;
`go test -count=1 ./...` all `ok` (session 64.951s);
`go test -race -count=1 ./session/`: `ok` (267.916s). Fixture
`/tmp/kopiabrowser-testrepo` used as found, not rebuilt.

## Acceptance criteria

- [x] A package under the target is one candidate (or one skippedDirty),
  and nothing inside a package is listed. Go tests pass.
- [x] Materialized files carry no `com.apple.quarantine`, symlinks are not
  followed, read-only modes survive. Go test passes.
- [x] The `.git/objects` gap is explained: never in the store, not an
  eviction bug. Moved to prompts/116.
- [x] `make test-swift` passes (only the known 114 failure): 151 tests,
  1 failure (`testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`), 2026-10-31.
- [ ] Deployed, then a live re-check: whole-clone Remove Download evicts
  the 3 `.nib` packages too (log `evicted=` counts 59 files + 3 packages =
  62 for a fresh copy of that clone, no package members), and re-reading a
  `.nib` gives files without `com.apple.quarantine`.

## Notes

- Pending: the deploy and the live re-check above.
- Follow-up to consider: `Item.isUploaded` for a package is
  `!root.Dirty`. After an edit inside a snapshotted package the root
  record is clean while files under it are dirty, so the OS-level eviction
  guard (EvictionSafetyTests.swift) and the upload badge see the package as
  uploaded. `opHierarchyEvictable` now checks the subtree, so the custom
  action is safe, but Finder's own Remove Download relies on isUploaded.
  Re-materializing reads the overlay (store + base), so no data is lost
  either way.
