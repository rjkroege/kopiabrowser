---
id: 151
title: "120 sub-prompt Z tooling: fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only"
status: done
priority: high
type: feature
created: 2026-11-09
updated: 2026-11-10
tags: [fileprovider, audit, fpaudit, fpstate, vm, 120]
---

## Goal

Fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompt Z,
  invariant I9, and its restart notes (fpdb/fpstate already exist).
- [[145-fpstate-reconciliation-backlog-tool]] (`gokopiafp/fpdb`,
  `cmd/fpstate`, `consistency.go`), [[122-kvdump-against-live-store-empirical-check]]
  (`cp -c` clone, `Options.Timeout`).
- prompts/113, 116, 117 (live checklists are the model).
- `design.md` §5 Q5 "Limits"; `runbook.md` §0, §2 ("System FileProvider
  machinery", "Hard links"), §3 (KopiaTest), §4, §9, §10;
  `tools/vm/README.md`; the `kopiabrowser-deployment` skill.
- Code: `gokopiafp/cmd/fpstate`, `gokopiafp/fpdb`, `gokopiafp/fswalk`,
  `cmd/linkaudit`, `app/Provider/Info.plist` (actions), `Extension.swift`
  `performAction`.

## Task

1. `tools/fp120-scenario.sh`: Z step 1. The mount root is a parameter;
   default to a guest KopiaTest mount. Never default to debugexercise.
2. The expected-state table, written into this issue before any run.
3. The "Audit Subtree" action plus a read-only `debug.subtree` FFI op,
   writing `$CONTAINER/logs/audit-<ts>.json` with `makeItem` output and the
   materialized/pending enumerators (Z steps 2, 3a).
4. `gokopiafp/cmd/fpaudit`: built on `fpdb` and fpstate's `consistency.go`
   (no parallel joiner), adding the expected-state and `kopia ls` legs (Z
   step 5).
5. **Dry run on a guest KopiaTest domain only**, under the VM token. Record
   the fpaudit output and explain or list every MISMATCH.
6. **Stop.** The host debugexercise run needs a separate go-ahead from the
   user. Never `--add-test-domain` on the host.

## Acceptance criteria

- The scenario script, expected table, action/op and fpaudit, with Go unit
  tests for fpaudit's joins.
- One guest KopiaTest dry run recorded; MISMATCHes listed.
- `runbook.md` documents Audit Subtree and fpaudit; `design.md` Q5 updated
  if limits change.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### What was built (2026-11-09)

- `gokopiafp/fpcheck`: fpstate's `consistency.go` moved out of `cmd/fpstate`
  into a package, with `Index` (fileproviderd rows by ID and inode, the
  reconciliation FS → FP map, store and FP paths) as the one join.
  `Consistency` runs on it; fpstate is unchanged in behaviour (its tests
  pass as they were). Also `ReadStore` (`cp -c` clone, bolt with Timeout),
  `ReadNDJSON`, `Walk`, `SplitIgnored`, `ParseStructural`.
- `debug.subtree` (`gokopiafp/session/subtree.go`): read-only
  `Store.ChildrenOf` walk, each item built as `item.get` builds it
  (`itemFromRecordLive` + `markUploading`); package descendants left out,
  `.git` sentinel included (as `dir.enumerate`), a target inside a
  package lists the package; capped at 100,000 items. `subtree_test.go`.
- "Audit Subtree" action (`app/Provider/Info.plist`, `TRUEPREDICATE`) →
  `Extension.auditSubtree` writes `$CONTAINER/logs/audit-<ts>.json`:
  `makeItem` of every `debug.subtree` item, plus fileproviderd's
  materialized and pending sets from
  `enumeratorForMaterializedItems`/`enumeratorForPendingItems` with our own
  observer. Shell route: the app's `--audit-subtree <path|domain:item>` and
  `--snapshot-now <path|domain:item>` hooks, through the extension's own
  service (`PutBackReceiving` gained `auditSubtree` and `snapshotNow`).
  Swift test `testSubtreeListsItemsAsItemGet`.
- `gokopiafp/cmd/fpaudit`: the eight-leg join (expected, store, audit,
  enum, fp, fs, disk, kopia) by path, per field agree / known-limit /
  MISMATCH, plus fpstate's four-way report and the pending list. Unit tests
  for the joins (`fpaudit_test.go`: agreeing fixture, every MISMATCH kind,
  limits, package descendants, the non-syncing xattr control, the shipped
  table, bplist tags, kopia ls parsing).
- `tools/fp120-scenario.sh` (`run` / `collect` / `all`; default mount the
  guest's KopiaTest, anything else needs `--go-ahead`) and
  `tools/fp120-expected.tsv`.

### Expected final state (written 2026-11-09, before any run)

The same table as `tools/fp120-expected.tsv` (the machine-read copy).
Paths are relative to `T=<mount>/fp120-<date>`. "-" = not compared with
the table (the legs are still compared with each other). Every present row
also expects uploaded = yes, pending = no, no upload/download error.
`owner` is the owner's rwx digit (FileProvider carries only that, Q5).

| path | type | size | owner | mtime | btime | gid | xattrs | tag | symlink | materialized | known limit |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `.` | d | - | 7 | - | - | - | none | none | - | - | |
| `empty.txt` | f | 0 | 6 | - | - | - | none | none | - | yes | |
| `small.txt` | f | 12 | 6 | - | - | - | none | none | - | yes | |
| `big.bin` | f | 20971520 | 6 | - | - | - | none | none | - | yes | |
| `dir` | d | - | 7 | - | - | - | none | none | - | - | |
| `nest`, `nest/a`, `nest/a/b` | d | - | 7 | - | - | - | none | none | - | - | |
| `nest/a/b/leaf.txt` | f | 5 | 6 | - | - | - | none | none | - | yes | |
| `link` | l | - | - | - | - | - | - | - | `small.txt` | - | |
| `Gap151.nib` | pkg | - | - | - | - | - | - | - | - | yes | |
| `tagged.txt` | f | 7 | 6 | - | - | - | none | Red | - | yes | |
| `xattr.txt` | f | 6 | 6 | - | - | - | `com.apple.metadata:kMDItemWhereFroms` | none | - | yes | |
| `exec.sh` (`chmod 755`) | f | 21 | 7 | - | - | - | none | none | - | yes | |
| `mtime.txt` (`touch -m`) | f | 6 | 6 | 2020-01-02T03:04:05Z | - | - | none | none | - | yes | mtime: 143 |
| `btime.txt` (`SetFile -d`) | f | 6 | 6 | - | 2020-01-02T03:04:05Z | - | none | none | - | yes | btime: Q5 (113) |
| `renamed.txt` | f | 8 | 6 | - | - | - | none | none | - | yes | |
| `renamed-old.txt` | absent | | | | | | | | | | |
| `src` | d | - | 7 | - | - | - | none | none | - | - | |
| `src/moved.txt` | absent | | | | | | | | | | |
| `dir/moved.txt` | f | 6 | 6 | - | - | - | none | none | - | yes | |
| `swapA.txt` | f | 3 | 6 | - | - | - | none | none | - | yes | |
| `swapB.txt` | f | 2 | 6 | - | - | - | none | none | - | yes | |
| `swap.tmp` | absent | | | | | | | | | | |
| `doomed.txt` | absent | | | | | | | | | | |
| `doomeddir` and everything under it | absent | | | | | | | | | | |
| `overwrite.txt` | f | 15 | 6 | - | - | - | none | none | - | yes | |
| `append.txt` | f | 8 | 6 | - | - | - | none | none | - | yes | |
| `uploading.bin` (edited during Snapshot Now) | f | 20971525 | 6 | - | - | - | none | none | - | yes | |
| `evict.txt` (evicted, then read) | f | 9 | 6 | - | - | - | none | none | - | yes | |
| `evicted.txt` (evicted) | f | 8 | 6 | - | - | - | none | none | - | no | |
| `hl-src.txt` | f | 10 | 6 | - | - | - | none | none | - | yes | |
| `hl-link.txt` (`ln` to the clean `hl-src.txt`) | f | 10 | 6 | - | - | - | none | none | - | yes | exists: Q5 hard link (116) |
| `chgrp.txt` | f | 6 | 6 | - | - | other group | none | none | - | yes | gid: Q5 chgrp (117) |
| `noxattr.txt` (`org.example.fp120`) | f | 8 | 6 | - | - | - | `org.example.fp120` | none | - | yes | xattrs: Q5 non-syncing (112) |

Not in the table, by design: a package's descendants (fileproviderd knows
the package as one item, 074), and directory versions (fpstate's info-only
`dir-version`, a built-in known limit in fpaudit).

### Guest dry run (2026-11-09/10, KopiaTest, build c71df648 + the fpaudit fixes below)

Guest macOS 27.2 (26B123), `make vm-deploy` (guest revision c71df648,
host Provider and registrations unchanged), `make vm-health` healthy,
`make vm-fixture` (fresh repo and domain), `tools/vm/fpstate-probe.sh
install`, then on the guest `~/Deploy/fp120-scenario.sh -t fp120-dry1 all`.
Never on the host, never debugexercise.

- Every hook worked through the path form (no `domainID:itemID` fallback
  needed): Snapshot Now → `5da61b8c…` (mid-scenario), `ccfa912a…` (the
  edit during the upload), `4ee74ac1…` (final); Audit Subtree →
  `logs/audit-20261110T010154Z.json` (31 materialized, 2 pending), again
  at 01:22:52Z (`audit-late.json`, same 2 pending).
- `fileproviderctl dump`: `stream reset: no`, `reconciliation (38
  entries)`, `errors: 0`.
- `fileproviderctl check -a T -v -P` (FPCK, failed completing, FPCKDomain
  65): disk ↔ FSSnapshot 4/42 (`link-to-readme` and `fp120-dry1/link`:
  `different_document_size`; `hl-src.txt`/`hl-link.txt`:
  `file_has_more_than_one_hardlink`), FSSnapshot ↔ FPSnapshot 8/42 (all
  `different_creation_date`: `big.bin`, `leaf.txt`, `Gap151.nib`,
  `evicted.txt`, `evict.txt`, `hl-src.txt`, `btime.txt`, `mtime.txt`),
  ReconciliationTable 1/42 (`fp:i33` `item_throttled_side_a`, pending error
  `NSFileProviderErrorDomain -1001` after 5 retries).
- Artifacts (host, gitignored): `build/fp120/fp120-dry1/` (expected.tsv,
  audit.json, audit-late.json, kopia-ls.txt, dump.txt, fpck.txt,
  fpaudit2.txt/.json).

The first fpaudit run (inside `collect`) panicked at start: glog, imported
through kopia, already defines `-v` on `flag.CommandLine`. Renamed to
`-all`; `TestFlagsRegister` pins it. Rerun by hand on the collected files,
it gave 49 MISMATCHes, 42 of them from two tool artifacts, fixed before
the final run:
- fileproviderd's materialized and pending set items carry **no item
  version and `isUploaded` false** for every item, clean or not: the
  `enum` leg now compares membership (materialized, pending, errors) only.
- fpcheck's `store-not-fp` / `walk-not-fs` listed `Gap151.nib`'s three
  members: they now skip package descendants (`Index.InsidePackage`,
  `PackagePaths`; `TestPackageDescendantsSkipped`). fpstate gets the fix
  too.

**Final fpaudit** (01:22:39Z, audit from 01:01:54Z): 316 agree, 7
known-limit, **7 MISMATCH**, exit 4. fpstate's four-way report: all 0 but
`dir-version` 3 (info: root, `fp120-dry1`, `dir`). Pending in the domain: 2.

```
.             version  known-limit (145 dir-version)  store=audit=ke2272b5…  fp=k64c019f…
btime.txt     btime    known-limit (Q5, 113)  expected=disk=2020-01-02T03:04:05Z store=none
chgrp.txt     gid      known-limit (Q5, 117)  expected=disk=12 store=0
dir           version  known-limit (145 dir-version)
hl-link.txt   exists   known-limit (Q5, 116)  expected=disk=yes; store/audit/enum/fp/fs/kopia=no
mtime.txt     mtime    known-limit (143)      expected=2020-01-02T03:04:05Z; every leg 2026-11-10T01:00:37Z
noxattr.txt   xattrs   known-limit (Q5, 112)  expected=disk=org.example.fp120 store=audit=none
swapA.txt     size     MISMATCH  expected=disk=3  store=audit=fp=kopia=2
swapA.txt     pending  MISMATCH  enum=yes
swapA.txt     error    MISMATCH  enum="The file already exists in this location."
swapB.txt     size     MISMATCH  expected=disk=2  store=audit=fp=kopia=3
swapB.txt     pending  MISMATCH  enum=yes
tagged.txt    tag      MISMATCH  expected=disk=Red  store=audit=unreadable (not a bplist array)
xattr.txt     xattrs   MISMATCH  expected=disk=com.apple.metadata:kMDItemWhereFroms  store=audit=none
```

Everything else agreed on every leg that sees it: create (0 B to 20 MiB,
nested dirs, the symlink and its target in store, extension, disk and
kopia), the `.nib` package (pkg everywhere, materialized), `chmod 755`
(owner 7 everywhere, kopia `-rwx------` as Q5 says), rename, reparent,
both deletes (no leg has them), overwrite, append, the edit during the
upload (`uploading.bin` 20971525 in the snapshot), eviction
(`evicted.txt` dataless on disk, in FS_snapshot and not in the
materialized set; `evict.txt` back after the read), and all five
known-lossy controls showed exactly their documented limit.

**The MISMATCHes, explained** (three causes):

1. **Name swap deadlocks (`swapA.txt`, `swapB.txt`, 5 rows): new bug.**
   `mv A tmp; mv B A; mv tmp B` reached the extension as one rename, i33
   (`swapA.txt`) → `swapB.txt`, while i32 still held `swapB.txt`. We
   answered `already-exists` → `filenameCollision`; fileproviderd retried
   that same rename 8 times in 22 min (17:00:46, :46, :51, 17:01:02,
   :24, 17:02:07, 17:20:10, 17:22:40) and never sent i32's rename. The
   store, the snapshot and FP_snapshot keep the pre-swap names, the disk
   has the swapped ones, both items stay pending and FPCK reports the
   throttle. A lost user edit until something breaks the cycle. See New
   bugs.
2. **Finder tag stored in fileproviderd's tagData encoding (`tagged.txt`):
   new bug.** The tag was set on disk as the usual bplist array
   (`["Red\n6"]`). fileproviderd sent it as `tagData`, an
   NSKeyedArchiver plist (`$archiver`, keys `v`/`t`), and
   `Item.mergedXattrs` stores tagData verbatim as the
   `com.apple.metadata:_kMDItemUserTags` xattr. After the commit the
   record's Base (the snapshot's DirEntry) holds the archive. Round-tripping
   through fileproviderd works (tagData in, tagData out), but anything that
   writes the xattr from the snapshot (kopia restore, package
   materialization, another client) writes bytes Finder can't read as tags.
   Item.swift's comment assumed tagData == the xattr bytes; only the
   reverse (xattr bytes are valid tagData input) is documented. See New bugs.
