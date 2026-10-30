---
id: 112
title: "Use the rjkroege/kopia fork as a module, drop the vendored kopia/, and round-trip item metadata (xattrs, Finder tags, package marks, permissions) through the mount"
status: in-progress
priority: high
type: feature
created: 2026-10-28
updated: 2026-10-31
tags: [kopia, fork, xattr, finder-tags, package, permissions, eviction, fidelity, build]
---

## Goal

1. Build against the single combined kopia fork as an ordinary Go module:
   `go mod edit -replace=github.com/kopia/kopia=github.com/rjkroege/kopia@main`.
   Remove the vendored copy in `kopia/` and the tooling that maintains it.
2. **Fix prompts/110 and prompts/111.** An item in a mount keeps its
   metadata through kopia: extended attributes (Finder tags included), BSD
   file flags, birth time, POSIX permissions, and the package mark. This is
   what a `.nib` (or any bundle) needs to round-trip, and what Finder tags
   need to stick. 110 and 111 are folded into this issue and closed by it.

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

**How the uploader gets an entry's attributes, and what gokopiafp must
do.** The uploader treats the `fs.Entry` as the authority for metadata. For
every entry it uploads, after the content step, it calls
`addExtendedAttributes` (`snapshot/upload/upload.go`, around lines
875–985). That asks the entry (`entry.ExtendedAttributes(ctx, opts)`, with
`opts` from the policy) and stores the answer in the new `DirEntry`. It does
this even when the content step was skipped because the entry implements
`snapshot.HasDirEntryOrNil` and handed back its stored `DirEntry`, so any
`Attributes` in that stored `DirEntry` are overwritten by what the entry
reports.

This is **correct, consistent behaviour in kopia, not a bug**, and **no
kopia change is needed**:
- The policy has to be applied every time (a source can turn capture off,
  or exclude names), so the uploader cannot simply copy whatever the stored
  `DirEntry` carried.
- For a real file, the xattrs can change without the content changing, so
  asking the entry is the only way to see that change.
- kopia's own placeholder entries follow the same contract: the shallow
  restore placeholders (`fs/localfs/shallow_fs.go`) and the repository
  entries (`snapshot/snapshotfs/repofs.go`) implement `ExtendedAttributes`
  as `storedDirEntry.Attributes.Filtered(opts)`.

The consequence for us: our overlay nodes (`gokopiafp/overlay.go`:
`cleanFile`, `cleanDir`, `cleanSymlink`, `dirtyFile`, `dirtySymlink`,
`overlayDir`, `splicedDir`) are placeholders too, and must follow the same
contract. If they return `nil` (the easy way to make the code compile),
every snapshot the extension makes **erases the attributes of every
entry**, unchanged ones included. A clean node returns
`Base.Attributes.Filtered(opts)`, exactly as kopia's placeholders do.

**What the mount does today.**
- *Xattrs:* nothing. The Swift side never reads or reports
  `extendedAttributes`, and Finder tags were declined (design.md §7 Q9 before
  this issue). Every xattr written in the mount is gone after the next
  snapshot (prompts/110).
- *Package marks:* `Record.PackageType` lives only in the local store, so
  an unmount and remount serves `.nib`s as plain folders again
  (prompts/110, seen live 2026-10-15).
- *Permissions:* everything in the mount shows `0600`/`0700` although kopia
  has `0644`/`0755` (prompts/111, seen live 2026-10-15). kopia and the store
  are right; the mode never reaches fileproviderd (`FFIItem` has no mode,
  `Item` has no `fileSystemFlags`), and `createItem` sends no mode, so Go
  stores `0644`/`0755` defaults whatever the local file had.

Cross-references:
- design.md (revised by this issue on 2026-10-29): §1, §3 (the fork as a
  module), §5 Q5 (item metadata round-trips through kopia; was "no
  xattrs"), §7 Q9 (Finder tags), §10 Q5/Q12 (kopia changes are possible in
  the fork but are discussed with the user first), §11 preamble.
- runbook.md §3 (`tools/mkrepo.sh` builds the CLI from `kopia/`), §7.1
  (re-vendoring, which goes away).
