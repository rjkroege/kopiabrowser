---
id: 156
title: "Extension.invalidate() closes the KopiaWriter session: every graceful Provider exit drops the working-set feed, commits pending edits with no report, and holds sessionLock across an upload"
status: backlog
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, writer, working-set, invalidate, lifecycle, 120]
---

## Goal

A graceful Provider exit (`invalidate()`) must not lose working-set changes
or block on an upload. The writer session should outlive the Provider, as
designed.

## Context

- Found by [[147-fp120-working-set-feed-anchors-lifecycle]], loss windows
  W1 and W1b (`gokopiafp/session/feed_loss_test.go`).
- `app/KopiaExtension/Extension.swift` `invalidate()` (~:334-343) sends
  `repo.close` to the writer. `session.go` close (~:1118) flushes and commits,
  then drops `itemUpd`/`itemDel`. The clean transition of the flushed edits is
  never reported, and `sessionLock` stays held while the flush waits on the
  upload.
- [[120-sanity-check-extension-fileproviderd-communication]] I5. 147's
  journal proposal, stage 1 (persist pending sets on graceful close, reload
  on open, `pendingChanges` in the open/adopt reply so the Provider signals),
  covers W1, W1b and W4 together.
- 147's live check on the guest: no idle invalidate happened within 75 s, so
  how often this occurs is still unmeasured.

- **User decision (2026-11-10, [[164-fp120-decisions-and-followup-fixes]] #3):** invalidate no longer closes a writer session. The writer closes a session on domain removal or reconfiguration, on writer exit (after 160 has saved the pending sets), and after 30 min with no Provider attached and nothing pending.

## Task

1. Land together with [[160-persist-pending-working-set-changes-on-close]] (147 stage 1, approved 2026-11-10). The candidate minimal fix:
   for writer-hosted sessions, `invalidate` drops the handle without
   `repo.close`. The writer keeps the session, and the next Provider adopts
   it (the existing adopt path).
2. Use 147's W1/W1b tests as the failing tests. They currently assert the gap.
   Flip them to assert delivery.
3. Measure invalidate frequency on the guest (log `invalidate` at `.error`
   for a day of normal use).

## Acceptance criteria

- The W1/W1b tests assert delivery and pass.
- No `repo.close` from `invalidate` for writer sessions, or a documented
  reason it stays.
- A live check on the guest: an edit made just before a Provider exit has
  its badge cleared after the commit.

## Notes

- Interacts with [[152-item-get-on-closing-session-answers-not-found]]:
  closing while requests run.
