---
id: 053
title: "item.create/item.modify retry forever when contentPath resolves to a directory (EISDIR)"
status: done
priority: high
type: bug
created: 2026-08-17
updated: 2026-08-21
tags: [fileproviderd, reconciliation, retry-storm, git-annex]
---

## Goal

Stop `item.create`/`item.modify` from being retried forever by fileproviderd
when the `contentPath` it supplies resolves (through a symlink, for a
git-annex-backed source) to a directory rather than file content — a
structural, permanent condition that reporting as transient/op-failed turns
into an unthrottled retry storm.

## Context

Found live, 2026-08-17, on domain `AC0B99BD-5F44-4A1E-9D6A-A10C71E33476`,
during the same session as [[050-seed-prefetch-cache-from-delta-file]]. The
user was exercising the system (heavy fetch/delete activity) when
`fileproviderd` CPU climbed to 118-185% and the reconciliation queue grew
from 27,301 to 152,308 entries in a single 10-minute monitor tick — the same
growth shape as the incident documented in `open-work.md`/
[[048-reconsider-snapshots-default-off-separate-domain]].

Digging into `extension-stderr.log` for that window found `item.create`
failing repeatedly — continuously, every ~20-30s, for 13+ minutes straight,
never succeeding — for three specific filenames (`boca furniture.graffle`,
`apartment.graffle`, `Family Financials.numbers`) the user reports never
having created (only possibly deleted). Every attempt failed identically:

```
writing delta content: read .../wharf/wharf/propagate/<fileID>: is a directory
```

Root cause, traced to the filesystem: `~/Library/Application Support/
FileProvider/<extension-instance-uuid>/wharf/wharf/propagate/` is
fileproviderd's own internal content-staging directory — it populates it
with a fresh symlink per propagation attempt (confirmed: each retry got a
new numeric fileID and thus a new symlink). For this git-annex-backed
source, those symlinks point through the domain's own materialized content
into `.git/annex/objects/<h1>/<h2>/<key>/<key>` — git-annex's real on-disk
object-store layout, where the second-to-last path component is a
*directory* named identically to the final content file it contains. `os.Open`
on such a symlink succeeds (opening a directory is legal), but the
subsequent `io.Copy` read fails with `EISDIR` — confirmed directly:
`errors.Is(wrappedErr, syscall.EISDIR)` returns `true` through the existing
`github.com/pkg/errors.Wrap` chain in `store.writeContent`.

This is the same *shape* of bug as `store.ErrParentNotFound`
(`gokopiafp/session/ops.go`, fixed 2026-08-16, see its own doc comment): a
structurally permanent failure was being classified as transient
(`CodeOpFailed` → `.serverUnreachable` on the Swift side), so fileproviderd
retried indefinitely instead of giving up. Whatever produces the malformed/
directory-resolving symlink on the OS side is outside this codebase's
control (fileproviderd's own wharf staging); the only actionable fix here is
to stop misreporting the failure as retry-worthy. This also matches the
user's own read of the situation: they only ever deleted these files, so a
`item.create` attempt recreating them is not wanted, and refusing it
permanently is the correct behavior either way.

## Task

In `gokopiafp/session/ops.go`:
- `opItemCreate`'s error-classification block: added an `errors.Is(err,
  syscall.EISDIR)` check alongside the existing `store.ErrParentNotFound`
  check, both returning `CodeNotFound` (permanent) instead of falling
  through to `CodeOpFailed` (transient).
- `opItemModify`'s content-write path: same check added around the
  `UpdateContent` error, previously unconditionally `CodeOpFailed`.

Verified the `syscall.EISDIR` detection survives the existing `github.com/
pkg/errors.Wrap` wrapping used throughout `store.go` (`writeContent` wraps
once; `CreateFile`/`UpdateContent` return that error unwrapped further) via
a standalone repro before editing: opening a real directory and running it
through `io.Copy` + `pkgerrors.Wrap` + stdlib `errors.Is` confirmed `true`.

## Acceptance criteria

- [x] New test `TestContentPathIsDirectoryPermanentlyFails`
      (`gokopiafp/session/write_test.go`): both `item.create` (fresh name)
      and `item.modify` (existing item) with a `contentPath` pointing at a
      real directory (`t.TempDir()`) assert `CodeNotFound`, reproducing the
      exact live error string. Confirmed red against pre-fix code (fell
      through to `CodeOpFailed`), green after.
- [x] `go build ./...`, `go vet ./...` clean.
- [x] `go test ./...` green (one unrelated flake on a machine under live
      storm CPU load, reran clean — matches a flake already seen earlier
      this session on unrelated timing-sensitive tests, not caused by this
      change).
- [x] Live re-verification: deployed 2026-08-18 on a freshly re-added domain
      (`3F087B9B-21C7-4078-A3F8-C3601C79A6D4`) and watched continuously via
      25-min `fileproviderctl dump` checks through 2026-08-21 (~74 hours,
      see `prompts/skills-reconciliation-monitoring.md`). No storm
      recurrence (`stream reset` stayed `no` throughout; reconciliation
      count settled and held flat at 3097 for the final 48+ hours). Included
      a real stress test (a bulk-delete script that pegged `fileproviderd`
      at 81% CPU on genuine SQLite bookkeeping, drained cleanly afterward)
      and an organic recurrence of this exact bug's trigger condition
      (`Alfred.alfredpreferences`/`Dash.dashsync` EISDIR, 2026-08-20
      ~05:22AM) — this time contained to a bounded 16-attempt/~2.5-min
      backoff cluster instead of runaway growth, confirming the
      classification fix changes the failure mode as intended. Declared
      fixed by the user 2026-08-21.

## Notes

- This does not address why fileproviderd/wharf generates a
  directory-resolving symlink for git-annex's split-key layout in the first
  place — that's OS-internal staging behavior, not something this codebase
  produces or controls. The fix only stops the *consequence* (infinite
  retry) of receiving one.
- Complementary to [[050-seed-prefetch-cache-from-delta-file]] and the
  broader Spotlight-indexing-storm investigation
  ([[048-reconsider-snapshots-default-off-separate-domain]],
  [[049-snapshots-spotlight-mitigation-cheap-tactics]]) — found in the same
  live session, contributing to the same symptom (reconciliation queue
  growth, elevated `fileproviderd` CPU), but a distinct root cause from
  either of those.
- Once deployed, does not retroactively drain an already-queued
  reconciliation backlog — only prevents this specific pattern from adding
  to it going forward.
- **Resolved 2026-08-21**: closing this issue does not mean this class of
  bug (a real macOS app-support directory with a file-like dot-extension
  name) is gone — `Alfred.alfredpreferences`/`Dash.dashsync` will likely
  keep failing `item.create` forever, by design (they're directories
  masquerading as files, so recreating them is never wanted). What's fixed
  is that the failure now backs off and stays bounded instead of
  compounding into a reconciliation storm. See `open-work.md`'s final
  summary for the full multi-day verification log.
