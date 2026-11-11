---
id: 167
title: "A request whose session was closed under it gets bad-handle, which Swift maps to .notAuthenticated, and the Provider keeps the stale handle"
status: backlog
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-10
tags: [error-mapping, session, writer, lifecycle, 164]
---

## Goal

A request that loses its session to a close answers a retryable error, and
the Provider reopens the session on the next request.

## Context

Found by group E (prompts/152 Findings), not fixed there. See design.md §3-Q1
(KopiaWriter), §5 "Close ordering", and runbook §0.1 and §7 (error codes).

- In Swift, `bad-handle` maps to `NSFileProviderError.notAuthenticated`, and
  the Provider keeps its cached handle.
- It happens to a request that took its session before
  `reopenThroughWriter()` closed the in-process session, or before
  `repo.closeDomain` closed it.
- It isn't "item gone", but it tells fileproviderd the domain needs sign-in,
  and nothing resolves that error.

## Task

On `bad-handle` for the cached handle, drop `cachedSession` and answer
`.serverUnreachable`. Test first (a stand-in transport that answers
`bad-handle`).

## Acceptance criteria

- A Swift test shows `bad-handle` answers `.serverUnreachable` and the next
  request opens a new session.

## Notes

- Swift tests only through `make vm-test-swift ARGS=--fixture`.
