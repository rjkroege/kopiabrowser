---
id: 062
title: "Fix cross-domain put-back: recreated missing directories never surface to Finder; sibling-not-open failure reported as a generic connection error"
status: backlog
priority: high
type: bug
created: 2026-08-27
updated: 2026-08-27
tags: [putback, cross-domain, working-set, error-mapping, fileproviderd]
---

## Goal

Fix two live bugs the user hit manually testing cross-domain `history.putback`
(prompts/054) on 2026-08-27, and close the test gap that let both ship
without a failing test:

1. Putting an item back under a path whose parent directories no longer
   exist in the destination domain recreates them in the Go store, but
   Finder never learns those directories exist — the put-back appears to
   silently do nothing.
2. When the sibling read-write domain simply hasn't had a session opened
   yet, the operation fails with a generic "can't connect"-style error
   instead of the specific, actionable message the Go layer already
   computes.

## Context

Read `prompts/design.md` §3 (architecture) and the "P6" per-directory
`enumerateChanges`-is-a-no-op note referenced throughout
`gokopiafp/session/putback.go`'s header comment before touching anything —
the working-set feed is the *only* channel a newly created item is
announced through, which is the crux of bug 1. Also read
[[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]]'s Task
item 4 and Notes (2026-08-27 update) for how this was found — this issue is
that finding's fix, split out because 054 itself is otherwise
implementation-complete and shouldn't grow a second implementation session.