- prompts/074: package support, `package.materialize`, live findings.
- prompts/110 (package marks and xattrs lost) and prompts/111 (permissions
  lost): **folded into this issue**; their live findings and resume notes
  still apply.
- Fork repo: `prompts/011-bundles-and-xattrs.md`.

**Depends on 074.** The package code (`gokopiafp/session/package.go`,
`Record.PackageType`, `package.materialize`) is only on branch
`074-package-create-stores-contents`, not on `main`. This branch starts from
`main` for the module switch (Tasks 1–3). Task 7 needs 074 merged first,
then this branch rebased onto it.

## Task

1. **Switch the dependency.** In `gokopiafp/`:
   `go mod edit -replace=github.com/kopia/kopia=github.com/rjkroege/kopia@main`,
   then `go mod tidy`. Go resolves `@main` to a pseudo-version; write the
   fork commit it picked in Notes. (GOMODCACHE is already set in the
   environment; do not prepend it.) The fork's dependency bumps (storj
   uplink, klauspost, the common-golang group) are mostly security fixes:
   take them as they come, and only check that the build and tests pass.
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
   - runbook §3 and §7.1: replace re-vendoring with "move the pin" (re-run
     the `go mod edit`, or `go get github.com/kopia/kopia@main` under the
     replace, then `go mod tidy`). design.md is already updated.
   - **Kopia changes.** The fork makes kopia changes possible, but **each
     one is proposed to the user and discussed before it is made** (design.md
     Q12). Nothing in this issue requires one; Task 7 has the one candidate.
3. **Make it compile, without losing attributes.** Implement
   `ExtendedAttributes` on every `fs.Entry` in `gokopiafp` (overlay.go and
   anything else `go build` reports), following kopia's placeholder
   contract (Context):
   - clean nodes return `Base.Attributes.Filtered(opts)`;
   - dirty nodes return the attributes the store holds for the item
     (Task 4), also filtered.
   - Test: snapshot a tree whose base entries carry attributes, with one
     dirty sibling, and check that the clean entries keep their attributes
     in the new manifest. Run it once with the clean nodes returning `nil`
     to see the test fail.
4. **Store metadata for local edits.** `store.Record` gets the item's
   current extended attributes and mode when they differ from `Base`.
   Changing either makes the record Modified (a metadata change; the
   content is unchanged, so no new delta file is needed). `CommitSnapshot`
   folds them into the new `Base`. `item.create` and `item.modify` take
   `xattrs` and `mode` arguments; `session.Item` returns the effective
   ones. Decide the encoding on the FFI (base64 values in JSON, the same as
   kopia's). The overlay's `Mode()` for a dirty node returns the stored
   mode instead of today's default.
5. **Swift: carry xattrs both ways.**
   - `FFIItem` gets the xattrs; `Item.extendedAttributes` returns them, and
     the metadata version (`itemVersion`) includes a hash of them, so a
     change made elsewhere reaches fileproviderd.
   - `createItem` and `modifyItem` forward `template.extendedAttributes`
     when the fields include `.extendedAttributes`.
   - Check live which xattrs fileproviderd actually syncs. It is selective
     (see the `xattr_flags` "syncable" notion), and Finder tags may arrive
     as the `com.apple.metadata:_kMDItemUserTags` xattr, as `tagData`, or
     both. Whatever arrives must be stored and echoed back by `item(for:)`,
     or Finder drops it.
6. **Permissions (prompts/111).** Start from 111's "Resume notes" and
   "What the code shows".
   - Download side: `FFIItem` gets `mode`; `Item.fileSystemFlags` sets
     `.userReadable`/`.userWritable`/`.userExecutable` from the user bits
     (and `.hidden` if wanted). Include the mode in the metadata version.
   - Upload side: `createItem` sends the template's `fileSystemFlags`
     mapped to a mode (keep the stored group/other bits when the user bits
     are all FileProvider tells us); `modifyItem` with `.fileSystemFlags`
     in the changed fields updates the mode (check what arrives for a
     `chmod`).
   - `package.materialize` already writes stored modes; check that
     fileproviderd keeps them.
   - Record what fidelity is reachable: FileProvider can express only the
     user's bits, so group/other bits are kept in kopia but not shown in the
     mount (design.md Q5 "Limits"; update it with what was measured).
7. **Packages (after 074 is merged).**
   - `importTree` (`session/package.go`) reads each entry's attributes from
     the bundle with `localfs` (`ExtendedAttributes`) and stores them, the
     package root included (its `com.apple.FinderInfo` carries the
     kHasBundle bit).
   - `package.materialize` writes them back onto the tree it builds:
     xattrs, flags, birth time, then mtime last (the order the fork's
     restore uses). **Do this through prompts/113** (decided 2026-10-30):
     hand the package's subtree to the fork's `restore.Entry` with a
     `restore.FilesystemOutput`, which needs no kopia change, and delete our
     own `materializeTree`. Fall back to `golang.org/x/sys/unix` in
     `gokopiafp`, or to exporting the fork's apply helpers (a kopia change,
     **propose it to the user first**), only if 113's prototype fails.
   - **Persist the package mark** (prompts/110, criterion 1): store
     `Record.PackageType` in the snapshot as a private xattr on the package
     directory (e.g. `org.liqui.kopiabrowser.packageType`). When a record is
     faulted in from a snapshot and has that xattr, set `PackageType`. Filter
     the xattr out of what is reported to fileproviderd and out of what
     `package.materialize` writes.
