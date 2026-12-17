---
id: 200
title: "Unmounting a read-only mount still offers the hard-link Loss Check: skip it, there is nothing to lose"
status: open
priority: low
type: enhancement
created: 2026-12-17
updated: 2026-12-17
tags: [unmount, hard-links, read-only, ui]
related: [075, 116, 135]
---

# No hard-link check on read-only mounts

## Goal

> **User (2026-12-17):** stop checking for hard link issues in r/o mounts

Unmounting a read-only mount shouldn't mention, offer or run the hard-link
check.

## Context

The check (116) looks for files with several hard links, because names added
inside a mount never reach the repository and unmounting deletes them. A
read-only mount, live or pinned to an old snapshot, takes no edits, so it
can't have such names. The check only costs time there: it walks every
listed folder in the mount.

**Today (read from the code, not tested):**

- `SnapshotPickerView.swift`: the Unmount dialog always offers "Loss Check
  and Unmount" and "Force Unmount", and its text talks about pending edits
  and hard links, whatever kind of mount it is.
- `ContentView.swift`, switching repositories: `switchCheck.check(...)` gets
  every mounted domain, read-only ones included, and walks them all.
- `BackingCheck.swift`: `BackingProblem.removalNeedsLossCheck` already has
  the right rule (`!config.readOnly && config.pinnedManifestID == nil`), but
  only the "Remove" button of an unavailable mount uses it (075).

## Task

1. Move that rule to one place, such as `DomainConfig.needsLossCheck`, and
   have `removalNeedsLossCheck` use it.
2. **Unmounting a read-only mount:** show a plain confirmation with
   "Unmount" and "Cancel", and no text about edits or hard links.
3. **Switching repositories:** check only the domains that need it. If none
   do, go straight on.
4. Leave read-write mounts as they are.
5. README's hard-link section: say that the check applies to read-write
   mounts.

**Use the configured mode, not the session's.** A read-write mount is served
read-only while KopiaWriter is unavailable
(`DomainSession.isForcedReadOnly`). It may hold hard links made earlier, so
it must still be checked.

## Acceptance criteria

- Unmounting a live read-only or a pinned mount never starts the walk and
  never mentions hard links.
- Switching repositories with only read-only mounts skips the check; with a
  mix, it walks only the read-write ones.
- A read-write mount with a hard-linked file still gets the report, also
  while KopiaWriter is unavailable.
- Unit tests cover the rule and the mixed switch (`UnmountCheckTests`,
  `DomainModelTests`).

## Notes

- To check: changing a mount from read-write to read-only should go through
  an unmount, with the check, before the read-only mount exists. If some path
  changes the mode in place, the new read-only mount could still hold hard
  links.
- "Evict Downloaded Files" also reports files with several hard links. That
  is a report of a failed eviction, not a check, so it stays.
