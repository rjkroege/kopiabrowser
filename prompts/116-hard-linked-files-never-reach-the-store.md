---
id: 116
title: "Files hard-linked into the mount (e.g. a local git clone's .git/objects) never reach the store, so their snapshot is missing them"
status: backlog
priority: high
type: bug
created: 2026-10-31
updated: 2026-10-31
tags: [fileprovider, hard-link, git, data-loss, snapshot, create-item]
---

## Goal

A file that appears in the mount through a hard link must reach the store
and the next snapshot, like any other new file. Or, if FileProvider cannot
report it, the user must be told, and the gap documented. Today such files
silently never get stored: a restore gives a broken tree.

## Context

**Found 2026-10-30** (prompts/115, during the 074 live check on `making`).
- The user ran `git clone` into `_drafts/supragenius-hybrid-74c`, from
  `~/Library/CloudStorage/KopiaBrowser-making/gitz/supragenius_hybrid`, a
  bare repository on the **same mount**.
- The snapshot right after (`k82cb2880c555846424e541af862e7e8b`, source
  `rjkroege@adaskin:/a`, 14:51:36) has
  `_drafts/supragenius-hybrid-74c/.git/objects/` with its 116
  subdirectories (`pack/`, `info/`, `61/`, …), all empty.
- It added 68 files over the previous snapshot. The clone has 232 files; the
  missing 164 are exactly the `.git/objects/*` files.
- fileproviderd's log shows `create-item` for `objects/` and every
  subdirectory, and nothing for any file inside them. There is no error and
  no skip message.
- On the local disk the clone was complete: the objects were there, with
  the source's 2010-11-18 mtimes. A reference clone into `/tmp` (another
  volume, so git copies) has link count 1 and nothing missing.

**Control, 2026-10-31.** The same clone made with `git clone
--no-hardlinks` (`_drafts/supragenius-hybrid-74d`) was stored completely:
snapshot `k47215759cd3c4d82b5a6cff1f3a26917` added all 232 files.

**Likely cause (inferred, not confirmed).** For a local path, `git clone`
hard-links the object files instead of copying them. A new hard link adds a
name to an inode fileproviderd already tracks, and fileproviderd apparently
does not create an item, so it sends no `createItem` for the new name. The
extension is never told, so nothing reaches the store.

**Impact.**
- Anything that hard-links inside the mount loses data in the snapshot,
  with no visible sign: `git clone` from a local path, `cp -l`, `ln`,
  Time-Machine-like tools, package managers that hard-link caches.
- Restoring that snapshot (or the mount on another Mac, or after a reset)
  gives a git repository with no objects.
- The live mount looks fine until the files are evicted.

## Task

1. **Confirm the mechanism on a throwaway domain** (never `making` or `a`;
   kopiabrowser-deployment skill for anything that rebuilds or reloads).
   - `echo x > a; ln a b` inside the mount: does `createItem` arrive for
     `b`? Check fileproviderd's log and the extension's (`--info`).
   - `stat -f %l` link counts before and after.
   - Hard link from outside the mount into it, if the volume allows it
     (it may not: check).
   - `git clone <bare repo on the mount> <dir on the mount>` versus
     `--no-hardlinks`.
   - What happens when the original is deleted, or the link is evicted.
2. **Look for a FileProvider answer.** SDK headers and docs: hard-link
   support in NSFileProviderReplicatedExtension, `NSFileProviderItem`
   link-count or `fileSystemFlags`, any domain option, and what
   fileproviderd logs for a link. Search the Apple Developer Forums.
3. **Pick the remedy with the user.** Candidates:
   - a. If fileproviderd reports links in some way we ignore: handle it
     (store the link as its own file, sharing the content).
   - b. If it never does: detect the gap. On a directory change, compare the
     local directory's listing with the store and import what is missing.
     That is costly, and only possible where the extension can see the
     local tree.
   - c. Document and warn: runbook and design.md Q5 "Limits", and a note
     to use `git clone --no-hardlinks` (or a remote URL) inside the mount.
   - d. An audit tool that lists files present locally but absent from the
     store, for a subtree (related: prompts/045's store-vs-dump audit).
4. Whatever is chosen: a reproduction test where one is possible, and the
   result recorded here.

## Acceptance criteria

- The mechanism is confirmed or refuted, with the evidence written here.
- Either hard-linked files reach the snapshot, or the limit is documented
  (design.md Q5, runbook) with the `--no-hardlinks` advice and a way to
  find affected trees.

## Notes

- Do not run `find` on the mounted domain (it forces full enumeration);
  limit any listing to the test subtree.
- The 2026-10-30 clone `supragenius-hybrid-74c` on `making` is an affected
  tree. It is a disposable test clone.