8. **Tests.** `go test ./...` (kopia's own tests now live in the fork and
   are not run here). Swift `make test-swift`. Note the test trap: after the
   Swift tests, run `tools/rmrepo.sh && tools/mkrepo.sh` before the Go
   tests. The fixture from `mkrepo.sh` should include a file with an xattr,
   a file with a Finder tag, an executable script (`0755`), and an
   old-style `.nib`.
9. **Deploy and verify live** (kopiabrowser-deployment skill; never a
   build while a Provider is running). actionaudit cannot audit a release
   build (prompts/109): verify the round trip with read-only
   `/usr/local/bin/kopia ls -l -j -@` against the snapshot (the fork's
   `ls` shows extended metadata), plus `ls -l`, `xattr -l` and `mdls -name
   kMDItemUserTags` on the mount.
10. **Close 110 and 111**: record the results in this file, set both to
    `done` with a pointer here.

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
   the fileproviderd log, not `dir`), and editing it succeeds without
   `itemKindMismatch` (110 criterion 2).
7. **Permissions** (prompts/111): a file whose snapshot mode is `0755` is
   executable in the mount; `chmod +x` on a file in the mount reaches the
   next snapshot; a file created in the mount with `0755` is stored as
   `0755`.
8. design.md Q5 "Limits" states what was measured: the 8 KiB value cap,
   which xattrs fileproviderd does not pass to the extension, and which
   mode bits the mount can show.

## Notes

- **Production repository.** The fork's policy default captures
  everything; check the production repo's effective policy read-only
  (`/usr/local/bin/kopia policy show --global` and for the mounted
  sources). Do not change any policy on it.
- **Compatibility.** Snapshots with `attrs` remain readable by upstream
  kopia (unknown JSON fields are ignored), but an upstream client that
  re-snapshots the same source drops them. Repository format unchanged.
- **design.md updated 2026-10-29** (on this branch): Q5 reversed (item
  metadata round-trips; the store stays the source of truth, nothing is
  mirrored into placeholders on disk), Q9 Finder tags, Q12 kopia changes
  (possible in the fork, discussed first), §1/§3/§8/§11 no longer describe a
  vendored subtree. P0–P8 are left as historical records.
- **Order of commits.** (1) go.mod switch + removal of `kopia/` (no code
  change except what compiling needs). (2) overlay `ExtendedAttributes` +
  regression test. (3) store/FFI/Swift xattrs and modes. (4) packages,
  after 074.
