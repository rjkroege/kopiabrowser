---
id: 170
title: "A file with no read permission (chmod 200) is reported to fileproviderd as readable"
status: backlog
priority: low
type: bug
created: 2026-11-12
updated: 2026-11-12
tags: [fileprovider, metadata, permissions, 148]
related: [148, 111, 120]
---

## Goal

Either report a no-read file as unreadable, or record the deviation as a
known limit in design.md Q5.

## Context

Found in 148's I6 field table (`fileSystemFlags` row), loose end from the
2026-11-12 triage of 120. `fileSystemFlags` for a file always sets
`.userReadable`; only w/x come from the mode. So `chmod 200` is stored but
answered readable. Same row: directories are always rwx, `chmod 000` keeps
the old mode, `.hidden`/`.pathExtensionHidden` are never stored. None of
these is in design.md Q5 "Limits".

## Task

1. Check what fileproviderd/Finder do with a file answered not-readable
   (can it still be materialized? evicted?) on the guest.
2. Fix if harmless; otherwise add the four deviations to design.md Q5 and
   to tools/fp120-expected.tsv `limits` if fp120 covers them.
