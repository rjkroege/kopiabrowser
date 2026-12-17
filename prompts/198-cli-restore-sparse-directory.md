---
id: 198
title: "CLI: restore a sparse (partly downloaded) directory from a KopiaBrowser mount to an ordinary folder, at full kopia restore speed"
status: open
priority: medium
type: feature
created: 2026-12-17
updated: 2026-12-17
tags: [cli, restore, performance, dataless]
related: [066, 089, 091, 095, 097, 128, 193, 197, 199]
---

# CLI restore of a sparse mount directory

## Goal

> **User (2026-12-17):** a cli tool that can do this on a sparse directory
> found in a kopia browser tree.

"This" is 197's restore. Given a path inside a KopiaBrowser mount, write
its full content to an ordinary folder straight from the repository:

```
<tool> restore ~/Library/CloudStorage/KopiaBrowser-<name>/<dir> <dest>
```

"Sparse" is read here as a directory where some or all files are dataless
(not downloaded). It doesn't mean files with holes; 180 covers those.

## Context

- `gokopiafp/cmd/materialize` (089) is the nearest tool, but it does the
  opposite: it downloads the files *into* the mount, through
  fileproviderd.
- `kopia restore <manifest>/<path> <dest>` already works if the user looks
  up the snapshot and path by hand. It can't see uncommitted edits.
- `fpdb.Resolve()` and `fpdb.Mounted()` (145) map a mount to its domain.
  Nothing maps a mount path all the way to source, subpath and snapshot
  from the command line: 097 (`--list-domains`) was closed unbuilt.
- A domain can show only part of a source (091), so the mount path must be
  joined to the domain's subpath.

**The main design question is how the tool reaches the repository.** The
connection is only in the Keychain (095), readable only by programs signed
with our access group. The live domain's store is also locked by its
session.

| Option | For | Against |
|---|---|---|
| **A. Ship the tool inside `KopiaBrowser.app`**, signed with our entitlements | One connection; can ask the live session for uncommitted edits | The sandbox may block an arbitrary `<dest>`; needs checking |
| **B. Standalone Go tool** using the `kopia` CLI's own connection | Simple, no sandbox | Needs `kopia` connected to the same repository; committed content only |

Recommendation: A, so that it can share 197's restore core and 199 can use
the same tool. First check with a throwaway prototype that a command-line
program in the bundle can read the Keychain item and write to `<dest>`.

## Task

1. Settle A or B with the prototype above.
2. Map `<path>` to domain, source, subpath and snapshot without listing
   the mount. Never walk the mount: that forces fileproviderd to enumerate
   it.
3. Restore with the core shared with 197.
4. Options: `-n` (report files and bytes only), parallelism, and what to
   do with existing files (refuse by default).
5. Progress on stderr; a distinct exit status for usage errors and for
   incomplete restores. Ctrl-C stops promptly.
6. Document it in `runbook.md` beside 089's section.

## Acceptance criteria

- Restoring a directory with dataless files gives a complete copy, and
  those files are still dataless in the mount afterwards.
- No `fetchContents` is logged for the restored tree.
- Speed is no worse than `kopia restore` of the same tree with an
  equivalent cache state.
- Works for a domain mounted on a subpath and for a pinned domain.
- Uncommitted edits are included, or the tool warns that they exist and
  were left out.
- A path outside any KopiaBrowser mount gives a clear error.

## Notes

- 199 adds scheduled backups to this same tool, so give it subcommands
  from the start.
- The tool's name is undecided.
