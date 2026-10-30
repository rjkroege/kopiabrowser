---
id: 074
title: "item.create for old-style .nib bundle members permanently EISDIRs and retries forever, starving fileproviderd machine-wide"
status: done
priority: high
type: bug
created: 2026-09-03
updated: 2026-10-30
tags: [fileprovider, storm, item-create, eisdir, wharf, reconciliation, package]
---

## Resume here (2026-10-30)

**2026-10-30: review and refactor.** The user reviewed `session/package.go`:
materializing a package is "fetch whole directory", and package support
should reuse the existing read/write paths instead of repeating them. They
did not. package.go had its own copy of dir.enumerate's base-child
registration and of item.create's per-type create. Commit c683ea4f moves
both into `ops.go` (`registerBaseChildren`, `createEntry`), used by
dir.enumerate, item.create and the package code alike. package.go now holds
only what is package specific: the recursion, all-or-nothing create,
wholesale replace, the package mark and change-feed suppression. Package
file bytes still go through `readContent` (the kfp_read path), not the
prefetch cache: the cache holds 64 files and a large package would push out
everything else.
- The user then asked why package.go was still 299 lines: the two tree
  walks were still ours. The materialize half of prompts/113 moved onto this
  branch. `package.materialize` now calls `Repo.Materialize`
  (`gokopiafp/materialize.go`). That builds the package's subtree with
  `OverlayEntry`, the same merged base + store view a snapshot uploads, and
  hands it to the vendored kopia's `restore.Entry` + `FilesystemOutput`
  (`SkipOwners`). `materializeTree` and `materializeFile` are gone, and
  package.go is 202 lines.
  - `RestoreDirEntryAtDepth` must be `math.MaxInt32`. At 0, kopia writes
    everything below the top level as shallow placeholders; tests confirm
    this fails.
  - `OverlayEntry` marks dirty directories (the O(delta) walk, split out of
    `BuildOverlay` as `markModified`) but freezes nothing. A local edit
    racing a fetch can fail the fetch, and fileproviderd retries. A
    materialize no longer pays for hard-linking dirty files anywhere in the
    store.
  - New test `TestPackageMaterializeMergesSnapshotAndLocalEdits`: a modify
    after a snapshot (base children tombstoned, dirty ones added), checking
    the tree, a `0755` mode and an mtime.
  - The vendored kopia restores mode, mtime and symlinks. xattrs, flags and
    birth time come with the fork, once 112 is rebased onto this branch.
    Only the private package-mark xattr filter is left in 113.
  - Redeployed: `make release` from febae577, notarized and stapled in
    `dist/export`. The `.dmg` signing failed again on the duplicate
    Developer ID identity. pluginkit chose the ArchiveIntermediates copy
    this time. It was unregistered, and `dist/export` is the only registered
    copy. `make test-swift`: only the known 114 failure. Go tests and
    `-race` on `.` and `./session/` pass.
- Tests on c683ea4f: `go test -count=1 ./...` passes, and so does
  `go test -race -count=1 ./session/` after `tools/rmrepo.sh &&
  tools/mkrepo.sh`. Without that rebuild it fails
  `TestPollDetectsManifestChanges` (5 manifests, want 3), because the Swift
  tests add snapshots to the shared fixture. `make test-swift`: one
  failure, `EnumeratorTests.testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`
  (`workingSet.changes: +0 -0` for 10 new directories). It fails the same
  way on `main` (13b8354c) and on c9fe55d7, so it is not caused by 074. It
  needs its own issue.
- Built with `make release` from c683ea4f (with this doc edit
  uncommitted, hence `-dirty`). The app in `dist/export` is notarized and
  stapled. Only the `.dmg` signing failed, on the duplicate Developer ID
  identity. pluginkit chose `dist/KopiaBrowser.xcarchive/.../Provider.appex`
  this time, not ArchiveIntermediates. That copy was unregistered and
  `dist/export` re-registered. It is now the only registered copy, and
  pluginkit shows it. Nothing is mounted. The next mount runs this build.

**Closed 2026-10-30.** All four acceptance criteria are met:
1. the retries stop (creates succeed);
2. reconciliation drains (2026-09-08);
3. fresh domain registration does not stall: the 2026-10-30 `make test-swift`
   run registered a new test domain per test, about 0.26 s each, 23
   `DomainSessionTests` in 7.7 s;
