---
id: 167
title: "A request whose session was closed under it gets bad-handle, which Swift maps to .notAuthenticated, and the Provider keeps the stale handle"
status: done
priority: medium
type: bug
created: 2026-11-10
updated: 2026-11-16
tags: [error-mapping, session, writer, lifecycle, 164]
---

## Goal

A request that loses its session to a close answers a retryable error, and
the Provider reopens the session on the next request.

a request where? 

> **Answer:** a FileProvider request (enumerate, fetchContents, createItem,
> modifyItem, and so on) that Provider.appex has started for this domain. It
> got the `DomainSession` from `session()` (`Extension.swift:294`, under
> `sessionLock`) and then makes its Go call (`item.modify`, ...) outside the
> lock. Its handle is a number naming a Go session, either in KopiaWriter
> or in-process.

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

when does this happen? between what processes?

> **Answer:** a request took the handle, the session closed, and then the
> request's call arrived. Go answers `bad-handle` ("no session with handle
> N"), and `Extension.swift:1369` maps it to `.notAuthenticated`. There
> are two ways in:
>
> 1. **Within Provider.appex only** (`reopenThroughWriter`,
>    `Extension.swift:209`). The domain was running forced read-only
>    in-process because the writer was down. When the writer comes back,
>    one thread closes the in-process session. Another fileproviderd
>    request thread in the same process still holds that `DomainSession`,
>    and its next call reaches the in-process Go library, where the handle
>    is gone. This happens after every writer outage that a r/w domain
>    survives.
> 2. **KopiaBrowser.app → KopiaWriter, with Provider.appex as the victim.**
>    On domain removal, the app sends `repo.closeDomain`
>    (`KopiaBrowserApp.swift:394` → `WriterClient.closeDomainSession`), and
>    KopiaWriter closes the session (`lifecycle.go:245`). A Provider.appex
>    request still in flight for that domain sends its handle to
>    KopiaWriter, which no longer has it. The domain is being removed, so
>    this one matters less.
>
> In case 1, `reopenThroughWriter` sets `cachedSession = nil` before it
> closes the session. So only the requests already in flight fail, and the
> next request opens a fresh session through the writer. The harm is the
> error code: each in-flight request answers `.notAuthenticated` (sign-in
> needed) when it should answer a retryable error.
>
> In case 2, the Provider really does keep the stale `cachedSession`,
> because nothing tells it the writer closed the session. Every later
> request gets `bad-handle` until the domain's removal tears the Provider
> down.
>
> The title's "keeps the stale handle" is therefore true only for case 2.
> The Task's fix (drop the cache on `bad-handle`, answer
> `.serverUnreachable`) covers both cases.

## Task

On `bad-handle` for the cached handle, drop `cachedSession` and answer
`.serverUnreachable`. Test first (a stand-in transport that answers
`bad-handle`).

## Acceptance criteria

- A Swift test shows `bad-handle` answers `.serverUnreachable` and the next
  request opens a new session.

## Notes

- Swift tests only through `make vm-test-swift ARGS=--fixture`.

## Update 2026-11-16

[[177-bad-handle-maps-to-not-authenticated]] (filed 2026-11-15) was a duplicate and is superseded by this issue. It added:
- Since 152 (`Session.inflight`, ErrClosed), Go removes the session from the table before closing it, so a late request always gets `bad-handle`, never `not-found`.
- A third way in: a `repo.open` that reconfigures the domain (different source, subpath, r/o or manifest) closes the old writer session under the requests still in flight.
- Keep `.notAuthenticated` for `bad-password` and `repo-not-found`. Change only `bad-handle`.
- Verify: the full runbook §10 list before merging.

## Done 2026-11-16

Merged to main d9df0129 (branch fix-167-168, 1ff6deb6), not pushed. The host is not redeployed.
- `KopiaFFI.badHandleHandler` is called on a `bad-handle` answer to a call with a handle, and on `kfp_read` -2 (in-process or through the writer).
- The Extension registers it and calls `sessionClosedUnderUs(handle:transport:)` on every live Extension. That drops `cachedSession` only when both the handle and the transport match, without `repo.close`. It also logs at `.error` and signals the working set.
- `mapError`: `bad-handle` → `.serverUnreachable`. `bad-password` and `repo-not-found` stay `.notAuthenticated`.
- Tests: `testBadHandleMapsToServerUnreachable`, `testBadHandleDropsTheStaleSessionAndTheNextRequestReopens167` (the writer closes the session, the next call is `.serverUnreachable`, and the request after it gets a fresh handle) and `testBadHandleFromAnotherTransportKeepsTheSession167`.
- Gate on 1ff6deb6:
  - `make test` PASS;
  - `make vm-test-swift ARGS=--fixture`: ext 224 tests, 1 skipped, 0 failures; app 94, 0 failures;
  - vm-ui-smoke, vm-package-roundtrip and vm-e2e (accept, write-accept) PASS;
  - vm-fixture.
- Not checked live: no request actually raced a close in a live run.
