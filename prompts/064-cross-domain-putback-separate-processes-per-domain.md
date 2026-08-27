---
id: 064
title: "Cross-domain put-back cannot work live: fileproviderd hosts each domain in its own OS process, so Manager.readWriteSibling's in-memory sibling lookup can never find the other domain's session"
status: backlog
priority: high
type: bug
created: 2026-08-27
updated: 2026-08-27
tags: [putback, cross-domain, ipc, fileproviderd, architecture]
---

## Goal

Establish a real cross-process channel (or a different mechanism entirely)
for cross-domain `history.putback` (prompts/054 Task 4), because the
in-memory `Manager.sessions` sibling lookup it currently relies on
(`Manager.readWriteSibling`, `gokopiafp/session/putback.go:179`) can **never**
succeed against the live system: each domain's `Provider.appex` runs as a
**separate OS process**, each with its own independent Go runtime (the
c-archive is statically linked; `gokopiafp/ffi/ffi.go`'s `mgr =
session.NewManager()` is a package-level global, so a fresh process means a
fresh, empty `Manager`). A session opened by one domain's process is
invisible to every other domain's process, permanently — this is not a race,
a timing issue, or something the user can work around by "opening the domain
first."

## Context

Read `prompts/054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree.md`
Task item 4 (the original cross-domain put-back design, which assumed a
shared in-process `Manager`) and
`prompts/062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error.md`
(whose live-verification session this issue was found during — 062's own two
fixes are correct and independently useful, but insufficient: they fixed how
the failure is *reported*, not the fact that the underlying condition this
issue describes is now the **permanent** state for cross-domain put-back, not
a rare edge case). Also read
`prompts/061-single-file-source-put-back-workaround.md` Task 4 in full — it
independently found the **app↔extension** half of this exact same class of
problem ("There is currently no IPC channel of any kind between the app
process and the extension process") but explicitly assumed the
**extension↔extension** case (two domains, both hosted by `Provider.appex`)
was fine: *"opPutBack's existing graft only works because both sides ... are
open in the same OS process (the extension (`Provider.appex`))"*. That
assumption is now disproven by direct live evidence below — 061's Task 4
should be read as the app-side instance of a problem that turns out to be
general, not specific to the app process.

## Live evidence (2026-08-27, during 062's build+reload+live-check session)

After a clean rebuild and reload (confirmed via `fileproviderctl dump`: no
stream reset on either domain, reconciliation counts unchanged), attempting
**Put Back** on a pinned "Archive @ Sep 28, 2024" domain (source
`rjkroege@adaskin:/a`) against its read-write sibling "Archive" (same
source, currently mounted and actively browsed in Finder) failed with
062's new, correctly-surfaced error code:

```
sibling-not-open: no open read-write domain for "rjkroege@adaskin:/a" — open it first
```

The extension log shows why — the two domains are two different processes:

```
extension init for domain 4821046E-BC37-496B-ACAA-5FF4D63EAA4D pid 90173   (Archive @ Sep 28, 2024 — pinned r/o)
extension init for domain 7D1896F0-503C-4C5C-B731-4005D4780EC6 pid 90172   (Archive — r/w)
...
[pid 90173] opened domain Archive @ Sep 28, 2024 at 01:36 handle 1 base c4b532a6c74b36b248f902c8069847f2
[pid 90173] performAction PutBack failed: sibling-not-open: no open read-write domain for "rjkroege@adaskin:/a" — open it first
```

`performAction PutBack` ran inside pid 90173's process. Its `Manager.sessions`
contains exactly one entry — the pinned session it just opened for itself.
The r/w Archive domain's session lives entirely inside pid 90172's separate
address space (confirmed independently opened and actively serving
`item(for:)` requests around the same timestamp) — `readWriteSibling`
(`putback.go:179-190`) iterates `m.sessions` under `m.mu`, which is *this
process's* map, and has no way to observe another process's state at all.
Go's tests never catch this because `TestPutBackGraftsWithoutMaterialization`
et al. call `NewManager()` once and open both the pinned and r/w sessions
against that single shared `Manager` in the same test process — a topology
the real system never has.

This means: **every** cross-domain put-back attempt against two independently
mounted domains will hit this failure, unconditionally, for as long as
fileproviderd keeps assigning each domain its own process (observed
consistently across every reload this session — never once did two domains
share a PID). 062's bug 1 (missing-hierarchy-not-signaled) could not be
live-verified this session as a direct consequence: `opPutBack` fails at the
`readWriteSibling` check (`putback.go:85-88`) before ever reaching
`tipDirForPath`, so the code path bug 1 fixed is currently unreachable in
production regardless of whether it's correct.

## Task

Pick one of the candidate directions 061's Task 4 already sketched for the
app↔extension case (all generalize cleanly to extension↔extension, since the
core problem — two independent Go runtimes, no shared memory, only shared
on-disk state under `$CONTAINER` — is identical in both directions):

1. **Disk-based request/response handoff.** A dedicated bbolt bucket or small
   file under the App Group container that a put-back attempt writes a
   pending-graft record into; the target domain's own already-running
   session notices it the same way it already polls for other things
   (design Q4's 15-minute manifest-poll timer, or a dedicated faster poll
   just for this). Simplest to reason about (no new IPC primitive), but adds
   latency (a real put-back would need to wait for the target's next poll
   tick, or the poll interval needs shortening specifically for this) and a
   new persisted-request lifecycle (pending → applied → acknowledged →
   cleaned up, crash-safe).
2. **XPC between the two extension processes** (or between the app and
   whichever domain owns the destination, unifying with 061's app-triggered
   case). Lower latency, more "correct" for a request/response operation,
   but needs a registered XPC service both processes can discover and
   connect to reliably regardless of which domain happens to be running,
   and its own error-handling/retry story if the target isn't running yet.
3. **Investigate whether `NSFileProviderManager`/`NSFileProviderExtension`
   exposes any public, documented way to invoke a *different* domain's
   custom `NSFileProviderExtensionAction` programmatically** — if the
   system itself already round-trips action invocations through
   fileproviderd (which already knows about every domain and already
   brokers actions), that would let the *pinned* domain's process ask
   fileproviderd to invoke a "receive this graft" action on the *r/w*
   domain's own process, reusing each side's already-correct in-process
   store access instead of either side reaching across processes itself.
   Not confirmed available; needs research against current FileProvider API
   docs (macOS 26) before committing to this path. If viable, prefer it over
   1/2 — it would also directly resolve 061's Task 4 open question, letting
   both issues share one mechanism instead of building two.
4. **Fall back to materialize-then-graft**: abandon the zero-cost
   content-addressed graft property entirely for the cross-process case —
   read the content through normal `fetchContents`-equivalent means and
   `createItem` it into the destination as an ordinary dirty write (re-hash,
   re-upload on the next snapshot). Always correct, no new IPC, but silently
   drops the "no re-hash, no re-upload" guarantee `opPutBack` exists to
   provide and that `TestPutBackGraftsWithoutMaterialization` pins — would
   need that test's assertions (and this feature's whole value proposition)
   revisited if chosen.

Whichever direction is chosen, update:
- `prompts/054-...md`'s cross-domain-putback acceptance criterion to record
  this as the actual current blocker (not "waiting on 062" — 062 is done;
  this is bigger).
- `prompts/062-...md`'s still-open live-check/actionaudit acceptance boxes:
  they cannot be completed until this lands, since put-back cannot reach the
  code either of those boxes is meant to exercise.
- `prompts/061-...md`'s Task 4 Context, correcting the disproven "same OS
  process" assumption and pointing at this issue for the now-unified
  app↔extension **and** extension↔extension problem.

## Acceptance criteria

- [ ] A design direction is chosen and recorded here (even a chosen
      "materialize-then-graft fallback" counts, if that's the call) —
      matching 061's own Task 4 requirement not to let this get discovered
      mid-implementation a second time.
- [ ] Cross-domain put-back between two live, independently-mounted domains
      (confirmed via `ps aux`/`fileproviderctl dump` showing distinct PIDs,
      the reproduction in this issue) succeeds end to end, live — not just
      in `go test`, which cannot exercise the process boundary at all.
- [ ] `TestPutBackGraftsWithoutMaterialization` and friends
      (`gokopiafp/session/putback_test.go`) still pass unmodified if the
      chosen direction keeps the graft mechanism unchanged and only adds a
      transport in front of it; updated/replaced if the chosen direction
      changes the mechanism itself (e.g. direction 4).
- [ ] 062's deferred live-check and `cmd/actionaudit` acceptance boxes are
      completed once put-back can actually reach the code they test.
- [ ] `prompts/054`'s cross-domain-putback acceptance criterion is finally
      closed, or explicitly re-scoped if the chosen direction changes what
      "cross-domain put-back" means (e.g. always-materialize).

## Notes

- Found live, not by any `go test` — same pattern as 062's own two bugs and
  054's original findings: the Go test suite's `NewManager()`-per-test-file
  topology structurally cannot catch a bug that only exists because
  production has *multiple* `Manager` instances. Worth a standing reminder
  (echoing 062's own Notes) that "go test ./... is green" has never been
  sufficient evidence for anything touching this feature.
- 061 already paid for discovering half of this (app↔extension) during its
  own investigation; this issue is the other half (extension↔extension),
  found independently during 062's live-check rather than during 061's
  design work. The two should likely converge on one shared mechanism
  (061's Notes already flag this as a possible follow-up once research
  lands) rather than each inventing its own.
- Not a regression from 062's changes — `Manager.readWriteSibling` has
  looked like this since 054 first landed it (2026-08-26); 062 only made the
  failure mode legible enough (a distinct error code, this session's
  build/reload work to get it actually live) to notice it happens
  *unconditionally*, not intermittently.
