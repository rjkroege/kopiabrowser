---
id: 129
title: "Run every session in KopiaWriter, including read-only domains, and remove Go from Provider.appex"
status: open
priority: medium
type: refactor
created: 2026-11-07
updated: 2026-12-07
tags: [writer, appex, architecture, read-only, memory]
related: [124, 128]
---

Terms as in design.md §0.

## Goal

On macOS, every session (r/w and r/o) runs in KopiaWriter. Provider.appex
becomes a thin XPC client: it no longer links the Go archive and never
opens a repository itself.

## Why

- 124 put every r/w session in KopiaWriter. The Provider still carries the
  whole Go runtime and kopia (`KopiaExtension.framework`) for the
  in-process path: r/o domains when the writer is down, and the r/w →
  r/o fallback (`Extension.connectWriterIfNeeded`,
  `app/KopiaExtension/Extension.swift:90`).
- Two code paths for one job. 124 B4 already found that r/o domains go
  through the writer whenever it is up, which the design didn't intend.
  This issue makes that the design instead of a bug.
- Each Provider process (one per domain) pays for a Go runtime, its own
  kopia caches and index loads. One process holds them once.

## Blocked on 128

Keep the in-process path until download performance is settled.
[[128-download-now-much-slower-than-kopia-restore]] measures the writer's
read path (XPC copies) against the in-process one (`readbench.sh` with
`WRITER=off`, 124 B4 table). Removing it first loses the control.

## Task (when unblocked)

1. Route r/o sessions through the writer: `repo.open` for every domain;
   decide what a Provider does when the writer is unavailable (an error
   the UI can show, not a silent r/o fallback).
2. Remove the Go archive from the Provider target; Swift-only FFI client.
3. Keep iOS in-process (124 B4: no launch agent there), so the split is
   by platform, not by deleting the Go side outright.
4. Check app size, Provider memory and launch time before/after.
5. Update design.md Q1 and runbook §0.1 ("If it isn't running or isn't
   allowed, every mount is read-only" changes).

## Acceptance

- Provider.appex has no Go symbols (`nm`/`strings` check in the build).
- r/o and r/w domains both log `session opened … via KopiaWriter`.
- Swift tests (`make vm-test-swift`) and a VM live check of a pinned r/o
  domain plus a r/w subdomain.

## Update 2026-11-12

- Still blocked: 128's measurements not made.
- Task 1's starting point moved: 135 (`584a1f71`) makes a r/w-configured Provider retry the writer ~30 s before a forced r/o in-process fallback and reopen through the writer when it answers (`Extension.connectWriterIfNeeded`, now ~line 112, `reopenThroughWriter`). Configured-r/o and pinned domains still keep in-process sessions.

## Update 2026-12-07: unblocked

128 is done (2026-11-13): its measurements were made against the
in-process path and the fix merged, so that path is no longer needed as
the control. The "Task (when unblocked)" list applies. Since then 188
(writer logs its events while detached) and 126 (rebase before commit,
in the writer) landed; re-read `Extension.connectWriterIfNeeded` before
starting.