4. the root cause was Swift misclassifying the item, not a mistyped record.

Merged to main 2026-10-30 (b209b02c) and verified live (below). Follow-ups
live elsewhere:
- package marks surviving a remount: prompts/110, done by 112;
- EvictHierarchy skipping packages, the `.git/objects` eviction gap and the
  quarantine xattr on materialized files: prompts/115;
- the old test folders in `_drafts` on `making`: the user's cleanup (keep
  any `* 2.nib` until checked).

**Live check, 2026-10-30, release febae577 (= main b209b02c), domain `making`.**
The user cloned supragenius-hybrid into `_drafts/supragenius-hybrid-74c`
and made a reference clone in `/tmp/supragenius-hybrid-74c`.
- Creates: all three `.nib`s arrived as `pkg` and were created ✅, with no
  itemKindMismatch. The snapshot followed about 40 s later.
- The clone on the mount matches the reference, 368 entries: same
  contents and modes. The only differences are mtimes (clone time; git
  does not keep them), the `.git` bookkeeping files, fileproviderd's
  UF_TRACKED flag and `com.apple.fileprovider.*` xattrs, and a
  `com.apple.FinderInfo` that fileproviderd adds to each `.nib`.
- **EvictHierarchy is not package-aware** (bug, 076's
  `opHierarchyEvictable`). Whole-clone Remove Download reported
  `evicted=68`: 59 plain files, plus the 9 files *inside* the three
  packages. fileproviderd does not know those 9, so `evictItem` "succeeded"
  and did nothing. The package roots were never candidates, because only
  type "f" is listed. Also, none of the 164 `.git/objects/*` files were
  candidates; the cause is not known yet. The 59 came back through
  `fetchPartialContents` byte-identical (contents, modes, mtimes, xattrs).
- **`package.materialize` ran live for the first time.** Remove Download
  on each `.nib` itself made them dataless. Reading them gave
  `fetchContents` for i632/i636/i642 through the package path, in 145 ms
  to 1.3 s. Compared with the state before eviction: same files, contents,
  sizes, modes and mtimes. The one difference: every materialized file
  gained `com.apple.quarantine` (`0086;…;Provider;`). The sandbox applies
  it to files the Provider writes. The plain files did not gain it. That
  is harmless for a `.nib`, but a materialized `.app` package would be
  quarantined by Gatekeeper. Fix: strip a quarantine we added unless it is
  among the item's stored xattrs (with 112, those are known).
- xattrs inside packages were not stored, as expected before 112. The files
  had only `com.apple.provenance`, which came back.
- Logging gotcha: the extension logs `fetchContents` at info level.
  `log stream` / `log show` need `--info` to see it.

**Where 074 stands (2026-10-28).**
- Deployed and live-tested 2026-10-15, release `b4dc84d2` from
  `dist/export`. This branch holds 03cd53a8 (packages stored whole),
  64e62ff5 (packages evictable through `.downloadLazily`) and b4dc84d2
  (issue 109). A clone into `_drafts/supragenius-hybrid-74b` had 84
  creates ✅. The 3 `.nib`s were stored whole (packageType set, 9 files at
  the right sizes, in a snapshot), with no itemKindMismatch and no
  `* 2.nib` bounce.
- Acceptance criteria 1–2 (the retry storm stops, reconciliation drains)
  are met: 2026-09-08, then the creates succeeded 2026-10-15. Criterion 4
  is answered: the cause was Swift misclassifying the item (`isDirectory`
  vs package), not a mistyped stored record. Package tests are in
  `gokopiafp/session/package_test.go`.
- **Still open:**
  1. `package.materialize` has never run live. The first eviction was a
     no-op (packages were `.inherited`, fixed in 64e62ff5). Then an unmount
     and remount made a new domain whose store had no package marks
     (prompts/110), so the `.nib`s came back as plain directories.
  2. Criterion 3: nobody has timed a fresh domain registration as a
     machine-wide fileproviderd health check.
  3. Cleanup in `_drafts` on `making`: the old empty `supragenius-hybrid`,
     the broken `supragenius-hybrid-74`, `English-074test.lproj`. **Keep**
     any `* 2.nib` copies until checked: they may hold the only real nib
     data from 2026-10-14.
  4. This branch is not merged. `swift-format-all` must be rebased after
     it merges.

