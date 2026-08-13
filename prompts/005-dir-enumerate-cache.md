---
id: 005
title: "Kopia-repository-backed indexing: dir.enumerate cache"
status: in-progress
priority: high
type: feature
created: 2026-08-06
updated: 2026-08-12
tags: [performance, reconciliation, store, indexing]
---

## Goal

Stop `dir.enumerate` from paying a live kopia repo round trip for a
directory the store has already fully listed, so a full-domain
reconciliation storm doesn't re-drive `enumerator(for:)` through the repo
for every one of 100k+ (or, per the second incident, 1.79M+) items.

## Context

Merges `open-work.md` issue 4 and the standalone `kopia-repo-backed-index.md`
implementation plan — they described the same work item twice. See
`design.md` §5.1 for the store, and [[019-fileproviderd-runs-forever]] for
the incident writeups that motivated this. Related: [[006-item-get-dominates-storm-call-volume]]
(the live storm this shipped against turned out to be dominated by a
*different* op).

**The gap:** `s.st.ChildrenOf(a.ItemID)` (already-known children, purely
local) is merged in first in `opDirEnumerate`, but a live `s.repo.ReadDir`
still runs unconditionally on every call, even for a directory already
fully registered by a previous enumeration. `Rebase` (`gokopiafp/rebase.go`)
already relies on the same content-addressed guarantee for a different
purpose ("unchanged directory ObjectID prunes its whole subtree") —
`dir.enumerate` can reuse it: if a directory's `Base` ObjectID is unchanged
since it was last fully listed, nothing under it needs a fresh `ReadDir`.

**Incident data that motivated this:**
- First incident (documented in [[025-graceful-restart-path]]): ~11 hours,
  106,252 → 66,818 settled entries.
- Second incident (2026-08-05): 1,790,468+ entries (grew to 1,797,510
  mid-storm, non-monotonic), 16+ hours without settling, resolved by
  removing/re-adding the domain. `fileproviderctl dump` showed
  `⧗throttling` markers — `fileproviderd` deliberately paces its own
  request rate (measured ~7 items/sec) — confirming the constraint is
  round-trip *count*, not per-call latency.

## Task

Design: add `EnumeratedObjectID string` to `store.Record` — the Base
ObjectID a directory's children were last fully registered at.
`opDirEnumerate` only calls `s.repo.ReadDir` when the directory's current
Base ObjectID differs from `rec.EnumeratedObjectID`; on a fresh `ReadDir` it
calls the new `store.MarkEnumerated`. `rebaseDir` gets the same call right
after reconciling a directory's children, so a directory just fast-forwarded
by a poll-triggered `Rebase` is immediately skip-eligible too.

Implementation (all done, `go test ./...` green):

1. `gokopiafp/store/store.go` — `EnumeratedObjectID` field +
   `Store.MarkEnumerated(itemID, objectID string) error` (locked, mirrors
   `AdvanceBase`; no-op on an unknown itemID). Test:
   `TestMarkEnumeratedRoundTripsThroughReopen`.
2. `gokopiafp/session/ops.go` — `opDirEnumerate`'s cache gate; both branches
   record a `stats.OpEvent{Op, Source: "cache"|"repo"}`. Tests:
   `TestDirEnumerateSkipsRepoReadOnUnchangedBase`,
   `TestDirEnumerateRecordsOpEvents` (`enumerate_cache_test.go`).
3. `gokopiafp/rebase.go` — `MarkEnumerated` after `rebaseDir` (root +
   recursive). Test: `TestRebaseMarksChangedDirectoriesEnumerated`
   (`rebase_fake_test.go`).
4. Stats folded into the single `stats.OpEvent` from step 2 — deliberately
   not a second `stats.get`-aggregated counter (that aggregation is
   explicitly unbuilt pending an app-UI dashboard, per `stats.go`'s own
   package comment).
5. Scale test: `TestDirEnumerateReplayTouchesNoRepoAtScale`
   (`enumerate_cache_scale_test.go`) — 2000-directory × 5-file fake tree,
   walked once then replayed; asserts total `ReadDir` call count unchanged.
6. `runbook.md` updated: §4 (`enumeratedAt` field), §5 (`op` event kind +
   `tools/statsview.sh opcalls`), §0 (reconciliation-storm diagnostic now
   points at `opcalls`).

**Migration:** existing bbolt stores decode a missing `enumeratedAt` key as
`""`, which never matches a real ObjectID — every directory's first
post-upgrade `dir.enumerate` correctly falls through to a real `ReadDir` and
starts caching from there. No migration script needed.

**Explicitly out of scope:** `.snapshots/<ts>/` historical browsing has the
identical unconditional-`ReadDir` pattern but is not covered — historical
items use derived IDs with no store row (design.md Q3), so caching their
listings needs a different, immutable, `manifestID+path`-keyed structure.
Worth doing only if `.snapshots/` browsing ever shows up in a storm profile.

## Acceptance criteria

- [x] `go test ./...` green, including all five tests named above.
- [x] `runbook.md` updated in the same change.
- [x] Rebuilt and gracefully reloaded against the live `KopiaBrowser-verify`
      domain twice (2026-08-06); neither triggered a stream reset or a
      reconciliation jump; confirmed the new code is genuinely running
      (`stats.OpEvent` lines appearing in `extension-stderr.log`).
- [ ] **Still open: confirm the cache's hit path live**, not just in
      unit/scale tests. The 2026-08-11 storm (a real one) answered Step 0's
      call-volume question (see [[006-item-get-dominates-storm-call-volume]])
      but couldn't exercise the cache-hit path — that domain generation's
      store was freshly created 2026-08-05, so every directory's
      `EnumeratedObjectID` started empty and the observed 0/3,314 hit rate
      reflects a first pass, not a broken cache. Needs either a second full
      walk of the same tree within one store's lifetime, or (per the
      original plan) a throwaway domain — never `KopiaBrowser-verify` —
      where a `Rebase`/reconnect can be triggered deliberately and
      `tools/statsview.sh <log> opcalls` checked for `dir.enumerate cache`
      dominating over `dir.enumerate repo` on a second pass.

## Notes

`item(for:)` also gained a matching `extLog.info` log line
(`Extension.swift`) alongside the existing `enumerator(for:)` one, closing
the log-visibility gap that made Step 0's decision gate (which op dominates
storm call volume) answerable at all — see
[[006-item-get-dominates-storm-call-volume]] for what that gate found.

Side finding, unrelated and not fixed here: a persistent `.snapshots` item
on `KopiaBrowser-verify` stuck retrying `update-item` with `FP -1005 "The
file doesn't exist"`, throttled ~every 30 min and climbing. Worth its own
investigation sometime.
