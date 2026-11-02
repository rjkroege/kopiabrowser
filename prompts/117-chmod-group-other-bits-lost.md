---
id: 117
title: "A chmod on the mount stores only the owner's bits: chmod 755 on a 0644 file is snapshotted as 0744"
status: done
priority: medium
type: bug
created: 2026-10-31
updated: 2026-11-02
tags: [permissions, mode, fileprovider, fidelity, prompts-111, prompts-112]
---

## Decision (the user, 2026-11-02): option 3, narrow

A `chmod` stores the owner's bits and zeroes group, other and the special bits:
`chmod 755` stores `0700`. This replaces the Goal below, rule (b), the guard and
the mirror-execute rule, whose code is removed. "Research", "Design", the tables
and the checklist below describe that abandoned rule. A new file still gets the
022 guess (`0644`, or `0755` when executable).

"For files owned by me" needs no check. Every file that syncs is one
fileproviderd, running as the user, can open, and a `chmod` event needs that too.

Facts that changed the picture:
- Eviction keeps the inode, so it keeps the mode. Earlier text saying fileproviderd
  "makes up" group and other after Remove Download is wrong.
- A file arriving from the provider gets a placeholder inode with owner bits only,
  when its parent is listed (`0644` shows as `-rw-------`). Kopia keeps `0644`.
- Reads and in-place writes change neither mode. A save that replaces the file
  takes the new file's mode on disk; the stored mode stays. Measured 2026-11-02.
- Unmeasured: the raw `fileSystemFlags` integer, and whether a chmod that leaves
  the owner's bits alone (`chmod 640` on `0644`) sends any event.

**`chown`, live on `debugexercise`, 2026-11-02:**
- `chgrp everyone zz`: no event, disk changed, stored entry and snapshot unchanged.
  Lost on a remount, since the file is rebuilt with the user's group.
- `chown root zz` without root: `Operation not permitted`.
- The user's `chown` of `piddle` (with privileges): fileproviderd's
  `fetch-metadata` failed with `POSIX 13 Permission denied`, `cannotOpenByHandle`,
  retried with growing delays (13:24:29 to 13:25:03). The extension heard nothing.
  Finder showed the problem. With the owner restored, the errors stopped:
  `errors: 0`, `stream reset: no`, and a new file synced.
- Not measured: whether other files keep syncing while one is chowned away.

## Goal

A permission change made on the mount should reach the snapshot as the
mode the user set, as far as FileProvider allows. The common case,
`chmod +x` / `chmod 755` on a `0644` file, must store `0755`, not `0744`.

## Context

**Seen live, 2026-10-31** (112 Task 9, release 43ccc667, domain `making`,
clone `_drafts/supragenius-hybrid-74d`):
- `chmod 755 BlotApp.h` (it was `0644`).
- fileproviderd sent `modifyItem fields=256` (fileSystemFlags). The item's
  version mode went from 420 to 484, that is `0644` to `0744`.
- Snapshot `kf09500020f3c3f7d90fc9113d7b96266` has `BlotApp.h` as
  `-rwxr--r--` (`kopia ls -l`).
- After Remove Download and a re-read, the mount shows `-rwxr-xr-x`.
  fileproviderd makes up the group and other bits itself, so the mount looks
  right while the snapshot is wrong. The difference only shows in a restore
  outside the mount, or in another client.

so: a BlotApp.h should be 0644 yes? So... adding exec perms seems wrong.

**Why.** FileProvider can express only the owner's bits
(`NSFileProviderFileSystemFlags`: `.userReadable`, `.userWritable`,
`.userExecutable`). 112 Task 6 / prompts/111 chose: take the owner's bits
from FileProvider and keep the group/other bits already stored
(`withUserBits` and `modeForUserBits` in `gokopiafp/session/ops.go`, Swift
`userMode` in `Extension.swift` `applyMetadata`). That never invents bits,
but `chmod 755` comes out as `0744`.

What the extension can and cannot know:
- It sees the owner's bits change. It never sees the group/other bits the
  user typed.

I think that setting group/other bits to 0 is probably fine.

- On the local disk the file really is `0755`. fileproviderd hands us the
  template, not the file. 

What do you mean by "hands us the template"? 

