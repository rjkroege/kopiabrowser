---
id: 016
title: "Move delta-file deletion out of the CommitSnapshot lock"
status: done
priority: low
type: refactor
created: 2026-07-14
updated: 2026-08-12
tags: [store, locking, performance]
---

## Goal

Stop `CommitSnapshot` from holding `store.Store.mu` across per-item
`os.Remove` calls, which briefly blocks FileProvider store reads right
after every snapshot.

## Context

Part of the same performance-improvement backlog as
[[015-store-lock-invariant-explicit]], identified while diagnosing a
stalled upload over a slow network backend. `store.CommitSnapshot` held the
lock across `os.Remove` of released delta content — O(modified) local
filesystem operations, not kopia calls, but the one place non-trivial work
ran under the store mutex.

## Task

Under the lock, apply the metadata updates and collect the paths of delta
files to release; perform the `os.Remove` calls after releasing the mutex.
Deleting delta content strictly after the record no longer references it
preserves the crash-safety ordering (KV may lag, never lead —
`design.md` §5.1); a crash between the metadata commit and the unlinks
leaves orphaned delta files that the open-time reconcile pass already
handles.

## Acceptance criteria

- Reconcile pass still classifies now-unreferenced delta files as
  `orphan`/cleanup rather than re-marking them dirty (confirmed as part of
  the low-risk assessment for this change).

## Notes

Implemented as "the CommitSnapshot delta unlink outside the lock (with a
reconcile `cleanup` result)" — 2026-07-14, alongside
[[015-store-lock-invariant-explicit]] and
[[017-separate-read-upload-repo-handles]].
