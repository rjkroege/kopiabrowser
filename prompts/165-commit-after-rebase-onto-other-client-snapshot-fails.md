---
id: 165
title: "A commit after a rebase onto another client's snapshot fails with \"object not found\" and stays stuck: the upload handle isn't refreshed for a whole-kTLD domain"
status: in-progress
priority: high
type: bug
created: 2026-11-10
updated: 2026-11-10
tags: [commit, rebase, upload, repository-handle, second-writer, 164]
---

## Goal

Every commit succeeds after the mutable top has rebased onto a snapshot
another kopia client wrote.

## Context

Found by group B (prompts/164) on the guest while verifying 155;
pre-existing. See design.md §8 "Concurrency" (two repository handles per
session) and Q3 (rebase), and prompts/092 (the subpath refresh).

- Guest control, no moves involved: mount commit `c3df8f32` → kopia CLI
  snapshot `aba7ffa4` adds `c1/ext.txt` → rebase (ext.txt visible) → local
  create `c1/new.txt` → every upload fails `uploading: object not found`.
  The debounce and Snapshot Now both fail until the session reopens.
- Cause: `createsnapshot.go` refreshed the *upload* handle only on the
  subpath path (092). A long-lived KopiaWriter session of a whole-kTLD
  domain never sees the index blobs the other client wrote, so
  `VerifyObject` of a rebased clean entry fails.
- Since 156 sessions outlive their Provider, so they live longer and hit
  this more often. `vm-e2e` misses it: write-accept reattaches with
  `--reset` before writing.

## Task

Refresh both handles before every commit, in one code path for whole-kTLD
and subpath domains. Test first.

## Acceptance criteria

- `TestCommitAfterRebaseOntoAnotherClientsSnapshot` (real fixture, a second
  Manager as the other client) fails before and passes after.
- The guest exercise (moves, external CLI snapshot, rebase, commit) lands a
  commit, and actionaudit over it is clean.

## Notes

- Fix on group B's branch, commit 0b48623d; findings in prompts/155
  "New bugs". The upload handle is used only inside `CreateSnapshot`, under
  `lockSourceCommit`, so a refresh can't race an upload on it.
