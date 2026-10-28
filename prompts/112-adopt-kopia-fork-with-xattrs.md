---
id: 112
title: "Use the rjkroege/kopia fork as a module, drop the vendored kopia/, and round-trip extended metadata (xattrs, flags) through the mount"
status: backlog
priority: high
type: feature
created: 2026-10-28
updated: 2026-10-28
tags: [kopia, fork, xattr, finder-tags, package, eviction, fidelity, build]
---

## Goal

1. Build against the single combined kopia fork as an ordinary Go module:
   `go mod edit -replace=github.com/kopia/kopia=github.com/rjkroege/kopia@main`.
   Remove the vendored copy in `kopia/` and the tooling that maintains it.
2. Use the fork's new extended-metadata support so that xattrs, BSD file
   flags and birth time written into a mount are stored in kopia and come
   back when an item is downloaded again. This is what a `.nib` (or any
   bundle) needs to round-trip through kopia, and what Finder tags need to
   stick.

## Context

**The fork.** `github.com/rjkroege/kopia` `main` (local clone
`~/tools/_builds/kopia`; its design is `prompts/011-bundles-and-xattrs.md`
in that repo, sections "Design" and "CLs"). It already contains what the
vendored copy carried (Storj, `cdnread`, `repo.OpenWithLocalConfig` from
b19700a1), plus:
- `fs.ExtendedAttributes` (`fs/attrs.go`): `Xattrs map[string][]byte`,
  `BSDFlags`, `BirthTime`, `ACL`. Each xattr value is capped at 8 KiB
  (`fs.MaxXattrSize`); larger values are not captured, so a big resource
  fork is lost.
- `snapshot.DirEntry.Attributes *fs.ExtendedAttributes` (`json:"attrs"`,
  omitted when empty, so older readers ignore it and snapshots without
  metadata are byte-identical).
- **`fs.Entry` gains a method**:
  `ExtendedAttributes(ctx, fs.AttributeOptions) (*fs.ExtendedAttributes, error)`.
  Every type in `gokopiafp` that implements `fs.Entry` stops compiling until
  it implements this method.
- `localfs` reads xattrs, flags and birth time (no cgo, `x/sys/unix`);
  `restore` writes them back (`snapshot/restore/local_fs_output_attrs*.go`;
  the apply helpers are unexported).
- `ExtendedMetadataPolicy`. Upstream kopia defaults it off; **the fork
  defaults to capturing everything** (xattrs `all`, flags, birth time,
  ACLs). `gokopiafp/createsnapshot.go` takes its policy from
  `policy.TreeForSource`, so unless the repository's policy overrides it,
  snapshots from the extension capture everything.

**A trap in the uploader.** After it uploads an entry, *including* one that
short-circuits through `snapshot.HasDirEntryOrNil`, the fork calls
`addExtendedAttributes` (`snapshot/upload/upload.go`, around lines 875–985),
which **replaces** `de.Attributes` with whatever `entry.ExtendedAttributes`
returns. If the overlay nodes (`gokopiafp/overlay.go`: `cleanFile`,
`cleanDir`, `cleanSymlink`, `dirtyFile`, `dirtySymlink`, `overlayDir`,
`splicedDir`) just return `nil`, every snapshot the extension makes **erases
the attributes of every entry**, clean ones included. A clean node has to
return `Base.Attributes`.

**What the mount does today.** Nothing with xattrs: the Swift side never
reads or reports `extendedAttributes`, and design.md §7 Q9 declines
`tagData`. Every xattr written in the mount is gone after the next snapshot
(prompts/110, "Extended attributes are lost too").

Cross-references:
- design.md §2 and §3 (the kopia subtree and the `replace => ../kopia`
  directive), §5 Q5 (**the decision not to handle xattrs, which this
  reverses**), §5.2 "Packages", §7 Q9 (tagData declined), §10 Q12 (kopia
  changes land as separate CLs against the subtree), §11 preamble.
- runbook.md §3 (`tools/mkrepo.sh` builds the CLI from `kopia/`), §7.1
  (re-vendoring, which goes away).
- prompts/074: package support, `package.materialize`, live findings.
- prompts/110: package marks and xattrs lost. This issue should close its
  xattr half and give its package-mark half a mechanism (Task 6).
