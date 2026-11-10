---
id: 152
title: "item.get (and other ops) on a session that is closing answer not-found, which makes fileproviderd delete the item's disk copy"
status: backlog
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, not-found, session-close, writer, invariants, 120]
---

## Goal

A request that is already running when its session closes must never answer
`not-found`. It must finish first, or fail with a transient code.

## Context

- Found by [[146-fp120-item-builders-item-for]] (120 sub-prompt A, Findings
  "not-found audit" case 3). Invariant I3 in
  [[120-sanity-check-extension-fileproviderd-communication]]: `not-found`
  only ever means "really gone".
- `NSFileProviderReplicatedExtension.h`, `itemForIdentifier`: on
  `noSuchItem` "the system will consider the item has been removed from the
  domain and will attempt to delete it from disk".
- Code:
  - `gokopiafp/store/store.go` `getLocked` turns any `db.View` or decode
    error into "not found".
  - `gokopiafp/session` `withSession` hands out the session pointer without
    counting requests in flight.
  - Close paths: `Extension.invalidate()` and `reopenThroughWriter()` (both
    off `queue`); the writer's SIGTERM close-all (`app/Writer/main.swift`
    ~:212-221); repo.open's "reopened with a different configuration"
    close.
- Also affected: `dir.enumerate`, `content.ensure` and the write ops'
  lookups.

## Task

1. Turn the throwaway reproduction from 146 into a real Go test: take the
   `*Session`, `repo.close` the handle, then `opItemGet` must not answer
   `not-found`.
2. Fix it:
   - Add an in-flight counter (RWMutex or WaitGroup) on Session that
     `close` waits on.
   - `getLocked` reports "store closed" and "read error" as errors distinct
     from "no such record", and the ops map those to a transient code
     (`op-failed`/unreachable), not `not-found`.
3. Check every op that can answer `not-found` from a store lookup.

## Acceptance criteria

- The Go test fails before the fix and passes after, in `make test`
  (with `-race`).
- No op answers `not-found` for a store or read error.
- `design.md` §4 or §5 notes the close ordering.

## Notes

- Not observed live. Read from code, plus a reproduction in a throwaway test.
- Follow the 121/120 rules: failing test first; live check with the user
  before calling it done.
