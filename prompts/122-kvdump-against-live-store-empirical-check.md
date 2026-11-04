---
id: 122
title: "Check empirically what kvdump does against a live domain's store.bbolt, and make design.md and runbook.md say the same thing"
status: backlog
priority: low
type: research
created: 2026-11-03
updated: 2026-11-03
tags: [kvdump, bbolt, store, tooling, docs]
---

## Goal

Settle, by running it, what `gokopiafp/cmd/kvdump` does when pointed at the
`store.bbolt` of a domain whose extension is running. Then make `design.md`
and `runbook.md` describe that one behaviour in matching words.

## Context

- `design.md` §5 "Lock discipline (store vs. kopia)" (around line 437): the
  extension holds bbolt's OS file lock for the domain's lifetime, "which is
  why external inspection (`kvdump`) can't open a live domain's store".
- `runbook.md` §4 (around line 925): "Inspector: `gokopiafp/cmd/kvdump`
  (read-only; safe against a live domain)."
- Issue 120 (sub-prompt Z, step 2) read these as contradicting each other.
  The user's recollection (2026-11-03) is that they don't: kvdump **blocks**
  trying to take the lock, so it is both "safe" (it can't disturb the live
  store) and "impossible" (it can't read it either).
- Code: `gokopiafp/cmd/kvdump/main.go:34` opens with
  `bolt.Options{ReadOnly: true, Timeout: 3 * time.Second}`. So the expected
  behaviour is that it waits 3 s for the shared lock, then exits with
  `timeout`. It should not hang and should not read anything.
- Background: bolt's read-only open takes a shared `flock`, which the
  extension's exclusive lock blocks. Without `Timeout` it waits forever. A
  memory note from an earlier session records exactly that hang being
  reproduced, and that every new tool opening `store.bbolt` must set a
  timeout.
- Issue 044's history also records "kvdump can't read a live-mounted
  store.bbolt".

## Task

1. Pick a domain that is mounted and running (prefer a `KopiaTest` domain,
   `runbook.md` §3; `debugexercise` only with the user's okay). Confirm the
   Provider is running (`ps aux | grep kopiabrowser`).
2. Run `go run ./cmd/kvdump -store "$CONTAINER/domains/<id>/store.bbolt" -meta`
   under `time`. Record the exit status, the error text and the elapsed time.
   Expect about 3 s and a timeout error.
3. While it waits, check that the live domain is unaffected: Finder browsing
   and reads keep working, and nothing in the extension log reports lock
   contention.
4. Control: run the same command against the store of a domain that is
   disconnected (or a copy of a store file), and confirm it reads normally.
5. Update both docs to one statement, e.g. "kvdump is read-only and cannot
   read a live domain's store: it waits 3 s for bbolt's file lock and exits
   with a timeout. To inspect a live store, disconnect the domain first, or
   copy `store.bbolt` and point kvdump at the copy." Check that copying the
   file of a live store gives a usable (if possibly slightly stale) snapshot
   before recommending it.
6. Update issue 120's sub-prompt Z step 2 with the result.

## Acceptance criteria

- The observed behaviour (exit status, error, elapsed time, effect on the
  live domain) is recorded in Notes with the date and the OS version.
- `design.md` §5 and `runbook.md` §4 say the same thing, and match what was
  observed.
- 120 sub-prompt Z points at the result.

## Notes

- Filed 2026-11-03 from the review of 120. The docs probably agree in
  substance ("safe" = can't hurt it, "can't open" = can't read it); this
  issue confirms that by running it and fixes the wording so the next
  reader doesn't see a contradiction.
- Never `find` under `~/Library/CloudStorage`. Never `kill` the Provider.
