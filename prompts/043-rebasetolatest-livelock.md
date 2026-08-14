---
id: 043
title: "rebaseToLatest livelocked for 24+ hours: guard required baseManifest's own ID to still be listed, which a high-frequency source can outrun forever"
status: done
priority: urgent
type: bug
created: 2026-08-14
updated: 2026-08-14
tags: [rebase, session, data-integrity]
---

## Goal

Fix a live, currently-active bug found while investigating
[[042-kopia-paths-diff-pim-divergence-not-staleness]]: `rebaseToLatest`
(`gokopiafp/session/snapshots.go`) had silently skipped *every* call for
24+ hours on the `rjkroege@adaskin:/a` source — 43 consecutive skips
(2026-08-13 16:08:18 through 2026-08-14 16:58:41), zero successful rebases,
while 61 debounced uploads succeeded in that same window (confirmed via
`~/Library/Group Containers/.../logs/extension-stderr.log`). This means the
live mount's reconciliation against externally- or self-committed changes
had been completely non-functional for over a day.

## Context

`rebaseToLatest`'s guard (added by
[[034-rebase-resurrects-deleted-item-after-upload-commit]] to stop a stale
read handle from resurrecting an already-committed delete) required
`baseManifest`'s own ID to still be present in the freshly-refreshed
`ListSnapshotManifests` result before proceeding at all:

```go
baseIdx := -1
for i, info := range infos {
    if info.ID == baseManifest {
        baseIdx = i
        break
    }
}
if baseManifest != "" && baseIdx == -1 {
    log.Printf("[rebase] skip: base manifest %q not visible via read handle yet ...")
    return nil
}
```

`baseManifest` is advanced by `store.CommitSnapshot` on every debounced
upload (this source snapshots every few minutes — real cadence observed via
`kopia snapshot list rjkroege@adaskin:/a --all`). Once the specific ID
`baseManifest` pointed to aged out of whatever window
`ListSnapshotManifests` actually returns for a source this active — whether
from retention thinning of non-milestone snapshots, or simply from being
superseded by newer commits faster than `rebaseToLatest`'s own poll cadence
could observe it — **no future poll could ever find that exact ID in a
listing again**, so the guard skipped forever. This is a livelock, not an
occasional race: 43/43 consecutive attempts failed the same way.

## Task — done

Replaced the ID-presence search with a direct time comparison that doesn't
depend on `baseManifest`'s ID surviving in any particular listing:

- Added `metaBaseManifestTime` (`gokopiafp/store/store.go`): a persisted
  RFC3339Nano timestamp recording `baseManifest`'s own `StartTime`,
  written everywhere `baseManifest` is set — `Store.Hydrate` (now takes a
  `manifestTime time.Time` param), `Store.CommitSnapshot` (now takes
  `manifestTime time.Time`), and `gokopiafp.Rebase` (now takes
  `newManifestTime time.Time`, threaded from the caller's
  `ManifestInfo.StartTime`). New accessors: `Store.SetBaseManifestTime`,
  `Store.BaseManifestTime() (time.Time, bool)`.
- `rebaseToLatest`'s guard now compares `latest.StartTime.After(baseTime)`
  using the persisted `baseManifestTime`, falling back to the original
  ID-presence check only when no time has been recorded yet (a pre-upgrade
  store — self-heals on the session's next write to `baseManifest`).
- All call sites of the three changed signatures updated (1 production +
  ~20 test call sites across `gokopiafp`, `gokopiafp/store`,
  `gokopiafp/session`).

## Acceptance criteria

- [x] `gokopiafp/session/rebase_livelock_test.go`:
  `TestRebaseToLatestProceedsWhenBaseManifestIDIsNoLongerListed` —
  reproduces the exact livelock shape (`baseManifest` set to an ID that
  provably never appears in any future listing, `baseManifestTime` left at
  its real, already-recorded value) and confirms `rebaseToLatest` still
  picks up a genuinely newer external commit. Failed against the pre-fix
  guard logic before the change (confirmed during development), passes
  after.
- [x] `go test ./...` green across the whole `gokopiafp` module, no
  regressions — in particular `TestRebaseOntoExternalSnapshot` and
  `TestRebaseToLatestDoesNotResurrectAcrossStaleReadHandle` (the original
  034 regression guard) both still pass, confirming the resurrection
  protection is preserved, not just the livelock fixed.
- [ ] Live re-verification on `KopiaBrowser-verify` after this ships:
  confirm `stats rebase` resumes firing regularly (not just `stats
  snapshot`) and no further multi-hour skip streaks appear in the
  extension log.

## Notes

- Discovered while investigating [[042-kopia-paths-diff-pim-divergence-not-staleness]]
  but confirmed **independent** of that issue's root cause: the
  `pim/_people` child-registration gap 042 describes predates this
  livelock's start (2026-08-13 16:08:18) by about three weeks (traced to a
  2026-07-23 bulk-import snapshot). Both bugs live in the same
  rebase/reconciliation subsystem and were found in the same investigation,
  but they are not the same bug and this fix does not address 042's.
- A real bug-finding process note: the fix itself first failed its own new
  test because the test used real wall-clock `time.Now()` against the fake
  test repo's synthetic `fakeEpoch`-anchored clock (`fakeEpoch = 2026-01-01`,
  incrementing by whole seconds per snapshot) — the same class of
  clock-domain mismatch this fix exists to eliminate in production, just
  surfacing in test setup instead. Fixed by reusing the real, already-
  recorded `baseManifestTime` from an actual commit rather than fabricating
  one against the wrong clock.