- prompts/111: POSIX permissions lost in the mount. Not fixed by the fork:
  kopia already had the modes; the loss is on the FileProvider side. Only
  in scope where it touches the same code (Task 5).
- Fork repo: `prompts/011-bundles-and-xattrs.md`.

**Depends on 074.** The package code (`gokopiafp/session/package.go`,
`Record.PackageType`, `package.materialize`) is only on branch
`074-package-create-stores-contents`, not on `main`. This branch starts from
`main` for the module switch (Tasks 1–3). Tasks 6 onward need 074 merged
first, then this branch rebased onto it.

## Task

1. **Switch the dependency.** In `gokopiafp/`:
   `go mod edit -replace=github.com/kopia/kopia=github.com/rjkroege/kopia@main`,
   then `go mod tidy`. Go resolves `@main` to a pseudo-version; write the
   fork commit it picked in Notes. (GOMODCACHE is already set in the
   environment; do not prepend it.) Check whether the fork's `go` directive
   or the dependency bumps (storj uplink, klauspost) raise anything in
   `gokopiafp/go.mod`.
2. **Remove the vendored copy and its tooling** (its own commit):
   - `git rm -r kopia/`.
   - `tools/vendor-kopia.sh`; the `vendor-kopia` target and the `kopia`
     part of `GO_SRCS` in the `Makefile`. `GO_SRCS` still has to catch a
     changed `go.mod`/`go.sum` so `make libkopiafp` rebuilds when the fork
     pin moves.
   - `tools/mkrepo.sh`: build the test CLI from the module instead of
     `kopia/` (e.g. `go build -o $TESTREPO/bin/kopia github.com/kopia/kopia`
     from inside `gokopiafp`, so the replace applies).
   - Release build: confirm `make release` still works with a module from
     the cache (`-trimpath`, `KFPTAGS=release` backends).
   - Docs: runbook §3 and §7.1 (replace re-vendoring with "move the pin:
     `go get github.com/kopia/kopia@main` under the replace, or re-run the
     `go mod edit`"), design.md §2/§3/§11 preamble/Q12 (kopia changes now land
     in the fork repo, not as subtree CLs).
3. **Make it compile, without losing attributes.** Implement
   `ExtendedAttributes` on every `fs.Entry` in `gokopiafp` (overlay.go and
   anything else `go build` reports):
   - clean nodes return `Base.Attributes` (the trap above);
   - dirty nodes return the attributes the store holds for the item
     (Task 4);
   - honour `opts` with `(*fs.ExtendedAttributes).Filtered(opts)`, so a
     policy that turns capture off still works.
   - Test: snapshot a tree whose base entries carry attributes, with one
     dirty sibling, and check that the clean entries keep their attributes
     in the new manifest. Run it once with the clean nodes returning `nil`
     to see the test fail.
