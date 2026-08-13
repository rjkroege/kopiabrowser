---
id: 015
title: "Keep the store-lock-vs-kopia invariant explicit"
status: done
priority: low
type: refactor
created: 2026-07-14
updated: 2026-08-12
tags: [store, locking, invariant]
---

## Goal

Pin the invariant that the store's mutex and its bbolt transactions are
never held across a kopia call, so a future change can't silently regress
it.

## Context

Identified while diagnosing a stalled upload over a slow network backend
(`rjkroege@adaskin:/a`), where a debounced snapshot hashed 44 files in
~276 s. The store's in-process mutex (`store.Store.mu`) and its bbolt
transactions are never held across a kopia call today: the write path
stages delta content with the mutex released, the drain commits bbolt
batches with it released, and the upload overlay reads the store through
ordinary `Get`/`ChildrenOf`/`TombstonesUnder` calls that each lock/unlock.
The `store` package imports kopia only for `EntryType` constants. This is
what keeps a minutes-long `Upload` from blocking FileProvider-facing store
access.

## Task

- Documented in `design.md` §5.2 ("Lock discipline").
- Add a guard test asserting the `store` package's only kopia dependency is
  the `snapshot` constants import (parse its import set, fail on any other
  `github.com/kopia/kopia/...` import).

## Acceptance criteria

- Guard test exists and fails if a future change adds a kopia-call
  dependency inside the `store` package's lock scope.

## Notes

Risk was assessed as none — documentation plus a static assertion, no
behavior change. Status: all three items in this original backlog
(this, [[016-delta-file-deletion-outside-lock]], and
[[017-separate-read-upload-repo-handles]]) were implemented together,
2026-07-14.
