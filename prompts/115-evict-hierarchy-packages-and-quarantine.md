---
id: 115
title: "EvictHierarchy skips packages, .git/objects files are never eviction candidates, and materialized package files gain com.apple.quarantine"
status: in-progress
priority: medium
type: bug
created: 2026-10-30
updated: 2026-10-31
tags: [eviction, package, quarantine, xattr, hardlink, git]
---

## Update 2026-10-31: rebased onto main after 112

- Rebased onto main (79f93252 + 7f69ccfe), as e4e8806e, ccc45cc8 and
  666326e7. Problem 1's commit applied cleanly.
- Problem 3, adjusted for 112. Since 112, restore writes an item's stored
  xattrs, and its `setxattr` overwrites the sandbox's tag. So after a
  restore, a quarantine the item really had carries the downloading app as
  its agent, and the rest carry the Provider's
  (`0086;…;Provider;`). `stripSandboxQuarantine(root, agent)` now removes
  only a quarantine whose agent is this process (`sandboxQuarantineAgent`,
  the executable's name). It runs after 112's removal of the package mark
  from `destDir`. The test adds a `…;Safari;…` quarantine that must stay.
  `go.mod` keeps main's direct `golang.org/x/sys v0.49.0`.
- Problem 2 (hard-linked `.git/objects` never stored) moved to
  prompts/116. The 2026-10-31 control clone with `--no-hardlinks` was
  stored completely.
- Still pending: `make test-swift`, deploy, and the live re-check: a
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

### Problem 2: not an eviction bug; the files never reached the store

The eviction walk is correct for what is in the store. The 164 files were
never in the store at all:
- Snapshot `k82cb2880c555846424e541af862e7e8b` (source `/a`, 14:51:36,
  the one taken about 40 s after the clone) has
  `making/_drafts/supragenius-hybrid-74c/.git/objects/` with 116
  subdirectories, all of them empty, `pack/` included. Everything else in
  the clone is there.
- That snapshot added exactly 68 files over the previous one
  (4806552 → 4806620). 68 is the `evicted+failed` count: 59 plain files
  plus 9 inside packages.
- fileproviderd's log for 14:49:30–14:51:30 shows `create-item` for
  `objects/` and for its subdirectories (`pack`, `info`, `61`, ...), but no
  create for any file under them. It logs no error or skip for them either.

Likely cause (inferred, not confirmed): the clone's origin is
`/Users/rjkroege/Library/CloudStorage/KopiaBrowser-making/gitz/supragenius_hybrid`,
a bare repo on the same mount. A local `git clone` hard-links
`objects/*` from the source when it can. A new hard link to an inode
fileproviderd already tracks (the source's object file) is not a new
item to fileproviderd, so it never sends a `createItem`. The missing set is
exactly the set git hard-links (every file under `objects/`), and their
mtimes are the source's (2010-11-18). The reference clone in `/tmp` has
link count 1 (a different filesystem, so git copied). The mount was gone
when this was checked (the domain had been removed), so the link count
of the clone's files on the mount could not be checked.

This is a data gap, not an eviction gap: the clone on the mount looks
complete, but its object database is not in the repository. A restore of
that snapshot gives a broken git repository. It needs its own issue (see
Notes). No code change in 115.

### Problem 3

Root cause: the sandbox tags every file the Provider creates.
`Repo.Materialize` writes through kopia's `FilesystemOutput` inside the
sandbox, so every restored file and directory gets the tag. The
prefetch-cache path hands fileproviderd a clone of a cache file, which
evidently does not get it.

Change (`gokopiafp/materialize.go`): after `restore.Entry`,
`Materialize` calls `stripSandboxQuarantine(destDir)`. It walks destDir
with `filepath.WalkDir` (does not follow symlinks) and removes
`com.apple.quarantine` with `unix.Lremovexattr`. An absent attribute is
fine. A read-only file or directory (git writes objects 0444) refuses the
removal with EACCES, so the helper adds owner-write for the removal and
puts the mode back. Checked by hand first: `xattr -d` on a 0444 file
fails with EACCES. A failure fails the materialize, and fileproviderd
retries.

The strip is unconditional for now. Its comment says that once 112 makes
stored xattrs authoritative, it must keep a quarantine the item really
had, and only remove the one the sandbox added.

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
  file in a 0555 directory, and a symlink pointing outside the tree. After
  the strip none has the tag, the symlink's target outside the tree keeps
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
- [x] The `.git/objects` gap is explained. Cause: never in the store, not
  an eviction bug.
- [ ] `make test-swift` passes (only the known 114 failure).
- [ ] Deployed, then a live re-check: whole-clone Remove Download evicts
  the 3 `.nib` packages too (log `evicted=` counts 59 files + 3 packages =
  62 for a fresh copy of that clone, no package members), and re-reading a
  `.nib` gives files without `com.apple.quarantine`.

## Notes

- Pending: `make test-swift` (not run: a live Provider was serving
  `making`), the deploy, and the live re-check above.
- New issue needed (user decision): files that git hard-links during a
  local clone within the same mount never reach the store or the
  repository. Reproduce on a disposable domain: clone a repo that lives on
  the mount into the mount, compare `stat -f %l` on the new object files,
  and see whether fileproviderd sends any `createItem`. Possible fixes
  live on our side only if fileproviderd tells us something. If it doesn't,
  this may be a documented FileProvider limit, and the answer is to warn
  (or to clone with `--no-hardlinks`).
- Follow-up to consider: `Item.isUploaded` for a package is
  `!root.Dirty`. After an edit inside a snapshotted package the root
  record is clean while files under it are dirty, so the OS-level eviction
  guard (EvictionSafetyTests.swift) and the upload badge see the package as
  uploaded. `opHierarchyEvictable` now checks the subtree, so the custom
  action is safe, but Finder's own Remove Download relies on isUploaded.
  Re-materializing reads the overlay (store + base), so no data is lost
  either way.