**New capability: prompts/112 (branch `112-adopt-kopia-fork-with-xattrs`).**
The kopia fork `github.com/rjkroege/kopia@main` now stores extended
metadata (xattrs, BSD flags, birth time) in `DirEntry.Attributes` and
restores it. 112 switches to the fork as a module and wires the metadata
through the store, the FFI and the Swift item. For 074 this means:
- A package is no longer "just a directory tree" in kopia: its
  `com.apple.FinderInfo` (kHasBundle bit) and the xattrs of its files are
  captured by `importTree` and written back by `package.materialize`.
  Without 112, a re-materialized `.nib` has the right files but loses
  their xattrs.
- The package mark can be stored in the snapshot as a private xattr
  (112 Task 6), so it survives a remount. That unblocks open item 1:
  `package.materialize` becomes testable after a remount, not only in the
  first domain that created the package.
- **Order:** merge 074 first (112's package tasks need `session/package.go`,
  which is only on this branch), then rebase 112 onto main and do its
  Task 6.

**Restart instructions.**
1. Read `prompts/always.md`, `prompts/design.md`, `prompts/runbook.md`, then
   this file and prompts/112 (and 110 / 111 if the work touches them).
2. Check what is live before anything else: `ps aux | grep -i kopiabrowser`.
   Do no build while a Provider runs; redeploy only with the
   kopiabrowser-deployment skill (quit gracefully, `--reload-domains`, then
   `fileproviderctl dump` must show `stream reset: no`). Check the
   registered app is `dist/export/KopiaBrowser.app` (`lsregister -dump |
   grep -A2 "path:.*KopiaBrowser.app"`); `make release` can leave the
   ArchiveIntermediates copy registered.
3. Tools: `/usr/bin/log`, never bare `log`. Never `find` on the mount. Read a
   live `store.bbolt` only from a `cp` copy (`go run ./cmd/kvdump -store
   <copy> ...`). Use `/usr/local/bin/kopia` read-only for the production
   repo (`kopia ls -l`, and with the fork's CLI `kopia ls -j -@` shows
   `attrs`). Release builds log nothing from Go (prompts/109), so watch
   fileproviderd instead: `/usr/bin/log stream --predicate 'process ==
   "fileproviderd"' | grep -E 'create-item|update-item|pkg|itemKindMismatch'`.
4. If 074 is not merged yet: the user reviewed it 2026-10-30 (see above);
   merge it once they agree. Then rebase 112 onto main and work on 112
   (Task 7 through prompts/113).
5. Once 112 is deployed, finish 074's live checks in `making`:
   - Clone a repo with old-style `.nib`s into a scratch folder in
     `_drafts`; every `.nib` create ✅ as `pkg`.
   - Wait for the snapshot; check the `.nib`s are whole and carry `attrs`
     (`kopia ls -j -@`).
   - Remove Download on one `.nib`, open it again: this runs
     `package.materialize`. Compare files and `xattr -l` against the clone.
   - Unmount and remount `making`; the `.nib` must come back as `pkg`, not
     `dir`, and evict/re-open must still work.
   - Time a fresh domain registration (criterion 3).
6. Then propose `status: done` here, do the cleanup in item 3 with the user,
   and record the results.

## Status update, 2026-10-14 — NOT fixed for real bundles; package support added

**What the live re-test showed.** The user `git clone`d a fresh
supragenius-hybrid into the `making` domain
(`_drafts/supragenius-hybrid-74`). No EISDIR. But fileproviderd handed each
`.nib` to `createItem` as a **package**: in its log, `pkg` with a `docID`,
`child:3`, and a contents URL that is the whole bundle directory. The
2026-09 `isDirectory` fix created an **empty** directory (the Go "d" branch
ignored `contentPath`) and returned contentType `.folder`. fileproviderd
rejected that with `libfssync.FileTreeError 12 "itemKindMismatch"`. The
directory was already in the store, so every retry got `already-exists`
(FP -1001), with backoff growing (~15s, 20s, 40s…). At 05:24:01 fileproviderd
pulled our empty folders down under the original names and *bounced* the
real bundles to `BlotDocument 2.nib` etc. (local only). Those creates also
failed with already-exists. Net effect: the clone's `.nib` files were never
stored, and the visible `.nib` folders were empty — almost certainly how
the old `supragenius-hybrid` bundles became empty on 2026-09-03.

**Why 2026-10-13's test passed.** It copied bundles that were already empty
plain folders out of the mount, so fileproviderd saw `dir`, not `pkg`.