A `createItem` with contents does give a content
  URL whose mode could be read (check whether it is the user's mode or
  fileproviderd's copy), but a `modifyItem` with only `fileSystemFlags`
  changed has no URL.

confirm: we get a url on a file create?
confirm: we get a url on a file move/rename?
confirm we get a file id on setting attributes?

so: we can store the url (or inode) in the database? and then lookup the inode from the oid and then the perms? Maybe the oid is the inode? see findingFilePathFromInodemacOS.md in this directory.

then always possible to know the real permissions. 



## Task

1. **Check what is knowable.** On a scratch domain:

just continue to use debugexercise

   - `chmod 755`, `750`, `700`, `600`, `644`, `a-x` on a `0644` and a `0755`
     file;
   - `touch`/create with a umask of `022` and of `077`.
   Record for each what fileproviderd sends (fields, flags) and what is
   stored. Also check whether the extension can read the real mode of the
   item's file on the local disk (the user-visible path, through
   `NSFileProviderManager`), which would make this exact.
2. **Pick a rule, with the user.** Candidates:
   - a. **Mirror execute:** when the owner's execute bit turns on, also set
     execute for group and other where they have read; when it turns off,
     clear it for all. `0644` + `chmod +x` → `0755`; `0640` → `0750`;
     `0600` → `0700`. That matches `chmod +x` under a `022` umask, which is
     the common case. It can't express `chmod 744` or `chmod 711`.

just 0-out the group and world perms. Seems simpler.

   - b. **Read the real mode** from the local file, if step 1 shows it can
     be done. Exact, but costs a stat per permission change and needs the
     path.
   - c. **Keep today's rule** and document it (design.md Q5 "Limits").
   Recommendation: b if step 1 shows the mode can be read, otherwise a.

   **Decision: user chose (b), 2026-10-31** ("agree. prefer (b)"), with (a)
   as the fallback when the real mode can't be read. See "Design" below.

see above: adjusted decision.