`prompts/060-ui-extension-state-communication-and-mount-failure.md`'s Notes
already flagged the same class of problem (a specific, permanent condition
falling into the generic `op-failed` → `.serverUnreachable` bucket, which
drives fileproviderd's retry/backoff as if the failure were transient) for
two *different* prior incidents — bug 2 below is a third instance of that
same pattern, not a new kind of mistake.

## Findings (verified against current code, 2026-08-27)

### Bug 1: recreated ancestor directories are never signaled to Finder

`opPutBack` (`gokopiafp/session/putback.go:46-144`) calls
`sib.tipDirForPath(ctx, dirPath)` (`putback.go:195-232`) to resolve/create the
destination parent, then only ever calls `sib.markItemsChanged(id)`
(`putback.go:135`) on the **final grafted leaf**. `tipDirForPath` creates
missing ancestor directories via `s.st.CreateDir` (`putback.go:213`) in a
loop but returns only the innermost directory's ID — the IDs of any
directories it had to create along the way are discarded, never passed to
`markItemsChanged`.

`markItemsChanged`/`drainItemUpdates` (`session.go:168-189`) is the *only*
mechanism that populates the working-set change feed
(`opWorkingSetChanges` in `snapshots.go:359`, consuming exactly the drained
ID set) — confirmed by `putback.go`'s own header comment: "Per-directory
enumerateChanges is a no-op (P6), so a new item is only announced through
the working-set change feed." A directory that's never in that set is a
directory Finder has no way to discover. The leaf item itself *is* marked
changed and reported "under its parent," but if that parent was never
itself surfaced, Finder cannot place it — the whole put-back looks like it
did nothing.

**This is a real, previously-untested gap, not a hypothesis**:
`TestPutBackAutoCreatesMissingDirs` (`putback_test.go:322-385`) already
covers exactly this scenario (both "a" and "b" deleted, then put back) but
only asserts the recreated directories are visible via a direct
`dir.enumerate` call against the known parent — it never asserts they
appear in `drainItemUpdates()`/the `workingset.changes` op, which is what a
real Finder client actually relies on. The test would pass today even
though the live bug is real.

### Bug 2: "no open sibling" surfaces as a generic connection failure

`readWriteSibling` (`putback.go:179-190`) correctly fails with a specific,
actionable message when no live Go session exists yet for the source
(`putback.go:87`: `"no open read-write domain for %q — open it first"`) —
this is the deliberate 054 design choice (Task item 4: fail clearly rather
than silently opening a domain as a side effect). The failure is coded as
`CodeOpFailed`, same as every other internal op error.

Swift's `Extension.mapError` (`app/KopiaExtension/Extension.swift:523-551`)
only special-cases `not-found`, `bad-handle`/`bad-password`/`repo-not-found`,
`read-only`, `repo-unreachable`, `not-empty`, and `already-exists` — every
other code, including this one, falls into the `default:` branch and is
mapped to `NSFileProviderError.serverUnreachable`. That is the same generic
bucket `060`'s Notes already flagged as implicated in two earlier storm/retry
incidents (the `not-empty`/`already-exists` codes were split out of it for
exactly that reason — runbook §2's "second cause found live" / "third cause
found live"). Here it means the user-actionable "open it first" message the
Go layer computed is thrown away, and the user sees a Finder-level "can't
connect" instead of "open ⟨domain⟩ first, then try Put Back again" — and,
worse, `.serverUnreachable` invites fileproviderd to retry/back off a
condition that is permanent until the user acts, not transient.

This is a live condition, not just a hasn't-been-tried case, whenever the
sibling r/w domain's `Extension` hasn't yet lazily opened a session
(`Extension.session()`, `Extension.swift:75-96`, opens only on first
FileProvider request) — e.g. right after adding the domain, or after its
`Extension` instance was torn down by `invalidate()` for being idle
(`Extension.swift:98-106`) and hasn't been touched since.

## Task

1. **Fix bug 1**: change `tipDirForPath`'s signature to also return the IDs
   of every directory it had to create (e.g.
   `tipDirForPath(ctx, dirPath) (id string, created []string, err error)`),
   and have `opPutBack` (`putback.go:90`, `putback.go:135`) pass
   `append(created, id)` into `sib.markItemsChanged(...)` instead of just
   `id`.
2. **Fix bug 2**: give the "no open sibling" failure its own Go error code
   (e.g. `"sibling-not-open"`) at `putback.go:87` instead of `CodeOpFailed`,
   and add a case to `Extension.mapError` that surfaces it as a
   non-retryable, user-actionable error carrying the "open ⟨name⟩ first"
   text — confirm during implementation which `NSFileProviderError` code (or
   custom `NSError` + `NSLocalizedDescriptionKey`) Finder actually renders as
   a visible alert rather than a silent retry; don't assume `.noSuchItem` is
   right without checking live.
3. Strengthen `TestPutBackAutoCreatesMissingDirs` to assert the recreated
   "a" and "b" IDs are present in `s.drainItemUpdates()` (called on the
   read-write session `s`, alongside the existing `enumerate`-based
   assertions) — this is the regression check for bug 1; today it would
   fail, confirming the gap before the fix and passing after.
4. Add the new tests from the "Tests to add" section below.
5. Once the Go-side fix + tests are green, re-run the exact live manual
   scenario that surfaced both bugs (put back into a domain whose original
   path is gone, and put back before ever touching the sibling domain in
   Finder) and, per `prompts/054`'s open acceptance criterion, cross-check
   with `gokopiafp/cmd/actionaudit` against the live domain.

## Tests to add

All in `gokopiafp/session/putback_test.go`, following the existing
`openSession`/`openPinned`/`retargetSession`/`call` harness conventions
already in that file:

- **`TestPutBackAutoCreatesMissingDirs` (strengthen, don't replace)**: add
  an assertion that `s.drainItemUpdates()` on the read-write session
  includes both recreated directory IDs (`newA.ID`, `newB.ID`), not just the
  graft leaf. This is the direct regression test for bug 1 and should fail
  against the current code before the fix.
- **New: partial-hierarchy case ("missing path components → smallest number
  recreated")**: delete only the deepest directory (e.g. keep `a` live,
  delete `b` and `nested.txt`), put back `nested.txt`, and assert exactly
  one new directory is created (`b`), that `a`'s original ID is reused
  unchanged (not recreated), and that only `b`'s ID (plus the leaf) appears
  in `drainItemUpdates()` — `a` was never touched so it must not be marked
  changed again. Guards against a fix to bug 1 overcorrecting into marking
  the whole ancestor chain changed unconditionally.
- **New: directory put-back ends up lazy/not-hydrated**: put back a
  directory item (not a leaf file) that has its own children in the
  pinned-manifest domain, and assert the destination store record for the
  recreated directory has `Base` set (base-backed, same ObjectID as source)
  but registers **no child records** until something actually enumerates
  it — i.e. put-back must not eagerly walk and register the directory's
  full subtree the way `resolveOrFaultChild`/enumeration do lazily one level
  at a time. Assert via the store directly (`sib.st.ChildrenOf(newDirID)` is
  empty immediately after the graft, before any `dir.enumerate` call on it).
- **New: sibling-not-open error code**: call `history.putback` against a
  pinned session with no read-write sibling open at all (skip
  `openSession`/`retargetSession` entirely) and assert the response's
  `"code"` field is the new `"sibling-not-open"` value, not the generic
  `"op-failed"` — a unit test for bug 2's Go-side half; the Swift
  `mapError` half isn't covered by `go test` and needs the live manual
  re-check in Task item 5 instead.

## Acceptance criteria

- [ ] `TestPutBackAutoCreatesMissingDirs`'s strengthened assertion (recreated
      dirs present in `drainItemUpdates()`) passes.
- [ ] The new partial-hierarchy test passes and confirms the smallest-number
      recreation (only truly missing components are created; already-live
      ancestors are reused, not touched or re-marked changed).
- [ ] The new directory-put-back test confirms the recreated directory is
      base-backed and lazy (no eager child registration).
- [ ] The new sibling-not-open test confirms a distinct error code
      (`"sibling-not-open"`, not `"op-failed"`) from the Go layer.
- [ ] Swift's `Extension.mapError` has a case for the new code that surfaces
      an actionable message instead of `.serverUnreachable` — live-verified
      (Finder actually shows the actionable text, or at minimum stops
      retrying as if transient), since this half has no Go-test coverage.
- [ ] Live re-check: putting back a file whose original path's parent
      directories are gone actually appears in Finder under the recreated
      hierarchy, verified against the running domain (not just `go test`).
- [ ] `gokopiafp/cmd/actionaudit` run against the live domain after this
      lands, per 054's still-open acceptance criterion for cross-domain
      put-back.

## Notes

- Both bugs were found by the user manually testing live, not by a failing
  `go test` run — the existing `go test` suite was green throughout (054's
  Task item 4 checkbox said so accurately at the time; it just wasn't
  testing the two things that turned out to matter). Worth remembering next
  time a checkbox says "go-test-verified": that is verification of what was
  tested, not a claim that nothing else is broken.
- Bug 2's fix is deliberately *not* "auto-open the sibling domain" — 054's
  Task item 4 already reasoned through and rejected that (opening a domain
  has side effects that shouldn't happen as a side channel of a put-back
  call). This issue only fixes how the resulting failure is reported, not
  what triggers it.
- See [[063-ui-for-cross-domain-putback-send-extension]] for the separate,
  still-open question of putting back into a domain that *isn't* the
  same-source sibling `readWriteSibling` auto-detects — out of scope here.
