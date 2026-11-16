---
id: 177
title: "bad-handle maps to .notAuthenticated, and the Provider keeps the stale handle"
status: superseded
priority: low
type: bug
created: 2026-11-15
updated: 2026-11-16
tags: [fileprovider, error-mapping, session-close, writer]
related: [152, 135]
---

Split from [[152-item-get-on-closing-session-answers-not-found]] (New bugs). Not observed live; found by reading the code.

## Problem

`Extension.mapError` (`app/KopiaExtension/Extension.swift`) maps `bad-handle` together with `bad-password` and `repo-not-found` to `NSFileProviderError(.notAuthenticated)`. That tells fileproviderd the domain needs sign-in, and nothing calls `signalErrorResolved` for it afterwards.

A request gets `bad-handle` when it took the `DomainSession` before the session was closed under it:

- `reopenThroughWriter()` closed the in-process r/o session (in-process r/o → writer);
- `repo.closeDomain` or a reconfigured `repo.open` closed a writer session.

Since 152, Go removes the session from the table first, so a late request gets `bad-handle`, never `not-found`. `bad-handle` isn't "item gone", but it isn't "sign in" either.

- For domain removal it doesn't matter.
- For `reopenThroughWriter` the window is narrow: `cachedSession` is already nil, so the next request reopens.

## Proposal

On `bad-handle` for the cached session's handle, drop `cachedSession` and answer `.serverUnreachable` (transient, retried), not `.notAuthenticated`. Keep `.notAuthenticated` for `bad-password` and `repo-not-found`.

## Verify

- Swift test: a request whose handle was closed answers `.serverUnreachable`, and the next request reopens a session.
- The full runbook §10 list before merging.

## Superseded 2026-11-16

A duplicate of [[167-bad-handle-maps-to-not-authenticated-and-keeps-stale-handle]], which was filed on 2026-11-10 from the same 152 finding. The details found here that weren't in it were copied there. Work it there.
