---
id: 166
title: "A content edit racing BuildOverlay puts an error entry into the snapshot: freezeContent's link fails and the fallback delta path is already gone"
status: done
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-11
tags: [snapshot, overlay, delta, freeze, race, 164]
---

## Goal

A snapshot taken while a file is being edited holds either the old or the
new content of that file, never an error entry.

## Context

Found by group C (prompts/164) in the guest fp120 run
`fp120-20261110T233112Z`; not caused by C's change. See design.md §5.2
"Editing a file while its snapshot is uploading" (BuildOverlay freezes each
dirty file by hard-linking its delta file into staging).

- `append.txt` (i42) was created at 15:31:43 as `delta/i42.1`. Snapshot Now
  at 15:31:46 logged it going into the upload at gen 1. The append's
  `item.modify content ok` landed in the same second and replaced the file
  with `i42.2`.
- Manifest `40339cc5…` holds an error entry: `unable to open file: opening
  delta content for "append.txt": open …/delta/i42.1: no such file or
  directory`. The commit skipped i42 ("not found among siblings"); the next
  commit (`551b7169…`) has the right 8 bytes. No edit is lost, but one
  snapshot lacks the file, and actionaudit reports it MISSING.
- Likely cause: `freezeContent`'s hard link fails because `UpdateContent`
  unlinked `i42.1` after `ModifiedRecords` was read, and the fallback to the
  live delta path finds the file gone.

## Task

Write a failing Go test that races `UpdateContent` against `BuildOverlay`'s
freeze. Fix (the user's choice, 2026-11-11, see Answers): make the hard
links while holding the store lock. A store method walks the modified
records and links each dirty file's current delta file into staging before
it releases `s.mu`, so `UpdateContent`'s unlink of the old generation can't
run in between. `captured[id]` is the generation that was linked. Measure
the lock hold time with many dirty files; fall back to "re-read the record
and link the current generation" only if it is too slow.

## Acceptance criteria

- The race test fails before and passes after.
- No snapshot holds an error entry for a file edited during the freeze.

## Notes

- Write-path/snapshot change: actionaudit is required (runbook §9).


---

> BuildOverlay freezes each dirty file by hard-linking its delta file into staging)

why not use clonefile(2)? then it's unchanging in staging?

confirm: 

- i thought that fileprovidered handed the extension a path?
- which process creates the hardlink that you mention
- from the path (in the actual tree?) to the staging?

explain the lifecycle of receiving a modifyItem / createItem request from fileprovider
do not spew. specify precisely but tersely what happens along the way until the overlay is built.

### Answers (2026-11-11)

**Lifecycle of `modifyItem` with `.contents`, for a r/w domain (session in
KopiaWriter):**

1. fileproviderd calls Provider.appex `modifyItem(..., contents: URL)`. The
   URL points at a temp file that fileproviderd owns, not at the file in
   the user's tree. It is valid only until the completion handler runs.
2. `Extension.swift:932` puts `url.path` into `ModifyArgs.contentPath`.
3. `DomainSession.modifyItem` → `stageContent` →
   `WriterClient.stageForWriter` (`WriterClient.swift:234`) clonefile()s
   that temp file to `<AppGroup>/writer-incoming/<uuid>`, and copies it if
   the clone fails. The sandboxed writer can't read fileproviderd's temp
   dir.
4. XPC `item.modify` goes to KopiaWriter, where `session/ops.go:1549` opens
   the staged file and calls `store.UpdateContent`.
5. `UpdateContent` (`store/store.go:1611`):
   - Under `s.mu`, it reads the record and computes `gen = g+1`, then
     releases the lock.
   - `writeContent` copies the staged file into `delta/<id>.<g+1>` (with
     io.Copy and fsync).
   - Under `s.mu` again, it sets `ContentFile=<id>.<g+1>`, `Generation`,
     `Dirty`, `Size` and `ModTime`, puts the record into bbolt, and unlinks
     `delta/<id>.<g>`.
6. The writer replies. Swift deletes the `writer-incoming` file and calls
   the completion handler.

if we error in the completion handler, fileproviderd tries again?

7. Later, a snapshot (debounce or Snapshot Now) runs in KopiaWriter.
   `BuildOverlay` (`overlay.go:98`) calls `ModifiedRecords()`, which takes
   a copy of the dirty records; the store lock isn't held after that call.
   For each dirty file, `freezeContent` (`overlay.go:199`) calls
   `os.Link(delta/<id>.<g>, staging/<ns>/<id>)`. If the link fails, it
   falls back to the delta path. The uploader then reads that path.

`createItem` is the same through step 4. Go then calls `store.CreateFile`,
which writes `delta/<id>.1` the same way (`store.go:1475`) but has no old
generation to unlink.

**Your three confirms:**

- **fileproviderd hands the extension a path?** Yes, a URL to its own temp
  copy (step 1). Nothing ever links or reads from the user's tree. Go only
  ever sees the clone in `writer-incoming`, and copies its bytes into
  `delta/`.
- **Which process creates the hard link?** KopiaWriter, the process that
  hosts the session and runs the snapshot. If the writer is unavailable the
  session runs in-process in Provider.appex, but then it is forced
  read-only and never snapshots.
- **Linked from where to where?** Both ends are inside the session's state
  directory: `<stateDir>/…/delta/<id>.<gen>` →
  `<stateDir>/…/staging/<unixnano>/<id>` (`stagingRoot` = sibling of
  `delta`). Neither end is in the user's tree.

**Why not clonefile(2)?** A clone wouldn't fix this race:

- A delta file is write-once. Every content change writes a new name
  (`<id>.<gen+1>`) and never rewrites an old one, so the staged copy can't
  change under the upload. The only thing that can happen to the source is
  an unlink, and both a hard link and a clone survive an unlink once they
  exist.
- The 166 race is that the source is already unlinked before the
  link/clone call. Between `ModifiedRecords()` and `os.Link`, a racing
  `UpdateContent` swaps to `<id>.<g+1>` and unlinks `<id>.<g>`. clonefile
  gets the same ENOENT.
- A hard link is also cheaper: no new inode, and no copy-on-write
  bookkeeping.

So the fix is about ordering, not the copy primitive. One of:

- On a link failure, re-read the record and link the current generation
  (the Task's preferred fix; `captured[id]` must then hold the new gen).
- Or do the links while holding the store lock, through a store method
  that walks the modified records and links each one before releasing
  `s.mu`, so `UpdateContent`'s unlink can't run in between.

Do this second one.

The second closes the window outright. I'd pick it unless holding `s.mu`
across N link() calls proves too slow.

## Result (2026-11-11)

Fixed on branch `fix-166-169` (a5c5e289):

- `Store.LinkContent` re-reads the record and hard-links its current delta
  file into staging while holding `s.mu`, which `UpdateContent`'s
  swap-and-unlink also holds.
- `freezeContent` freezes and captures whatever generation was linked, and
  logs `[snapshot] freeze: … froze gen N (was M)` when an edit landed in
  between.
- The lock is held per item, for a single link(), so a snapshot with many
  dirty files doesn't hold it long.

Tests and gate:

- Red/green: `TestSnapshotFreezeSurvivesEditBeforeTheLink`. Through
  `freezeLinkHook`, it reproduced the guest's "commit skip (not found
  among siblings)" before the fix.
- The §10 gate on the branch build passes.
- actionaudit over the fp120 window: 0 UNEXPLAINED, 0 MISMATCH, and the
  same 19 known MISSING as the 164 final gate.
