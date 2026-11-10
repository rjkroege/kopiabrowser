---
id: 166
title: "A content edit racing BuildOverlay puts an error entry into the snapshot: freezeContent's link fails and the fallback delta path is already gone"
status: backlog
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-10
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
freeze. Fix: on a failed link, re-read the record and link the current
generation; or leave the item out of that commit (it stays dirty). Prefer
the first, so the snapshot has the file.

## Acceptance criteria

- The race test fails before and passes after.
- No snapshot holds an error entry for a file edited during the freeze.

## Notes

- Write-path/snapshot change: actionaudit is required (runbook §9).
