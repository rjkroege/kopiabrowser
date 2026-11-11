---
id: 143
title: "touch -t on a mounted file is undone: modifyItem drops a metadata-only modification date"
status: done
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-11
tags: [fileprovider, write, metadata, mtime]
related: [080, 112]
---

## Problem

Setting a file's modification date without changing its contents
(`touch -t 202001010000 f`, Finder "set date", `rsync -t`, `cp -p` onto an
existing file) does not stick on a r/w mount. The old date comes back on
disk a moment later, and the next snapshot keeps the old date.

Found in 080 E8 (guest, macOS 27.2, KopiaTest, 60 files): fileproviderd
called `modifyItem fields=192` (`.creationDate` | `.contentModificationDate`,
no `.contents`). We answered with the item as stored, i.e. the old date,
and fileproviderd wrote that back to disk.

## Cause

Two layers drop it:

1. `app/KopiaExtension/Extension.swift`, `modifyItem`: `args.modTime` is
   set only inside `if changedFields.contains(.contents), let path = newContents?.path`.
   A `.contentModificationDate`-only change never reaches Go.
2. `gokopiafp/session/ops.go`, the `item.modify` handler: `a.ModTime` is
   used only together with `a.ContentPath` (`UpdateContent`,
   `replacePackageContents`). With no content path it's ignored.

## Fix

- Swift: pass `item.contentModificationDate` whenever `changedFields`
  contains `.contentModificationDate`, with or without contents.
- Go: when `ModTime` is set and `ContentPath` isn't, update only the
  record's modification time in the store (a metadata-only change that
  marks the item dirty, like the `UserMode`/`Xattrs` paths from 112), so
  the next commit writes the new date.
- `.creationDate`: decide whether we keep birth time for files (113 kept
  it for packages). If not, leave it ignored, but say so in a comment.

## Verify

- Go test: `item.modify` with only `modTime` changes the record's
  modification time and marks it dirty; a later commit's snapshot entry
  has the new time.
- On the guest (runbook §10): `touch -t 202001010000` a materialized file
  on the KopiaTest mount, wait, `stat` it: the date stays. After the
  commit, `kopia snapshot list` / `ls` of the snapshot shows the new date.
  `tools/vm/fpstate-probe.sh rows` shows the item at rest
  (`is_pending 0`), not looping.
- The full runbook §10 list before merging.


## Findings

Fixed by group F of [[164-fp120-decisions-and-followup-fixes]] (decision
5), branch `worktree-agent-a2cdc488706c6015b`: 98589295 (tests first),
ccd8014e (fix). Details of the run also in
[[154-create-mayalreadyexist-without-contents-retries-forever]] Findings.

- **Swift:** `modifyItem` forwards `modTime` whenever
  `.contentModificationDate` is in `changedFields`, with or without
  contents. `stillPendingFields` stays `[]` everywhere (decision 5: never
  a partial pending set); comments say so at both completions.
- **Go:** new `Record.MetaModTime` and `Store.SetModTime`. A date alone is
  local metadata, like a chmod: metadata-modified, not dirty, no delta
  file, content version unchanged. When a record becomes
  metadata-modified, its Mode and Xattrs are seeded from the Base, so the
  Base's xattrs survive. `CommitSnapshot` folds it into the new Base; a
  date set again during the upload stays (MetaGeneration). `UpdateContent`
  clears it (the content brings its own mtime). Setting the Base's own
  date back ends the override. `itemFromRecord`, `withLocalMetadata` and
  the dirty/created overlay nodes report the effective mtime. Works for
  base-backed files, local files and directories.
- **`.creationDate`:** still not stored for plain files (only package
  files keep a birth time, 113). It's answered as stored with nothing
  pending. Live, that doesn't loop (below).
- **Tests:** Go `TestModifyModTimeAloneIsStored` (before:
  `date-only modify answered modTime 2026-11-06 ...; want 2020-01-01`;
  after: passes, including the committed snapshot's mtime), store
  `TestSetModTimeIsLocalMetadata`. Swift
  `testModifyDateAloneIsStored143` (the old strict XCTExpectFailure pin;
  before: `("1600000000.0") is not equal to ("1577836800.0")`; after:
  passes, plus a `[.creationDate, .contentModificationDate]` call with
  nothing pending).
- **Live on the guest (macOS 27.2, KopiaTest, build ccd8014e):**
  `touch -t 202001010000 README.txt` (materialized) and
  `touch -t 202101010000 f143dir/new.txt` (local). The Provider log has
  exactly one `modifyItem start ... fields=192 ... contents=false` per
  touch, never repeated; the writer logs `item.modify modTime ok ...
  changed=true`. `stat` 75 s later still shows 2020-01-01 / 2021-01-01.
  The debounce commit a8ee2817 has `README.txt` 2020-01-01 (same object
  3bd9df8b) and `f143dir/new.txt` 2021-01-01 (`kopia ls -l`).
- **Directories:** no date-only `modifyItem` arrived for a directory in
  the window (mkdir, a child create and a child touch): 0. So a directory
  mtime doesn't trigger extra commits there; a longer Finder session could
  still be worth a look.
- **actionaudit** reports a date-only change as MISSING:
  `SnapshotDiff` compares ObjectIDs only, so a metadata-only change never
  shows in the diff (the same for a chmod). A tool limit, not a lost write.
- Not run: `fpstate-probe.sh rows` (the absence of a second `fields=192`
  showed nothing was looping).
- **Live on the host (2026-11-11, Release c28b6ef0):** the user set a
  file's date with `touch` in a r/w mount and confirmed it kept the
  correct time. Done.