3. Implement it in Go (`withUserBits`/`modeForUserBits`). Test the table
   from step 1 in `session/metadata_test.go`. (Revised for (b): Swift also
   sends the stat'ed mode, `diskMode`, when it has one; see "Design".)
4. Live: repeat the `chmod 755 BlotApp.h` case; `kopia ls -l` must show
   `-rwxr-xr-x`.

## Research: can the extension read the real mode? (2026-10-31)

Desk research only (SDK headers, Apple docs, forums); nothing run live yet.
Short answer: **probably yes for a `modifyItem`, through
`getUserVisibleURL`; for a `createItem`, through the content URL, if that
file carries the user's mode.** Both need the live check below.

- **`NSFileProviderManager.getUserVisibleURL(for:completionHandler:)`**
  (`FileProvider.framework/Headers/NSFileProviderManager.h`, SDK of this
  Mac): "Return the security scoped URL to the user visible location for an
  item identifier. ... Before accessing the content of the returned URL, the
  caller must call `startAccessingSecurityScopedResource` ... The returned
  URL grants read-write access to the user visible location". And: "On iOS,
  for replicated domains, the extension process will never be granted access
  to the user visible location, this function will always fail with
  `NSFileReadNoPermissionError`." The restriction is stated for iOS only,
  which implies the macOS extension does get a usable, security-scoped URL.
  The sandbox otherwise has no access to `~/Library/CloudStorage`
  (`app/Provider/Provider*.entitlements`: sandbox, App Group, Keychain,
  network client, and in debug only a `/tmp/kopiabrowser-testrepo/`
  exception).
- The header also says to use file coordination to read *content* or list
  children. A `lstat` reads neither, and a coordinated read from inside the
  extension could call back into the extension, so the code does not
  coordinate.
- Identifiers: an Apple engineer on the forums says the identifier must be
  one the system got from a completion handler or an enumerator, not an
  `itemTemplate`'s ([thread 719294](https://developer.apple.com/forums/thread/719294)).
  So the route works for `modifyItem` (the item has our ID) and not for
  `createItem` (the template has fileproviderd's temporary ID).
- Security scope: forum threads where a URL from `getUserVisibleURL` failed
  until wrapped in `startAccessingSecurityScopedResource`
  ([681690](https://developer.apple.com/forums/thread/681690)), and an
  entitlement/signing failure from a FileProvider UI extension
  ([750299](https://developer.apple.com/forums/thread/750299)). None of them
  is about the replicated extension stat'ing its own item, and none mentions
  a deadlock. The app already uses the call (`PutBackView.swift`,
  `FileRootedPutBack.swift`), for `.rootContainer` only.
- **`modifyItem` with only `.fileSystemFlags`** gets no content URL
  (`newContents` is nil). The only other source of the item's mode is the
  user-visible file.
- **`createItem` content URL:** the header says "The file at `url` is owned
  by the system and is unlinked after the completion handler is called." It
  does not say whether it is the user's file or fileproviderd's copy. A
  clone (`clonefile`) keeps the mode, so it probably carries the creator's
  umask, but that is unmeasured. Folders arrive with no URL.
- `NSFileProviderFileSystemFlags` has only `userExecutable`,
  `userReadable`, `userWritable`, `hidden`, `pathExtensionHidden`
  (`NSFileProviderItem.h`): nothing for group/other.

summarize the above section


Risks to check live: `getUserVisibleURL` called while fileproviderd waits on
the same item's `modifyItem` (bounded by a 2 s timeout, then rule (a)); the
security scope from inside the extension; and whether the mode on disk is
already the new one when `modifyItem` arrives (it should be: fileproviderd
saw the change on disk).

## Design (implemented 2026-10-31, unverified live)

**Go API.** Both `item.create` and `item.modify` take a new optional
`diskMode` (the stat'ed permission bits, `0o7777`) next to `userMode` (the
owner's bits from `fileSystemFlags`). Swift sends `diskMode` when it could
stat the file and leaves it out otherwise; the rule lives in Go
(`chmodMode`, `createMode`, `withUserBits` in `session/ops.go`) so it is
unit-tested there and Swift stays a thin stat. The existing `mode` field
(an explicit full mode, used by tests) is unchanged and still wins. A new
field rather than reusing `mode`: `mode` means "set exactly this", and 0
means absent, while the stat'ed mode is evidence that Go weighs against the
stored mode (the guard below).

**Rule for `item.modify`** (`chmodMode(stored, userMode, diskMode)`):

- **(b) with `diskMode`:** group/other and setuid/setgid/sticky come from the
  disk; the owner's bits stay `userMode`'s, so the returned item agrees with
  the flags fileproviderd sent (no flag ping-pong).

- **Guard:** an item fileproviderd wrote from a snapshot shows only its
  owner bits on disk (`0644` as `-rw-------`, 112 Task 9). A disk mode with
  no group/other bits is therefore as likely fileproviderd's rendering as
  the user's choice. If the disk has none and the stored mode has some, the
  disk's group/other are ignored and (a) applies. Without this, a
  `chmod u+x` on a remounted `0644` file would store `0700`.

- **(a) fallback, "mirror execute"** (no `diskMode`, or the guard): replace
  the owner's bits; if the owner's x turns on, set x for group/other where
  they have r; if it turns off, clear x for all; otherwise keep group/other.

- **Limits:** with the guard, `chmod 600`/`700`/`go-rwx` on a file stored
  with group/other bits keeps them (`0644` + `chmod 700` → `0755`). A change
  to group/other alone is stored only if fileproviderd sends a `modifyItem`
  for it at all (unknown). `chmod 000` can't be stored (mode 0 means
  "unchanged").

**Rule for `item.create`** (`createMode(userMode, diskMode)`): the content
file's mode, owner bits from `userMode`; no guard (nothing stored). Without
it (folders, symlinks, a failed stat), the old 022 guess (`modeForUserBits`):
a folder made under umask 077 is stored `0755`.

**Table** (`TestChmodModeTable`, `TestCreateModeTable`,
`TestItemOpsDiskMode` in `session/metadata_test.go`; the file's disk shows
its real mode unless noted):

| stored | chmod | (a) owner bits only | (b) with disk mode |
|---|---|---|---|
| 0644 | 755 | 0755 | 0755 |
| 0644 | 750 | 0755 | 0750 |
| 0644 | 700 | 0755 | 0755 (guard) |
| 0644 | 600 | 0644 | 0644 (guard) |
| 0644 | 644 / a-x | 0644 | 0644 |
| 0755 | 755 | 0755 | 0755 |
| 0755 | 750 | 0755 | 0750 |
| 0755 | 700 | 0755 | 0755 (guard) |
| 0755 | 600 | 0644 | 0644 (guard) |
| 0755 | 644 / a-x | 0644 | 0644 |
| 0644, disk `-rw-------` | 755 | 0755 | 0755 |
| 0644, disk `-rw-------` | u+x | 0755 | 0755 (guard) |
| 0644 | 711 / 744 | 0755 | 0711 / 0744 |
| 0700 | 600 | 0600 | 0600 |

| create | (a) no disk mode | (b) content file's mode |
|---|---|---|
| file, umask 022 | 0644 | 0644 |
| file, umask 077 | 0644 | 0600 |
| script `0755`/`0700` | 0755 | 0755 / 0700 |
| folder, any umask | 0755 | (no file) 0755 |

**Swift** (needs a compile; nothing built here):
- `app/KopiaExtension/DomainSession.swift`: `diskMode: UInt32?` on
  `CreateArgs` and `ModifyArgs`.
- `app/KopiaExtension/Extension.swift`: `Extension.diskMode(at:)` (an
  `lstat`, nil for a symlink); `userVisibleDiskMode(for:timeout:)`
  (`getUserVisibleURL`, security scope, `lstat`, 2 s semaphore timeout, logs
  failures). `createItem` stats its content URL; `modifyItem` calls
  `userVisibleDiskMode` when `changedFields` has `.fileSystemFlags`. Both
  log `createItem mode`/`modifyItem mode ... user=... disk=...`; Go logs
  `item.modify mode: ... stored=... user=... disk=... new=...`.
- The snippet typechecks standalone (`swiftc -typecheck`, Swift 5 mode as
  the project); the project itself was not compiled.

## Live verification checklist (for the coordinator)

On a scratch read-write domain, with the new build. Watch
`/usr/bin/log stream --info --predicate 'subsystem == "org.liqui.kopiabrowser"'`
(or the extension log) for `modifyItem mode` / `createItem mode` lines, and
the Go log for `item.modify mode:`.

1. **The reported case:** `chmod 755 BlotApp.h` (a `0644` file). Expect
   `modifyItem fields=256`, `modifyItem mode ... user=700 disk=755`, Go
   `new=0755`. After the next snapshot, `/usr/local/bin/kopia ls -l` shows
   `-rwxr-xr-x` for it.
2. **`getUserVisibleURL` works from the extension:** no
   `userVisibleDiskMode ... failed`/`timed out` lines; note the
   `modifyItem` elapsed_ms (one XPC + one lstat). If it fails, record the
   error; the result is then rule (a) (`chmod 755` still gives `0755`).
3. **The table** on a `0644` and a `0755` file (locally created, so the disk
   shows the real mode): `chmod 755`, `750`, `700`, `600`, `644`, `a-x`.
   For each record whether fileproviderd sends a `modifyItem` at all (and
   `fields`), the `user=`/`disk=` values, and `kopia ls -l` after the
   snapshot; compare with the table above. Note especially whether a
   group/other-only change (`chmod 750` on `0755`, `chmod 600` on `0644`)
   produces any `modifyItem`.
4. **A remounted (faulted-in) file** showing `-rw-------`: `chmod u+x` must
   store `0755` (guard), `chmod 755` `0755`.
5. **Create:** `(umask 022; touch a22)` and `(umask 077; touch a77)`, plus
   `(umask 077; mkdir d77)`. Expect `createItem mode ... disk=644` / `600`
   and stored `0644` / `0600`; the folder `0755` (no file). If `disk=` for
   a77 is not `600`, the content URL is fileproviderd's copy, not the
   user's: then stop sending `diskMode` on create (keep it on modify) and
   record it here.

## Acceptance criteria

- `chmod 755` on a `0644` file on the mount is snapshotted as `0700` (the
  2026-11-02 decision). Done, live-verified 2026-11-02.
- The chosen rule and its limits are written in design.md Q5 "Limits".
- Tests cover the step 1 table.

## Live result (2026-11-02, closed)

Release 90c427d4 from `dist/export`, `debugexercise` (a slice of
`rjkroege@adaskin:/a`) mounted r/w:
- `echo x > r117`: the disk shows `-rw-r--r--`. The debounced snapshot
  (`kdaa1b75…`, manifest `bde93f4b…`) stores `-rw-r--r--`.
- `chmod 755 r117`: the disk shows `-rwxr-xr-x`. fileproviderd sent one
  `modifyItem fields=256` (2 ms). The next snapshot (`keaf1747…`, manifest
  `46ca0eb9…`) stores `-rwx------`, as decided. Same content object, so only
  the mode changed.

`r117` is left in `/a`'s snapshots with the `hl116` files, for the user's
cleanup.

## Notes

- Related: prompts/111 (permissions lost in the mount, fixed by 112 for the
  owner's bits), prompts/112 Task 6.
