---
id: 034
title: "Rebase can resurrect a just-deleted item via the read handle's stale view of latest"
status: done
priority: high
type: bug
created: 2026-08-13
updated: 2026-09-13
tags: [rebase, snapshot, race, read-upload-handle, data-loss]
---

## Goal

Explain (and then fix) a live incident: directory `foo` was deleted, the
delete was uploaded/snapshotted, and `foo` later reappeared in the live
Finder view — as if `Rebase` re-registered it as a "new external child".

## Context

Cross-references: `gokopiafp/rebase.go` (`Rebase`/`rebaseDir`),
`gokopiafp/session/snapshots.go` (`rebaseToLatest`),
`gokopiafp/createsnapshot.go` (`CommitSnapshot` call site),
`gokopiafp/store/store.go` `CommitSnapshot`, `gokopiafp/kopiafp.go`
(`Refresh`/`LatestSnapshot`), design.md Q3 ("Fast-forward on refresh") and
Q4 (polling), [[017-separate-read-upload-repo-handles]] (introduced the
read/upload handle split this bug exploits).

User's working hypothesis going in: "the rebasing process has a bug when a
poll of the backing repo happens while uploading a change." Confirmed, with
a more precise mechanism below — the trigger isn't concurrency with the
upload itself, it's a poll landing in the visibility gap *immediately after*
an upload commits.

## Task

**Root cause, confirmed from `~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/logs/extension-stderr.log`, 2026-08-13 15:14–15:18:**

1. `foo` (dir `i1023`) is deleted at 15:14:38 (`item.delete ok: id="i1023"
   recursive=true`) — `store.Delete` sets `Tombstone=true` on the record.
2. The delete enters a debounced upload at 15:15:08, producing manifest
   `f6a6bc17d16e1dfa8c65863051600031` (`stats snapshot` at 15:15:27).
   `createsnapshot.go`'s commit path reads the just-uploaded tree through
   **the upload handle**, because (its own comment, line ~202) "the read
   handle hasn't refreshed yet." `store.CommitSnapshot` then, synchronously,
   in the same call: advances `baseManifest` to `f6a6bc17...` **and**
   deletes any record in the modified set that is a tombstone
   (`store.go` `CommitSnapshot`, the `sortedKeys(s.modified)` loop) — so
   `foo`'s tombstone, its only protection against re-registration, is gone
   the instant the upload commits.
3. `rebaseToLatest` (`session/snapshots.go`) is on a completely separate
   path: it calls `s.repo.Refresh(ctx)` then `s.repo.LatestSnapshot(ctx,
   s.source)` against **the read handle**. `kopiafp.go`'s own doc comment on
   `Refresh` says manifests are cached at open and "listing without a
   refresh misses manifests created since" — i.e. `Refresh` is known to lag
   a separately-opened handle's own recent writes.
4. The log shows this lag directly: every `stats rebase` line fires
   reconciling against the **previous** manifest, one behind the snapshot
   that just landed:
   - 15:16:40 `stats snapshot` completes manifest `efedf0b9...`; the
     `stats rebase` logged in the same second still targets
     `f6a6bc17...` (the *prior* snapshot).
   - 15:17:00 a rebase finally catches up to `efedf0b9...`
     (`"added":1,"removed":1`).
   - 15:17:43 `stats snapshot` completes manifest `c901bd5f...`; the
     `stats rebase` logged in the same second targets `efedf0b9...` again
     — **already superseded**, and this one reports `"removed":43`.
   - 15:18:02 a rebase catches up to `c901bd5f...` (`"added":1`).
5. `gokopiafp.Rebase`/`rebaseDir` (`rebase.go`) has **no check that the
   fetched manifest is actually newer than (a descendant of) the store's
   current `baseManifest`** — it only checks `latest.ID !=
   s.st.GetMeta("baseManifest")` (`rebaseToLatest`) and then, inside
   `rebaseDir`, purely diffs "is this name present in the fetched tree vs.
   present/tombstoned in the store," with zero notion of time or ancestry.
   Root `Rebase` even unconditionally does `st.SetMeta("baseManifest",
   newManifestID)` (line 79) whenever it's called, regardless of whether
   the fetched manifest was older or newer.

**The resurrection window:** once step 2's `CommitSnapshot` has run (base
advanced to the new manifest, `foo`'s tombstone purged) but before the read
handle's `Refresh`/`LatestSnapshot` has caught up to that same manifest, a
poll/rebase lands in between and fetches the **prior** manifest — which
still contains `foo`. Since `latest.ID` (prior manifest) now differs from
`baseManifest` (already advanced past it by `CommitSnapshot`), `Rebase`
walks a full reconciliation of the *stale* tree against the *already
advanced* store. `foo` is present in `newByName` (from the stale tree), not
in `st.ChildrenOf` (already gone), and — critically — no longer in
`st.TombstonesUnder` (purged by the same `CommitSnapshot` that advanced the
base past this very manifest) → treated as a legitimate new external child
→ re-registered. This is the exact shape of the `"added"` counts logged
above; on 2026-08-13, `foo`'s specific resurrection landed in one of these
windows (exact log line not pinned down — `Rebase`'s registrations aren't
individually logged by name, only via the aggregate `added` count).