3. **A syncing xattr set after creation never arrives (`xattr.txt`):
   finding, proposal.** `xattr -w com.apple.metadata:kMDItemWhereFroms
   fp120` (passes `xattr_preserve_for_intent(SYNC)`) produced no
   `modifyItem` for i26 at all (writer log: only the create at 17:00:35).
   So on macOS 27.2 a plain file's xattr change isn't reported even for a
   syncing name, not just for `org.example.*` as design.md Q5 says. Not
   checked: whether a bplist value (the real `kMDItemWhereFroms` shape) or
   a write before the first upload changes that. Proposal: widen the Q5
   "Limits" bullet once the user agrees; design.md is unchanged here.

Smaller observations, not MISMATCHes:
- Symlinks: FPCK `different_document_size` (disk has the link length,
  FS_snapshot none) on both the fixture's link and ours; the extension
  reports no `documentSize` for `s`. For 149.
- FS ↔ FP `different_creation_date` on 8 files: we never return
  `creationDate` (120 inventory row). For 146/148.
- `evictUbiquitousItem` returned before the file was dataless (`evict.txt`
  not dataless 3 s later); `evicted.txt` was dataless by the audit.
  Eviction is asynchronous; the script now waits up to 60 s for it.

Swift: `make vm-test-swift ARGS=--fixture` on this build: KopiaExtensionTests
173 run, 1 skipped, 0 failures (includes `testSubtreeListsItemsAsItemGet`);
KopiaBrowserTests 91, 0 failures. Then `make vm-fixture`.