- Fork commit picked by `@main` (2026-10-29): **`41c60ef2a82e`** ("Merge pull
  request #526 from rjkroege/addprompts"), pseudo-version
  `v0.7.4-0.20261028072736-41c60ef2a82e`.

## Progress 2026-10-29

Commits on this branch (main..HEAD): 5eb6fe66 (module switch, `kopia/` and
`vendor-kopia` removed, overlay `ExtendedAttributes`), 3d1e0712 (Task 3
regression test), 50651404 (store/session metadata), a1e7d403 (Swift),
4a8955a3 (fixture). `go test -count=1 ./...` is green against the rebuilt
fixture.

**Done**
- Tasks 1–2. `mkrepo.sh` builds the CLI inside the pinned module's cache
  directory (`go list -m -f '{{.Dir}}' github.com/kopia/kopia`), with the
  fork's own go.mod: building `github.com/kopia/kopia` from inside gokopiafp
  fails, because gokopiafp's go.sum covers only the library's imports, not the
  CLI's (kingpin, …). The release-flavoured archive (`-tags release -trimpath
  -ldflags "-s -w"`) and the dev archive both build from the module cache
  (built to the scratchpad, not `build/`). `make app` / `make release` /
  `make libkopiafp` were **not run**: Providers are live (see below).
- Task 3. `TestSnapshotKeepsAttributesOfUntouchedEntries`. With the clean
  nodes returning `nil` it fails on `work/tagged.txt` (cleanFile) and on
  `quiet/` (a cleanDir's own attrs). The children of a short-circuited
  cleanDir keep their attrs either way, because the whole directory object is
  reused.
- Task 4. `Record` gets `Xattrs`, `MetaModified`, `MetaGeneration`;
  `Store.SetMetadata`; `EffectiveMode`/`EffectiveXattrs`;
  `gokopiafp.EffectiveAttributes` (keeps the Base's flags, birth time and ACL;
  nothing changes them locally). `CommitSnapshot` takes `capturedMeta`, so a
  metadata change made mid-upload stays modified. The store still imports only
  `snapshot` from kopia (`invariant_test.go`): it decodes `mode` and `attrs.x`
  with plain types. FFI: `item.create`/`item.modify` take `xattrs` (base64
  values, like kopia) and `mode`/`userMode`; `Item` returns `mode` and
  `xattrs`. Side fix: a content edit of a base file used to upload `0644`
  (dirtyFile fell back when `rec.Mode` was 0); it now keeps the base mode.
- Tasks 5–6 (code; typechecked with `swiftc -typecheck`, **not built or run**
  in Xcode). Measured or read while doing it:
  - NSFileProviderItem.h: `extendedAttributes` lists only *syncable* xattrs
    (`xattr_name_with_flags(XATTR_FLAG_SYNCABLE)` plus an Apple whitelist,
    extensible with `NSExtensionFileProviderAdditionalSyncableExtendedAttributes`
    in the appex Info.plist, about 32 KiB total per item). Tags travel as
    `tagData`, never as the xattr; the header says the
    `_kMDItemUserTags` value is a valid `tagData` input. `com.apple.FinderInfo`
    is never listed (its bits become `typeAndCreator`/flags). The resource fork
    is content.
  - `xattr_preserve_for_intent(…, SYNC)` on this Mac: syncable:
    `_kMDItemUserTags`, `FinderInfo`, `ResourceFork`, `quarantine`,
    `kMDItemWhereFroms`, `lastuseddate#PS`, `TextEncoding`, any `#S` name. Not
    syncable: `com.apple.provenance`, `org.liqui.test`, `user.foo`,
    `org.liqui.kopiabrowser.packageType`.
  - So `Item.extendedAttributes` reports only syncable names minus FinderInfo,
    tags, lastuseddate and the resource fork; `Item.tagData` is the tag xattr.
    On modify, Swift reads the stored set and replaces only the names
    fileproviderd can list (`Item.mergedXattrs`); every other xattr kopia holds
    is kept. Replacing the whole set would have wiped FinderInfo and every
    non-syncable xattr from kopia on the first tag change.
  - Consequence for criterion 4: `xattr -w user.foo …` in the mount never
    reaches the extension (not syncable), so it is not stored in kopia. The
    header says fileproviderd keeps such xattrs locally across eviction. Only
    syncable names (`#S`, the whitelist) round-trip through kopia. To check
    live.
  - Permissions: `fileSystemFlags` from the owner bits; files are always
    readable; directories are always rwx (a `0555` directory, such as a Go
    module cache, must not block fileproviderd from managing its children:
    a precaution, not measured). `userMode` carries the owner bits to Go,
    which keeps group/other on a modify (`u+x` on `0644` → `0744`) and derives
    them from a 022 umask on a create (rwx → `0755`).
  - `createItem`/`modifyItem` log `item metadata fields=… received=…
    tagData=… tagPrefix=… stored=…`: the live check reads which xattrs
    arrive, and whether `tagData` is a `bplist` (the `_kMDItemUserTags`
    format) or something else.
- Task 8 (Go). Fixture `meta/`: `xattr.txt`, `tagged.txt` (tag "Red"),
  `run.sh` (`0755`), `English.lproj/MainMenu.nib` with FinderInfo kHasBundle.
  `kopia ls -l -@` on the test repo shows all of it.
  `TestFixtureMetadataSurvivesSnapshot` covers it end to end.
- Rebase: a metadata-only edit is kept across an upstream content change
  (local metadata wins, LWW); a metadata-only edit on a file deleted upstream
  goes with the file.

**Not done / needs the user**
- **Task 7 needs 074 merged** into main, then this branch rebased onto it.
- **Swift tests, `make app`/`make release`, and the deploy (Tasks 8–9)** need
  the live Providers stopped (four `dist/export` Provider processes were up,
  started Tue 5PM). New Swift test file: `ItemMetadataTests.swift` (added to
  the project).
- **Production CLI: done 2026-10-30.** The user installed a fork build as
  `/usr/local/bin/kopia`: `v0.23.2-0.20261029231511-3e8ecf244e02+dirty`,
  which has `ls -@`. It is newer than gokopiafp's pin (41c60ef2a82e) and was
  built from a dirty tree. Keep that in mind when comparing its output with
  the extension's. Still read-only against production. The rest of this
  bullet is the earlier state.
- **Production policy check.** `/usr/local/bin/kopia` is built from b19700a1
  (the old vendored fork, no extended metadata), so `policy show --global`
  cannot show `ExtendedMetadataPolicy`, and Task 9's `kopia ls -l -j -@` needs
  a CLI built from the fork. Installing one in `/usr/local/bin` is the user's
  call; the test repo's `/tmp/kopiabrowser-testrepo/bin/kopia` is that build,
  but it has not been pointed at the production repository.
- design.md Q5 "Limits" is not updated yet: what is above comes from the SDK
  header and a local probe, not from a live mount. Update it after Task 9.

## Progress 2026-10-30

- 074 merged to main (b209b02c, closed 796de10d). This branch was rebased
  onto it. The conflicts were the overlay dirty marking (main's
  `markModified` vs this branch's `capturedMeta`; now one visitor does
  both), and `Item`/`item.create`/`item.modify` fields plus the Swift
  `CreateArgs`/`ModifyArgs`/`FFIItem` fields (both sides kept). Go builds
  and vets against the fork; the Swift extension typechecks.
- **Task 7 done (af456a9b).**
  - `importTree` reads each bundle entry's xattrs with kopia's `localfs`
    (`bundleXattrs`) and stores them with `SetMetadata`.
  - The package root gets the bundle root's xattrs plus
    `org.liqui.kopiabrowser.packageType` (`store.PackageTypeXattr`).
  - `com.apple.fileprovider.*` is not imported: the fork's restore protects
    only `macl`, `provenance` and `rootless`, and would write fileproviderd's
    bookkeeping back onto a materialized tree.
  - `Store.Register` and `Store.Graft` set `PackageType` from the mark. That
    is the fix for prompts/110 (packages forgotten on remount).
    `dir.enumerate` builds a newly registered package's item from its record,
    so the mark reaches Swift on the first listing.
  - Private xattrs (`org.liqui.kopiabrowser.*`) are never reported
    (`publicXattrs`), are put back after a whole-set replace from
    fileproviderd and never accepted from it (`withPrivateXattrs`), and are
    removed from a materialized tree. A create merges the template's xattrs
    over what the import stored.
  - Materialize writes xattrs, flags and birth time through the fork's
    restore (prompts/113).
  - Tests: `store.TestFaultedInPackageKeepsItsMark` and
    `session.TestPackageXattrsAndMarkSurviveSnapshotAndRemount` (import,
    whole-set replace, snapshot, materialize, then a fresh store on the same
    source).
- **Tests (43ccc667), on this branch's fixture:** `go test -count=1 ./...`
  passes. `make test-swift`: the Swift side of 112 built and ran for the
  first time, and all 7 `ItemMetadataTests` pass. The only failure is the
  known one from main (prompts/114). Two rebase fallouts were fixed:
  - the fixture's test xattr was `org.liqui.kopiabrowser.test`, inside the
    now-private namespace, so it moved to `org.example.fixture`;
  - `FFIItem.packageType` (074) needed a nil default for 112's memberwise
    inits.
- **Released and deployed:** `make release` from 43ccc667, notarized and
  stapled in `dist/export`. The `.dmg` signing failed on the duplicate
  Developer ID as usual. pluginkit chose ArchiveIntermediates; that was
  unregistered, so `dist/export` is the only copy. The framework contains
  af456a9b's strings.
- **Not yet:** Task 9 live. The user's Provider shutdown removed `making`
  (App Group `domains` was `[]`), so it has to be added again first. Then
  Task 10.
- **Separate finding (prompts/115, sub-agent):** the 164 `.git/objects`
  files of a `git clone` from a bare repo on the same mount never reached
  the store. The snapshot has empty `objects/xx/` directories. The likely
  cause is git hard-linking objects and fileproviderd not creating items
  for new hard links (inferred). This needs its own issue.

## Task 9 live, 2026-10-31 (release 43ccc667, domain `making`)

Clone `_drafts/supragenius-hybrid-74d`, made with `git clone --no-hardlinks`.
- **Clone stored completely:** snapshot `k47215759…` added 232 files,
  `.git/objects` included. That supports the hard-link explanation for the
  2026-10-30 gap (prompts/115).
- **Packages:** the three `.nib`s were created as `pkg`. In the snapshot
  each carries `com.apple.FinderInfo` (32 B) and
  `org.liqui.kopiabrowser.packageType` (35 B). The mark is not visible on
  the mount; FinderInfo there has the bundle bit (0x20 at byte 8).
- **Package xattrs, round trip:** `ditto MainMenu.nib Task9Copy.nib` with
  `org.example.task9` on `classes.nib`. The snapshot has it on
  `Task9Copy.nib/classes.nib` (17 B). After Remove Download, the re-read
  materialized it from dataless: contents byte-identical, the xattr back,
  no private mark. `com.apple.quarantine` was on every file (expected:
  prompts/115's strip is not on this branch).
- **Permissions (111):** `chmod 755 BlotApp.h` arrived as `modifyItem
  fields=256`; it was stored as `0744` and shown as `0755` on the mount
  (fileproviderd fills in group/other). Filed as prompts/117.
- **Which xattr changes fileproviderd reports** (measured):

  | change | plain file | file inside a package |
  |---|---|---|
  | Finder tag via `NSURL` `tagNamesKey` | reported in 3 s: `modifyItem fields=16`, `tagData=true tagBytes=408`, stored as `com.apple.metadata:_kMDItemUserTags` | no event in 75 s |
  | custom xattr `org.example.*` | no event in 50 s | no event |

  Outside packages, only syncable xattrs are reported (as the SDK header
  says). Inside a package, nothing is reported: such xattrs are captured
  only when the package is created or its contents change (`importTree`
  reads them from disk). Not tried yet: the Info.plist key
  `NSExtensionFileProviderAdditionalSyncableExtendedAttributes`, and the `#S`
  sync suffix on an xattr name.
- **Remount (prompts/110), 08:28:** after the user unmounted and remounted
  `making`, the fresh store faulted all four `.nib`s in as packages.
  Reading them gave `fetchContents … bytes=0` (`package.materialize`, items
  i75/i76). All files were byte-identical to the reference, and
  `org.example.task9` came back on `Task9Copy.nib/classes.nib`.
- **Modes after the remount:** every item faulted in from the snapshot shows
  only its owner bits (`Credits.rtf` `-rw-------`, `BlotApp.h`
  `-rwx------`, directories `drwx------`); kopia has `0644`/`0744`/`0755`.
  This is FileProvider's limit: it carries only the owner's bits. Files
  written inside a materialized package keep their real mode (`classes.nib`
  `-rw-r--r--`).
- **Task 10 done:** 110 and 111 set to `done` with pointers here, and
  design.md Q5 "Limits" rewritten with these measurements.
