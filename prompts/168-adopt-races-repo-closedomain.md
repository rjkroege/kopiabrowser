---
id: 168
title: "Adopting a session in repo.open isn't counted as in flight, so an adopt racing repo.closeDomain can return a handle that is already gone"
status: backlog
priority: low
type: bug
created: 2026-11-10
updated: 2026-11-10
tags: [session, writer, lifecycle, race, 164]
---

## Goal

`repo.open` never returns a handle a concurrent close has removed.

## Context

Found by group E (prompts/152 Findings), not fixed there. See design.md §5
"Close ordering" and gokopiafp/session/lifecycle.go (prompts/156).

- The adopt path in `opRepoOpen` reads the previous session outside
  `Manager.mu`, and the adopt isn't counted as an in-flight request.
- So adopting a session that `repo.closeDomain` is closing can return a
  handle that is already gone. The next request then gets `bad-handle`
  (see 167).
- Only during domain removal.

## Task

Take the adopt decision under `Manager.mu` (or count it with
`Manager.enter`), and fall through to a fresh open when the session is
closing. Test first, racing an adopt against `repo.closeDomain`.

## Acceptance criteria

- The race test fails before and passes after; `go test -race` clean.

## Notes

- Same area as 167; can be one group.