### Findings

_(confirmed: test + commit; refuted: evidence; decision: proposal awaiting the user)_

- Z tooling: **done**: fpcheck, debug.subtree, Audit Subtree + hooks,
  fpaudit, scenario, table, plus the dry-run fixes. The guest dry run is
  recorded above. The host debugexercise run is **not** done and needs the
  user's go-ahead.
- 143 (`touch -m` not stored): **reconfirmed** live; every leg agrees on
  the reverted mtime.
- Q5 limits 116 (hard link), 117 (chgrp), 112 (`org.example.*` xattr),
  113 (plain-file birth time): **reconfirmed** on macOS 27.2.
- 145 `dir-version`: **reconfirmed** (root, `fp120-dry1` and `dir` after
  the commits).
- A syncing xattr set after create (`kMDItemWhereFroms`) is never
  reported: **observed**; proposal to widen design.md Q5 (MISMATCH 3
  above).
- fileproviderd's materialized/pending set items carry no version, and
  `isUploaded` is false: **observed**; fpaudit compares membership only.

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_

1. → [[158-name-swap-via-temp-deadlocks-renames]]. **A name swap through a temp name deadlocks the two renames.**
   Repro (guest, KopiaTest): `printf 'A\n' >swapA.txt; printf 'BB\n'
   >swapB.txt`, settle, then `mv swapA.txt swap.tmp; mv swapB.txt
   swapA.txt; mv swap.tmp swapB.txt`. fileproviderd coalesces it into
   "rename i33 → swapB.txt" while i32 still holds that name.
   `opItemModify` returns `already-exists` → `filenameCollision`, and
   fileproviderd retries the same rename forever (8 times in 22 min,
   throttled, -1001) without ever renaming i32. The store and snapshot
   keep the old names, so the contents are swapped relative to the disk.
   Area: 148 (modifyItem answers, I7) / 121. Options: accept the rename by
   parking the colliding sibling under a temporary name until its own
   rename arrives, or check what the header expects of
   `filenameCollision` on a rename (modifyItem error cases). Swaps are
   common (editors' safe-save, `git checkout`). Go test: rename A onto B's
   name before B moves, then B onto A's.
2. → [[159-tagdata-stored-in-archive-encoding]]. **Finder tags are stored in fileproviderd's tagData encoding, not the
   tag xattr's.** `modifyItem` delivers `tagData` as an NSKeyedArchiver
   plist; `Item.mergedXattrs` writes it verbatim as
   `com.apple.metadata:_kMDItemUserTags`, so the committed Base (the
   snapshot) holds the archive. A kopia restore or package
   materialization writes it back as that xattr, which Finder can't read
   as tags. Seen in the store and in the `makeItem` output for
   `tagged.txt`; the restore half is inferred, not run. Fix: convert
   between the two encodings at the boundary, and test on the restore
   path. Area: 148 / 112.