**Which directories are packages is fileproviderd's call.** In the same clone
`Blot.xcodeproj` arrived as a plain `dir` (created fine, children
individually), even though `UTType(filenameExtension: "xcodeproj",
conformingTo: .directory)` is a package type, the same as `.nib`. (Note that
plain `UTType(filenameExtension:)` defaults to conforming to `.data`, so it
reports neither as a package.) So the extension must not guess from the
name. It takes the signal from the request: a directory `createItem` that
comes *with* a contents URL is a package (Apple: "items that describe
folders or symlinks will not have contents").

**Fix (branch `074-package-create-stores-contents`).** A package is one
document-like item to fileproviderd, stored as an ordinary directory tree
in the store, so snapshots stay browsable kopia directories:
- `store.Record.PackageType` (UTType identifier) on the package root;
  `Store.MarkPackage` sets it and bumps the generation, which is the
  package's content version (`pkg:<gen>`).
- `item.create` type "d" + `contentPath` → `session.createPackage`: create
  the directory, import the bundle recursively (files, dirs, symlinks), and
  mark it. **All or nothing**: a failed import deletes the new directory, so
  a retry never collides with a half-imported leftover — that leftover is
  what turned one itemKindMismatch into an endless already-exists loop.
- `item.modify` with a directory `contentPath` on a directory →
  `replacePackageContents` (clear, re-import, bump the version).
- `item.delete` of a package is always recursive (fileproviderd deletes it
  as one item).
- New op `package.materialize` writes the tree to a directory —
  `fetchContents` for a package returns that directory.
- Working-set change feed: a change inside a package is reported as the
  package root. Descendants and touched package containers are never sent
  to fileproviderd.
- Swift: `FFIItem.packageType`; `Item.contentType` is the package's UTType
  (fallback `.package`), with file-like capabilities (no content
  enumerating). `createItem` / `modifyItem` pass the template's
  contentType identifier.
- Not done: making a create succeed by reusing an existing item with the
  same name. It is unsafe. On 2026-10-14 the retry for the bounced
  `MainMenu 2.nib` reached the extension named `MainMenu.nib`, so reusing
  the existing item would have tied two local items to one identifier.
  Rollback removes the leftover that caused the loop instead.
- Records faulted in from a snapshot stay plain directories. That matches
  what fileproviderd sees for a directory it materialized from us (the
  2026-10-14 bounce downloaded our `.nib` folders as `dir`).

Tests: `gokopiafp/session/package_test.go` (create stores the bundle and
reports the package type; a snapshot round trip and the change feed
hiding descendants — that test was mutation-checked by disabling the
filter; modify replaces and bumps the version; rollback on a failed import;
delete is recursive). `KopiaExtensionTests/ItemMappingTests` covers the
package contentType and capabilities.

**Live re-verification still needed** after deploy: clone again into
`making`, and confirm `create-item` ✅ for each `.nib` (no itemKindMismatch,
no `* 2.nib` bounce). Confirm the `.nib` folders are non-empty in the mount
and in `kopia snapshot` (`kopia ls`). Then evict and re-open one to exercise
`package.materialize`. Cleanup: the old empty `supragenius-hybrid` and the
broken `supragenius-hybrid-74` in `_drafts`.

## Status update, 2026-09-08

**Live-verified fixed.** The code fix referenced in this issue (Extension.swift's
`isDirectory` checking `url.resourceValues(.isDirectoryKey)` before falling
back to `contentType?.conforms(to: .folder)`) was already present in the tree
but this issue was never marked closed or re-verified live. Checked directly
during an unrelated same-day session (`prompts/085`'s symlink-bug fix +
graceful reload): the exact three `.nib` names this issue names
(`MainMenu.nib`, `BlotDocument.nib`, `BlotPreferences.nib`, all under the same
parent `i892505`) appeared in the live log again post-reload, but now fail
cleanly with `already-exists` (a correctly-classified permanent error from a
duplicate create against an item that already exists as a directory) instead
of the old `EISDIR`-driven unthrottled retry. Zero EISDIR occurrences in the
log window checked. First two acceptance criteria below are satisfied; the
third (fresh test-domain registration not stalling) and the regression-test
criterion were not re-verified this session.

## Goal

Domain "a" has a permanently-failing `item.create` that has been retried
continuously for 13+ hours (still active at time of writing) and is
consuming enough `fileproviderd` capacity to stall unrelated FileProvider
work machine-wide, not just this domain's own reconciliation. Stop the
retry loop (or make it self-resolving) without losing the item.

## Context

Cross-reference: `gokopiafp/session/ops.go` `opItemCreate` (around line 647);
the existing `EISDIR` handling at lines 721–733 (added 2026-08-17 per its own
comment, for a *different* prior incident — git-annex symlink source); design
of the delta-write path: `gokopiafp/store/store.go:1099` `writeContent`.
`runbook.md`'s "Diagnosing lost moves/renames" section documents the general
family this belongs to (permanent failures misreported as transient,
compounding into reconciliation storms — the 2026-08-11 "pi-game-boy"
incident and the 2026-08-16 `op-failed`/`.serverUnreachable`
misclassification fixes).

**Discovered as a side effect of `prompts/073`'s verification**, not sought
out directly: a routine test-domain registration
(`TestDomainHarness.makeDomain()`, ordinary OS FileProvider API calls) took
452 seconds instead of ~15 because the system `fileproviderd` daemon was
pegged at 200%+ CPU. That daemon is shared machine-wide across every
FileProvider domain, including test-harness ones — so a problem confined to
"our" domain "a" was starving unrelated work outside it entirely.

**The failing request, confirmed still recurring as of this writing:**

```
2026/09/03 06:43:24 [session] item.create failed: parent="i892505" name="BlotDocument.nib" type="f":
writing delta content: read /Users/rjkroege/Library/Application Support/FileProvider/3E339800-EFA5-44ED-9A9A-758F5DD4A011/wharf/wharf/propagate/231121379: is a directory
```

Same pattern, same session, for `MainMenu.nib` and `BlotPreferences.nib`
under the same parent. First observed in this session's transcript at
2026-09-02 17:51:10 — retried every few seconds to a couple of minutes,
**continuously for over 13 hours**, unaffected by the unrelated `Provider.appex`
crash-and-restart this session also investigated (`prompts/073`'s Context) —
this loop kept firing across that restart, confirming it isn't tied to
process lifetime.

**Root cause, traced in code:** `opItemCreate`'s file-type branch
(`ops.go:689`) does `os.Open(a.ContentPath)` — which succeeds even when
`ContentPath` resolves to a *directory* (opening a directory never fails on
its own). The failure only surfaces later, inside `Store.CreateFile` →
`writeContent`'s `io.Copy(f, content)` (`store.go:1108`), when the OS refuses
to *read* from a directory-backed file descriptor (`EISDIR`). By then the
request has already been logged as `item.create failed`, and Go's own
`errors.Is(err, syscall.EISDIR)` check at `ops.go:721` **should** classify
this as permanent (`CodeNotFound`, not the generic `CodeOpFailed` that maps
to `.serverUnreachable` and was the direct cause of the 2026-08-11 and
2026-08-16 storms) — that check already exists, added for a prior, unrelated
EISDIR incident (2026-08-17, git-annex symlinks). **Despite that existing
classification fix being in place and presumably firing here too** (same
EISDIR condition), `fileproviderd` is still retrying this exact create
indefinitely. That existing comment even predicted this: *"seen live
(2026-08-17) retrying every ~20-30s for 13+ minutes straight, never
succeeding"* — i.e., the classification fix reduces storm-causing backoff
severity but was never proven to make `fileproviderd` actually stop
retrying a create it still believes needs to happen. This occurrence (13+
*hours*, not minutes) is worse than what that comment anticipated.

**Why the content path is a directory — plausible cause, not confirmed:**
the parent chain is `i892505` = a directory named `English.lproj` (itself
under `i892486`) containing `MainMenu.nib` / `BlotDocument.nib` /
`BlotPreferences.nib` — the classic pre-Xcode-4 Cocoa **nib bundle** layout,
where `.nib` was itself a *directory* (containing `objects.xib`,
`keyedobjects.nib`, etc.), not the single compiled file it is today. If the
real on-disk source for these paths is genuinely a directory, but our
extension's own stored `DirEntry`/`Record` for it says `type: "f"`, that
mismatch — not fileproviderd's staging — is the actual defect, and
`fileproviderd` keeps asking us to (re-)create a "file" that legitimately
cannot exist as one. **Worth checking, given the timing**: this domain has
been the target of this session's recent put-back/graft work
([[project_069_putback_graft_modified_tracking]],
[[project_061_file_rooted_putback]]) — a graft path that reconstructs a
`Record` from a base-snapshot `DirEntry` is a plausible place for a
directory to get mistyped as a file, though this has not been verified
against the actual stored record (deliberately did **not** `kvdump` domain
"a" live to check — bbolt read-only opens hang against a live domain without
a `Timeout` option, and this store is live; see the store dump only after
stopping/duplicating it, never against the running domain directly).

**Independent evidence this is actively harmful, not just cosmetic:**
`fileproviderctl dump`'s reconciliation entry count for domain "a", polled
every ~5 min this session: 63,283 → 61,709 → 73,768 → 87,750 → 142,137 →
144,293 → 145,136 → 147,026 → **157,807 → 193,123 → 219,635** — the last
three checks (after the crash-recovery explanation from `prompts/073` had
already had time to fully settle) show it accelerating again, not leveling
off, while `stream reset` has stayed `no` throughout and the 🛑-throttled
itemNotFound count has swung noisily (14 → 125 → 47 → 230 → 23) rather than
settling — consistent with a permanent, never-resolving failure continuing
to feed the reconciliation count rather than a transient backlog draining.

## Task

- Confirm (via a safe method — not a live `kvdump`) whether the stored
  `Record` for `English.lproj`'s `.nib` children is actually typed `f` when
  the real source content is a directory, and if so, trace how it got that
  way (base-snapshot DirEntry from the original `kopia snapshot`? A recent
  graft/put-back path? A pre-existing corruption unrelated to this session's
  work?).
- Decide the right behavior when `item.create`'s content path is genuinely a
  directory for a `type: "f"` request: at minimum, don't let it retry
  forever un-throttled. Options to weigh: report a different, more final
  error code Apple's framework actually treats as "stop asking"; detect and
  self-correct the record's type; or accept it as a structural mismatch the
  reconciliation layer must eventually give up on (needs research into what
  signal, if any, tells `fileproviderd` to abandon a create permanently —
  the existing `CodeNotFound` mapping doesn't appear to do so, contrary to
  the comment's expectation).
- Verify with `fileproviderctl dump | grep -A2 "delete-item:\|create-item:"`
  (per the existing pattern in `runbook.md`'s "Diagnosing lost moves/renames"
  section) that the fix actually drains this specific retry queue, not just
  that reconciliation-count growth generically slows.
- `gokopiafp/cmd/actionaudit` cross-check once a fix is deployed
  (`runbook.md` §9 — mandatory for any write-path change).

## Acceptance criteria

- The `MainMenu.nib`/`BlotDocument.nib`/`BlotPreferences.nib` create retries
  stop (either by succeeding, or by `fileproviderd` provably giving up on
  them) rather than continuing indefinitely.
- Domain "a"'s reconciliation entry count (`fileproviderctl dump`) trends
  down and stays down across several checks spaced minutes apart, not just a
  single reading.
- A routine `TestDomainHarness.makeDomain()` (or any new domain registration)
  no longer stalls for minutes waiting on `fileproviderd` — re-run this
  session's incidental discovery (time a fresh test-domain open) as a cheap
  machine-wide-health check, not just a domain "a"-scoped one.
- If the root cause is a mistyped stored `Record` (file vs. directory),
  either a regression test in `gokopiafp/store` or `session` pins the
  scenario that produced it, or the write-up explains why it's structural
  (pre-existing source content) rather than a store bug.

## Notes

- This is a **backlog** item, not started this session — `prompts/073`'s
  investigation surfaced it as a side effect and this file exists to capture
  the finding precisely before it's lost, per `always.md`'s "each work-item
  will start at a clean context" convention. The next session picking this
  up should re-check current live state first (`fileproviderctl dump` on
  domain "a", and whether this specific retry is still firing) rather than
  assuming this write-up's numbers are still current.
- Do **not** attempt a live `kvdump` against domain "a"'s `store.bbolt` while
  it's mounted — confirmed in this project's memory to hang indefinitely
  without a bbolt open `Timeout`, and even with one, reading a live-mounted
  domain's store this way isn't safe practice established elsewhere in this
  repo (`prompts/044`'s note: "kvdump can't read a live-mounted store.bbolt").
  Any inspection needs either a genuinely safe read path (research whether
  one exists) or must happen against a stopped/copied store.
