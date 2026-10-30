---
id: 111
title: "POSIX permissions are lost in the mount: everything shows 0600/0700"
status: done
priority: medium
type: bug
created: 2026-10-15
updated: 2026-10-31
tags: [permissions, mode, fileprovider, fidelity, resume]
---

> **Done 2026-10-31 by prompts/112, within FileProvider's limit** (live check on
> `making`, release 43ccc667). kopia now keeps and restores the full mode,
> and the mount shows the owner's real bits, execute included
> (`BlotApp.h` `-rwx------`). Group/other cannot be expressed through
> FileProvider: an item that came from a snapshot shows them empty
> (`0644` shows as `-rw-------`). A `chmod` stores only the owner's change
> (`chmod 755` on `0644` stores `0744`): prompts/117. Limits: design.md Q5.

> **Folded into prompts/112 (2026-10-29).** The fix is planned and tracked
> there (branch `112-adopt-kopia-fork-with-xattrs`); the findings and notes
> below still apply. Close this file when 112 is done.

## Goal

Files and directories in a mounted domain should show the permission bits
kopia recorded for them (e.g. `0644`, `0755`, executable bits), and permission
changes made in the mount should reach the next snapshot.

## What was seen (2026-10-15, domain `making`)

- In `_drafts/supragenius-hybrid-74b` (a `git clone` made through the mount at
  11:41, then unmounted and mounted again at 12:30 as a new domain), every
  file shows `-rw-------` and every directory `drwx------`, whether
  downloaded or dataless. Examples: `BlotApp.m`, `Blot.xcodeproj`,
  `English.lproj/MainMenu.nib/classes.nib`.
- kopia and the store have the right modes: the snapshot DirEntry for
  `classes.nib` has `"mode":"0644"`, and the package directory `"mode":"0755"`
  (`kvdump -item` on a copy of the new domain's `store.bbolt`).
- So the loss is between the store and the file on disk, not in kopia.
- This clone has no executable files (`git ls-files -s` shows no `100755`), so
  the executable-bit case was not seen; it needs a test.

## What the code shows (not yet confirmed live)

**Downloading (kopia → disk):** the mode never reaches fileproviderd.
- `FFIItem` (`app/KopiaExtension/KopiaFFI.swift`) has no mode field, and Go's
  `session.Item` (`gokopiafp/session/ops.go`) sends none.
- `Item` (`app/KopiaExtension/Item.swift`) does not implement
  `fileSystemFlags`. FileProvider can only express user read/write/execute
  and hidden there (`.userReadable`, `.userWritable`, `.userExecutable`,
  `.hidden`), so group/other bits cannot be expressed at all.
- Likely result: fileproviderd falls back to user-only `0600`/`0700`.
- `package.materialize` writes package files with the stored mode
  (`gokopiafp/session/package.go` `materializeFile`), but fileproviderd may
  still apply its own permissions to the result.

**Uploading (disk → kopia):** the local mode mostly does not reach the store.
- `createItem` sends no mode (`DomainSession.CreateArgs`), so Go uses its
  defaults: `0644` for files and `0755` for directories (`opItemCreate`).
  An executable script written into the mount is probably stored as `0644`.
- Exception: files inside a package are imported with their on-disk mode
  (`importTree` uses `Lstat`), which is why the `.nib` children have `0644`.
- `modifyItem` with `.fileSystemFlags` in the changed fields: check whether
  it is handled at all.

## Resume notes (start here after a restart)

1. **Rules first.** Before any build: `ps aux | grep -i kopiabrowser`, never
   kill the Provider, use `--reload-domains` and check `stream reset: no`
   (see the `kopiabrowser-deployment` skill). Unified log: `/usr/bin/log`,
   never bare `log`. Never `find` recursively on the mount. Read `store.bbolt`
   only from a `cp` copy (`go run ./cmd/kvdump -store <copy> -item <id>`).
2. **State on 2026-10-15:** release build `b4dc84d2` (branch
   `074-package-create-stores-contents`) deployed from `dist/export`;
   `making` mounted as domain state directory
   `domains/4B0DBBE9-02A8-4DD9-8C8F-443F05F3F3A0`. Re-check all of this
   before trusting it.
3. **Confirm the download side:**
   - Pick a file in the mount whose snapshot mode is known (e.g. from
     `kvdump`). Compare `ls -l` on the mount with the snapshot mode.
   - Look at what `fileSystemFlags` fileproviderd reports for it
     (`fileproviderctl dump` item lines show `m:rw-`, `m:rwx`).
   - Prototype: implement `fileSystemFlags` in `Item` from a new `mode` field
     on `FFIItem` (user bits only) and see whether the mount follows. Check
     whether anything can carry group/other bits.
4. **Confirm the upload side:**
   - In a scratch directory in the mount: create a file, `chmod 755` it,
     create a script with `+x`, wait for the snapshot.
   - Check the snapshot modes with `/usr/local/bin/kopia ls -l` (read-only)
     or `kvdump` on a store copy.
   - Check which `modifyItem` changed fields arrive for a `chmod`
     (log `modifyItem` in the extension, or fileproviderd's `update-item ...
     diffs:` in the unified log).
5. **Decide** what fidelity is achievable given FileProvider's user-only
   flags, and record it here (and in prompts/design.md if it becomes a
   design limit).

## Acceptance criteria

1. A file whose snapshot mode is `0755` is executable in the mount.
2. `chmod +x` on a file in the mount reaches the next snapshot.
3. What cannot be preserved (likely group/other bits) is documented, with the
   reason.

## References

- prompts/074 — where this was noticed.
- prompts/110 — the other metadata kopia or the mount loses (package marks,
  xattrs).
- `app/KopiaExtension/Item.swift`, `app/KopiaExtension/KopiaFFI.swift`,
  `app/KopiaExtension/DomainSession.swift`, `gokopiafp/session/ops.go`.
