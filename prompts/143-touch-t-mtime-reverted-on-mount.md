---
id: 143
title: "touch -t on a mounted file is undone: modifyItem drops a metadata-only modification date"
status: open
priority: medium
type: bug
created: 2026-11-09
updated: 2026-11-09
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