**Fix implemented** (branch `fix/rebase-stale-manifest-resurrection`):
`rebaseToLatest` (`gokopiafp/session/snapshots.go`) now fetches
`ListSnapshotManifests` instead of just `LatestSnapshot`, locates the
store's current `baseManifest` within that same listing, and only proceeds
into `gokopiafp.Rebase` when the fetched `latest` is strictly newer
(`StartTime.After`) than that base's own entry. Two cases short-circuit to a
no-op instead of rebasing backward, each logged via `log.Printf`:
- `baseManifest` isn't in the listing at all yet (read handle hasn't even
  caught up to our own last-known base) — `"[rebase] skip: base manifest %q
  not visible via read handle yet"`.
- `baseManifest` is in the listing but `latest` isn't newer than it —
  `"[rebase] skip: latest manifest %q ... is not newer than base %q ..."`.

The low-level `Rebase` primitive itself is deliberately left unchanged (it
has no notion of manifest ordering by design); the guard lives one layer up,
where the manifest-ordering information actually is.

## Acceptance criteria

- [x] Regression test at the primitive level:
  `gokopiafp.TestRebaseResurrectsTombstoneAlreadyPurgedByOwnCommit`
  (`gokopiafp/rebase_fake_test.go`) — tombstones a file, commits a snapshot
  that purges the tombstone and advances the base, then feeds `Rebase` the
  **prior** (pre-delete) manifest directly and confirms it resurrects the
  item. This is the "explore whether the case is possible" step the fix
  depends on; it passed, confirming the mechanism is real independent of any
  guard.
- [x] Regression test at the wired level:
  `session.TestRebaseToLatestDoesNotResurrectAcrossStaleReadHandle`
  (`gokopiafp/session/rebase_stale_read_test.go`) — same scenario through
  `rebaseToLatest`, with the fake repo's read visibility pinned to the
  pre-delete manifest via new `fakeRepo.pinReadCeiling`/`unpinReadCeiling`
  test knobs. Confirms the guard prevents resurrection, and that a normal
  rebase still proceeds once the read handle catches up (unpinned).
- [x] Live re-verification: rebuilt (`xcodebuild clean` + `make app`, per
  [[009-verify-domain-broken-after-restart]]'s lesson that an incremental
  build can silently skip relinking the changed Go archive), relaunched with
  `--reload-domains` (`fileproviderctl dump` confirmed `stream reset: no`).
  **The guard fired on its first opportunity after restart**, 2026-08-13
  16:08:18: `[rebase] skip: base manifest "2b288f441af7bff9de2e79a733c68497"
  not visible via read handle yet (stale read handle); latest
  seen="884563b19613c493243a56ffa2adddcd"` — i.e. the exact stale-read-handle
  condition this issue describes, live, on the very next rebase after
  restart, with the guard correctly declining to reconcile against it.
- [x] Longer live observation: confirmed 2026-09-13 via a month-long scan of
  the production `extension-stderr.log` (2026-08-13 fix through 2026-09-13,
  spanning the 077 storm and the 087/088 incidents). The `[rebase] skip:`
  guard fired **48 times** cleanly across that window (last: 2026-08-15,
  latest-manifest-not-newer-than-base case) with zero resurrections. Every
  pre-fix-shape `stats rebase` event with `"added">0` in the whole log
  predates the fix's live activation (2026-08-13 16:08:18) — the last one is
  16:01:32 that same day. Exactly one `added>0` event appears afterward
  (2026-08-30 20:44:04, `"added":1,"removed":0`, using the newer
  `prevManifest`-carrying stats format from 047) — shape and size are
  consistent with an ordinary legitimate external addition, not a
  resurrection (resurrections in the pre-fix log always paired a nonzero
  `added` with the exact "reconciling against the previous manifest" lag
  this issue diagnosed, which the guard now intercepts before `Rebase` ever
  runs). No evidence of any item reappearing after deletion in the 30 days
  covered.

## Notes

This does not require a truly concurrent poll — it only requires a poll (or
any `rebaseToLatest` caller, including `.snapshots` browsing via
`snapshotsChanges`) to be invoked shortly after an upload commits, before
the read handle's next `Refresh()` observes that same manifest. Given the
read/upload handle split ([[017-separate-read-upload-repo-handles]]) was
deliberately introduced so uploads and reads don't block each other, and
given `rebaseToLatest` is called opportunistically on basically every
working-set/`.snapshots` refresh (design Q3/Q4), this window is not a rare
edge case.

**Corroborating scope, discovered while setting up live log monitoring**: a
`tail -F` misconfiguration briefly replayed the *entire* extension log
history (weeks back to 2026-07-30) through the same `stats rebase` filter
before being caught and fixed. That accidental full-history scan showed the
"reconcile against a manifest that lags the just-completed upload by
exactly one" pattern recurring on essentially every busy session across the
whole log — 2026-07-30, 08-01, 08-06, 08-11, 08-12, 08-13 all show the same
shape (a `stats rebase` line whose `manifest` field matches the *previous*
`stats snapshot`, not the one that just landed), including further
`"added">0` events beyond the `foo` incident (e.g. 2026-08-11 16:34:04
`"added":8,"removed":1`; 2026-08-12 08:07:19 `"added":5,"removed":3`). This
bug has evidently been live and firing routinely for at least two weeks,
not just in the session that surfaced `foo` — most occurrences just didn't
happen to catch a tombstone in the vulnerable window.
