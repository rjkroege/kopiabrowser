---
id: 173
title: "Re-check 072 (r/w mount commits with no edits) and 068 (Put Back UI) now that r/w sessions run in KopiaWriter"
status: backlog
priority: high
type: test
created: 2026-11-12
updated: 2026-11-12
tags: [writer, verify, putback, rw-mount]
related: [072, 068, 124, 088]
---

## Goal

Know whether 072 and 068 still describe current behaviour.

## Context

Both predate 124 (r/w sessions moved into KopiaWriter) and 088. The
2026-11-12 triage found no code change in either but couldn't tell:
- 072: whether mounting a source r/w still dirties the store and commits a
  snapshot with no user edits.
- 068: whether the Put Back UI (`PutBackView.swift`, `PutBackXPC`) still
  works with the writer holding the r/w store.

## Task

On the guest (KopiaTest):
1. 072: mount a source r/w with no edits; wait past the debounce; check
   `kopia snapshot list` for a new snapshot and the store's dirty count.
2. 068: Put Back a file and a folder from a pinned domain into the r/w one;
   check it lands and is committed.
3. Update 072 and 068 with the result (close 072 if no commit happens).

## Update 2026-11-12

- User reports Put Back is currently not working correctly (experiment on the host, 2026-11-12; symptoms not yet recorded). Part 2 is now a bug to diagnose and fix, not a re-check. 068 (UI polish) is blocked on it. Priority raised to high.
- Symptom (user, 2026-11-12): Put Back grafted the selected file, but at an unexpected location in the destination. Suspects: the pathing choice (063's Share-Extension flow grafts at the destination root; same-source Put Back recreates the original path via `tipDirForPath`), or a wrong parent resolved through the writer. Need the expected vs actual path and the writer log lines for the accept.