4. **Store attributes for local edits.** `store.Record` gets the item's
   current extended attributes when they differ from `Base.Attributes`.
   Setting them makes the record Modified (an attribute-only change is a
   metadata change; the content is unchanged, so no new delta file is
   needed). `CommitSnapshot` folds them into the new `Base`. `item.create`
   and `item.modify` take an `xattrs` argument; `session.Item` returns the
   effective attributes. Decide the encoding on the FFI (base64 values in
   JSON, the same as kopia's).
5. **Swift: carry xattrs both ways.**
   - `FFIItem` gets the xattrs; `Item.extendedAttributes` returns them, and
     the metadata version (`itemVersion`) includes a hash of them, so a
     change made elsewhere reaches fileproviderd.
   - `createItem` and `modifyItem` forward `template.extendedAttributes`
     when the fields include `.extendedAttributes`.
   - Check live which xattrs fileproviderd actually syncs. It is selective
     (see the `xattr_flags` "syncable" notion), and Finder tags may arrive
     as the `com.apple.metadata:_kMDItemUserTags` xattr, as `tagData`, or
     both. Whatever arrives must be echoed back by `item(for:)`, or Finder
     drops it.
   - Same file: if this adds a `mode` to `FFIItem`, decide whether to also
     do prompts/111's `fileSystemFlags` here or leave it to 111.
6. **Packages (after 074 is merged).**
   - `importTree` (`session/package.go`) reads each entry's attributes from
     the bundle with `localfs` (`ExtendedAttributes`) and stores them, the
     package root included (its `com.apple.FinderInfo` carries the
     kHasBundle bit).
   - `package.materialize` writes them back onto the tree it builds:
     xattrs, flags, birth time, then mtime last (the order the fork's
     restore uses). Either export the fork's apply helpers (a fork CL) or
     use `restore.FilesystemOutput` to write the package. Prefer the fork
     CL if it stays small.
   - **Persist the package mark** (prompts/110, criterion 1): store
     `Record.PackageType` in the snapshot as a private xattr on the package
     directory (e.g. `org.liqui.kopiabrowser.packageType`). When a record is
     faulted in from a snapshot and has that xattr, set `PackageType`. Filter
     the xattr out of what is reported to fileproviderd and out of what
     `package.materialize` writes.
7. **Tests.** `go test ./...` (kopia's own tests now live in the fork and
   are not run here). Swift `make test-swift`. Note the test trap: after the
   Swift tests, run `tools/rmrepo.sh && tools/mkrepo.sh` before the Go
   tests. The fixture from `mkrepo.sh` should include a file with an xattr,
   a file with a Finder tag, and an old-style `.nib`.
8. **Deploy and verify live** (kopiabrowser-deployment skill; never a
   build while a Provider is running). actionaudit cannot audit a release
   build (prompts/109): verify the round trip with read-only
   `/usr/local/bin/kopia ls -l -j -@` against the snapshot (the fork's
   `ls` shows extended metadata), plus `xattr -l` and `mdls -name
   kMDItemUserTags` on the mount.

## Acceptance criteria

1. `kopia/` is gone; `gokopiafp/go.mod` replaces `github.com/kopia/kopia`
   with `github.com/rjkroege/kopia` at a recorded `main` commit; `make
   libkopiafp`, `make app`, `make release`, `tools/mkrepo.sh` and `go test
   ./...` all work.
2. A snapshot made by the extension keeps every attribute already in its
   base: `kopia ls -j -@` of the parent and child snapshots shows the same
   `attrs` for untouched entries (regression test from Task 3).
3. **Finder tags are settable in a KopiaBrowser mount.** Tag a file and a
   folder in Finder; the tag stays visible after the item is re-fetched,
   is in the next snapshot's `attrs`, and survives an unmount and remount.
4. **Evict and re-materialize keeps xattrs.** Set an xattr (`xattr -w`)
   and a tag on a file, wait for the snapshot, Remove Download, open it
   again: `xattr -l` shows the same names and values.
5. **A `.nib` round-trips.** Clone a repo containing old-style `.nib`s into
   the mount (as in prompts/074): after snapshot, evict and re-open (this
   exercises `package.materialize`), the bundle has the same files, xattrs
   (FinderInfo included) and contents, and Interface Builder or `ibtool`
   opens it.
6. **The package mark survives a remount** (prompts/110 criterion 1): after
   unmount and remount, the `.nib` is served as a package again (`pkg` in
   the fileproviderd log, not `dir`).
7. Limits are written down in design.md (replacing Q5): the 8 KiB value
   cap, which xattrs fileproviderd does not pass to the extension, and that
   group/other mode bits are prompts/111's problem.

## Notes

- **Production repository.** The fork's policy default captures
  everything; check the production repo's effective policy read-only
  (`/usr/local/bin/kopia policy show --global` and for the mounted
  sources). Do not change any policy on it.
- **Compatibility.** Snapshots with `attrs` remain readable by upstream
  kopia (unknown JSON fields are ignored), but an upstream client that
  re-snapshots the same source drops them. Repository format unchanged.
- **design.md Q5 is reversed.** Its reason was "reading/writing xattrs from
  Go is painful". The fork now does that work, and the store stays the
  source of truth for local edits; this is not mirroring into the
  placeholders on disk.
- **Order of commits.** (1) go.mod switch + removal of `kopia/` (no code
  change except what compiling needs). (2) overlay `ExtendedAttributes` +
  regression test. (3) store/FFI/Swift xattrs. (4) packages, after 074.
- Fork commit picked by `@main`: _to fill in at Task 1_.
