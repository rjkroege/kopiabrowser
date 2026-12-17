---
id: 197
title: "Finder extension: restore the selected items from a KopiaBrowser mount to an ordinary folder, at full kopia restore speed"
status: open
priority: medium
type: feature
created: 2026-12-17
updated: 2026-12-17
tags: [finder, restore, performance, custom-action, sandbox]
related: [063, 112, 113, 118, 128, 139, 193, 198]
---

# Restore a Finder selection to a folder outside the mount

## Goal

> **User (2026-12-17):** a finder extension that can do a full-speed kopia
> restore of a selected item in the KopiaBrowser to the not-in-KopiaBrowser
> filesystem.

Select files or folders in a KopiaBrowser mount, choose "Restore To…",
pick an ordinary folder, and have kopia write the content straight there.
Nothing is downloaded into the mount on the way.

## Context

**Why not drag the item out of the mount?** Finder's copy makes
fileproviderd download every file into the mount first, then copies it.
That goes through fileproviderd's 8 fetches at a time (128), enumerates
every folder on the way, and leaves the downloaded copies in the mount
until they are evicted. A direct restore does none of this.

**What exists:**

- `Repo.Materialize` (`gokopiafp/materialize.go`; 113) already restores an
  item's subtree with kopia's `restore.Entry` into a directory, from the
  overlay (the snapshot plus edits not yet committed). It is cancellable
  (190). Today only `package.materialize` uses it.
- Custom actions in the Finder context menu are declared in
  `app/Provider/Info.plist` and handled by `Extension.performAction`.
- `--audit-subtree <path>` and similar hooks in `KopiaBrowserApp.swift`
  turn a mount path into an item and domain (`ActionHook`, `PutBackXPC`).

**What "full speed" means (128, 2026-11-13).** On a 30.2 GB folder,
`kopia restore` took 349 s cold and 34.5 s warm; the app's Download Now
took 265 s and 28.5 s after 128's fix. The app's plain-file path reads
each file with 4 parallel readers; `restore.Entry` uses one reader per
file. So calling `Materialize` as it is may be *slower* than Download Now
for a few large files. 193 (adaptive parallel reads) covers that.

**Known obstacles:**

- **Destination picker.** The Provider is a non-UI extension and can't
  show one. 063 tried a FileProviderUI extension: macOS never offered its
  action (`fileproviderctl evaluate` didn't list it). A Share Extension
  worked but was abandoned because the Share Sheet downloads the folder
  first. The picker should therefore be in the app, as 063 ended up.
- **Sandbox.** The Provider and KopiaWriter can't write to an arbitrary
  folder. Only the app has `files.user-selected.read-write`. 139 hit the
  same wall for FileProvider's temp dir.
- **Who has the store.** Uncommitted edits are in the domain's store,
  which its live session holds locked. The session must resolve the
  overlay, even if another process writes the files.

## Task

1. **Action:** add "Restore To…" to the Provider's custom actions, for
   one or more files or folders, on read-write and pinned domains.
2. **Picker:** the action hands the domain and item identifiers to the
   app, which shows an open panel. Check with a throwaway prototype that
   the Provider can bring the app forward with this request.
3. **Writing.** Decide between these with a prototype:
   - **(a) The session's process restores**, with the app's permission for
     the chosen folder passed over as a security-scoped bookmark. Keeps
     the overlay and kopia cache in one place. Not verified: whether the
     Provider and KopiaWriter can use the app's bookmark.
   - **(b) The app restores** from its own read-only repository
     connection, with the session supplying the merged tree. Certain to
     have write permission; needs a way to hand over the overlay.

   Try (a) first. Don't stage in the App Group and move: the move is a
   full copy when the destination is on another volume.
4. **Large files:** read each file with several readers, sharing 193's
   work if it has landed.
5. **Progress and cancel:** bytes and files done, in the app; Cancel
   stops promptly, including inside a large file.
6. **Existing files:** never overwrite silently. Default to refusing a
   name that exists, with a choice to keep both.
7. **Metadata:** keep modes, times, xattrs, Finder tags and package marks
   as 112 and 113 do. Strip our own `store.PackageTypeXattr`. Check the
   restored files for a quarantine tag (118).

## Acceptance criteria

- Restoring a partly downloaded folder leaves every dataless file in the
  mount dataless, and logs no `fetchContents` for it.
- Cold and warm times are no worse than `kopia restore` of the same folder
  with an equivalent cache state (128's method: both caches cleared before
  a cold run).
- The result matches `kopia restore` in content, modes, times and xattrs.
- An edit not yet committed is in the restored copy.
- Works to an external volume and from a pinned snapshot domain.
- Cancel and a failed file are reported; a partial result is never
  presented as complete.

## Notes

- Shares its restore core with 198 (the CLI). Build that core once,
  whichever issue goes first.
- Open question: is committed content enough for a first version? It would
  remove the overlay hand-over, but the copy could be older than what
  Finder shows, so the UI would have to say so.
