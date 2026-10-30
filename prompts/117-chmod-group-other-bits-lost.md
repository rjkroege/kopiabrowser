---
id: 117
title: "A chmod on the mount stores only the owner's bits: chmod 755 on a 0644 file is snapshotted as 0744"
status: backlog
priority: medium
type: bug
created: 2026-10-31
updated: 2026-10-31
tags: [permissions, mode, fileprovider, fidelity, prompts-111, prompts-112]
---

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
- On the local disk the file really is `0755`. fileproviderd hands us the
  template, not the file. A `createItem` with contents does give a content
  URL whose mode could be read (check whether it is the user's mode or
  fileproviderd's copy), but a `modifyItem` with only `fileSystemFlags`
  changed has no URL.

## Task

1. **Check what is knowable.** On a scratch domain:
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
   - b. **Read the real mode** from the local file, if step 1 shows it can
     be done. Exact, but costs a stat per permission change and needs the
     path.
   - c. **Keep today's rule** and document it (design.md Q5 "Limits").
   Recommendation: b if step 1 shows the mode can be read, otherwise a.
3. Implement it in Go (`withUserBits`/`modeForUserBits`), so Swift keeps
   sending only `userMode`. Test the table from step 1 in
   `session/metadata_test.go`.
4. Live: repeat the `chmod 755 BlotApp.h` case; `kopia ls -l` must show
   `-rwxr-xr-x`.

## Acceptance criteria

- `chmod 755` on a `0644` file on the mount is snapshotted as `0755`.
- The chosen rule and its limits are written in design.md Q5 "Limits".
- Tests cover the step 1 table.

## Notes

- Related: prompts/111 (permissions lost in the mount, fixed by 112 for the
  owner's bits), prompts/112 Task 6.
