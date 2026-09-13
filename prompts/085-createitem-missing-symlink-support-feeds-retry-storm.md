---
id: 085
title: "createItem has no symlink support at all (write-path gap, read-path parity exists since prompts/065) — ENOENT-on-empty-contentPath misclassified as transient, feeding an unthrottled retry storm; item.modify also missing item.get's synthetic-sentinel short-circuit"
status: done
priority: high
type: bug
created: 2026-09-06
updated: 2026-09-13
tags: [fileprovider, storm, item-create, item-modify, symlink, never-index, wharf]
---

## Status update, 2026-09-08

**Bug 1 fixed** (option (a) from the Task section below — genuine write
support): `store.CreateSymlink` added (mirrors `CreateFile`/`CreateDir`, but
stores the target string directly on the record instead of a delta-dir
content file, since a symlink has no byte content to stage); `opItemCreate`'s
switch gained an `EntryTypeSymlink` case; `overlay.go` gained a `dirtySymlink`
`fs.Symlink` implementation so the uploader can read an uncommitted symlink's
target without a delta file, wired into `entryForRecord` ahead of the
generic dirty-file branch; `itemFromRecordLive` now reports
`rec.SymlinkTarget` directly for a not-yet-snapshotted symlink instead of
only reading from a (nonexistent) kopia `DirEntry`. On the Swift side,
`Extension.swift` gained an `isSymlink` detection helper (mirroring
`isDirectory`'s shape) keyed off `itemTemplate.symlinkTargetPath` — the
framework-provided per-item signal — with a `contentType` fallback, and
`createItem` now threads the target through a new `symlinkTarget` FFI field
(`DomainSession.CreateArgs`) rather than trying to open a nil `contents:` URL.

**Live-verified same-day**: after a graceful reload (`--reload-domains`,
DerivedData-targeted build per `runbook.md`'s stale-copy gotcha), the
`createItem failed ... opening content "": open : no such file or directory`
signature — previously firing continuously, 221 times in one 5-minute window
just before the fix — produced **zero** occurrences in the following several
minutes of live reconnect-driven `createItem` traffic. Domain "a"'s
`reconciliation_table` `is_pending=11` bucket, which had plateaued at ~4,237
for hours, dropped to 1,448 then 757 across two ~1-minute-apart readings
immediately after reload — consistent with previously-permanently-stuck
symlink creates now succeeding rather than a coincidence.

**`actionaudit` run, 2026-09-08 (inconclusive — needs a clean re-run)**:
scoped to the reload window (`-since "2026/09/08 16:14:00"`), it reported
4,206 MISSING + 4,190 UNEXPLAINED findings (exit 1) — alarming at first
glance. Root cause traced: `-store` failed to open against the live,
actively-written `store.bbolt` (`opening store: timeout` — the same
constraint `feedback_bbolt_readonly_needs_timeout.md` documents), so MISSING
findings could only be identified by `parentID/name` instead of full path,
while UNEXPLAINED findings (from the kopia-side diff) are always full paths —
the tool couldn't correlate the two. Cross-checked basenames between both
lists: zero appear on only one side, meaning every MISSING item has an
exact same-named UNEXPLAINED counterpart — the signature of a matching
failure, not real lost writes. Strong circumstantial evidence of no actual
damage, but **not a substitute for a clean run**: re-run `actionaudit` with
working `-store` access once domain "a" is quiet (no live writer holding the
bbolt lock) for a rigorous confirmation.

**Bug 2 (the `opItemModify` sentinel gap) was not addressed** — only Bug 1
(symlink creation) was in scope for this pass; Bug 2 remains open, see
original Task section below.

## Goal

Live investigation of a user report ("operations that seem to be blocked on
interaction with the KopiaBrowser extension") found two independent, currently
active bugs in `Provider.appex`'s write path. The higher-priority one repeats
the exact "permanent failure misclassified as transient, feeding an
unthrottled retry storm" shape already fixed twice before for other triggers
(`prompts/074`'s EISDIR case, and the `ErrParentNotFound` case referenced in
that same file) — this time the trigger is symlinks, which the write path
never supported creating in the first place.

## Context

**Discovered live**, 2026-09-06, `Provider.appex` PID 16037 (itself a fresh
restart at 6:43am that morning, distinct from the prior day's reboot — not
investigated further here, may be worth a separate look if it recurs).
`fileproviderd`'s reconciliation for domain "a" was still actively draining
throughout (`is_pending=11` monotonically declining, tracked by this
session's ongoing monitoring per `prompts/080`), so this is not a full
deadlock — but the errors below are real, currently recurring, and plausibly
what the user perceived as a stuck Finder operation.

### Bug 1 (primary, high priority): `createItem` has no symlink support

**Live evidence**, `log show --predicate 'process == "Provider"'`, repeating
every few minutes, always the same ~10-name batch of Kerberos shared
libraries under one parent:

```
09:55:17.041 createItem failed name=libkadm5srv.so parent=i2701799 error=op-failed: opening content "": open : no such file or directory
09:55:17.049 createItem failed name=libgssrpc.so parent=i2701799 error=op-failed: opening content "": open : no such file or directory
09:55:17.050 createItem failed name=libk5crypto.so parent=i2701799 error=op-failed: opening content "": open : no such file or directory
... (libkadm5srv_mit.so, libgssapi_krb5.so, libkadm5clnt_mit.so, libkrb5support.so,
     libkrb5.so, libkadm5clnt.so, libkdb5.so — all same parent, same shape)
09:55:18.001 createItem failed name=libkadm5srv.so parent=i2701799 error=op-failed: opening content "": open : no such file or directory
09:55:18.003 createItem failed name=libgssrpc.so parent=i2701799 ...
```

**The doubled timestamps ~1s apart for the identical name+parent are a live,
unthrottled retry** — the same shape `prompts/074` describes running for
13+ hours before that bug was found and fixed.

**Root cause, traced end-to-end:**

- `app/KopiaExtension/Extension.swift`'s `createItem(basedOn:fields:contents
  url:...)` (line 360) only ever distinguishes directory vs. file —
  `isDirectory(contentType:url:)` (line 350) has exactly two outcomes, never
  a third for `.symbolicLink`. For anything not detected as a directory it
  falls into the file branch, passing `contentPath: url?.path` (line 380)
  straight through.
- Apple's FileProvider framework does not hand a byte-stream `contents:` URL
  for a symlink-typed item template — a symlink's "content" is its target
  path, not a stream — so `url` is `nil` here, `url?.path` is `nil`, and
  `contentPath` is omitted from the FFI call (`omitempty`).
- `gokopiafp/session/ops.go`'s `opItemCreate` (line 647), file branch (line
  683): `os.Open(a.ContentPath)` with `a.ContentPath == ""` fails
  immediately with ENOENT — exactly matching the logged `opening content "":
  open : no such file or directory`.
- That error is not `store.ErrAlreadyExists`, not `store.ErrParentNotFound`,
  not `syscall.EISDIR` — none of the three checks at lines 706/710/721 that
  this same function already special-cases as *permanent* (→
  `CodeNotFound`). It falls through to the generic `return
  errResponse(CodeOpFailed, ...)` at line 735, which per this file's own
  comments (lines 714, 730) is known to map to `.serverUnreachable` on the
  Swift side and drive an **unthrottled retry** — the identical
  storm-causing misclassification already fixed for the other two trigger
  shapes, not yet fixed for this one.
- **The gap goes deeper than Extension.swift's missing type check**: the
  store layer itself has no way to create a symlink at all.
  `gokopiafp/store/store.go` has `CreateFile` (line 1024) and `CreateDir`
  (line 1072) — no `CreateSymlink`. `opItemCreate`'s `switch a.Type` (line
  674) has cases for `snapshot.EntryTypeDirectory` and
  `snapshot.EntryTypeFile` only; anything else hits `default:` →
  `CodeInvalidRequest`. Read-side symlink support is real and has existed
  since `prompts/065` (`Item.SymlinkTarget`, `ops.go` lines 51–56, 91,
  150) — this is a write-path parity gap against an already-solved read
  path, not a from-scratch feature.

### Bug 2 (secondary, lower severity): `item.modify` missing the sentinel short-circuit `item.get` already has

**Live evidence**, same session, same log window, one-shot (not retried —
see below) for many different `.git`-containing parents:

```
modifyItem failed item=i874332/.metadata_never_index rename=false reparent=false newParent=- error=not-found: no item "i874332/.metadata_never_index"
modifyItem failed item=i873244/.metadata_never_index ... (same shape)
modifyItem failed item=i821741/.metadata_never_index ...
modifyItem failed item=i539/.metadata_never_index ...
```
(also seen for i873659, i399354, i873130, i871417, i990399, i699086,
i874357, i698086 — a different parent nearly every time, i.e. this is
system metadata sync touching many `.git` directories across the tree, not
one item retried.)

**Root cause:** `gokopiafp/session/snapshots.go` (`prompts/053`) creates a
synthetic, storeless `.metadata_never_index` sentinel item under every
live-tree `.git` directory, to tell Spotlight to skip git-annex's hashed
object store. `opItemGet` (`ops.go:470`) correctly intercepts this before
the normal store lookup:

```go
if parentID, ok := isNeverIndexSentinelID(a.ItemID); ok {
    // A live `.git` directory's synthetic `.metadata_never_index` child
    // (prompts/053) — no store record, so intercept before the normal
    // lookup below.
    return okResponse(map[string]any{"item": neverIndexSentinelItemFor(parentID)})
}
```

`opItemModify` (`ops.go:747`) has no equivalent check — it goes straight to
`s.st.Get(a.ItemID)` (line 764), which always misses for a synthetic ID,
returning `CodeNotFound`. Since `CodeNotFound` *is* one of the
permanent-failure codes, this does not appear to retry-storm (no doubled
timestamps observed for the same parent in the capture window) — it is a
one-shot spurious failure and log-noise every time something (Spotlight
metadata sync, most likely) tries to touch the sentinel's attributes, not a
blocking bug on its own. Still incorrect: the right behavior is a benign
no-op success (there is nothing real to persist for a synthetic item),
matching how `opItemGet` already treats it, not an error.

## Resolution — Bug 2 (2026-09-13)

Added the same `isNeverIndexSentinelID` short-circuit `opItemGet` already had
to both `opItemModify` and `opItemDelete` (`gokopiafp/session/ops.go`):
- `opItemModify` now returns success (echoing `neverIndexSentinelItemFor`)
  instead of `CodeNotFound` for a sentinel ID, ignoring whatever fields were
  requested.
- `opItemDelete` gained the same check on the Task's suggestion to audit
  other handlers uniformly: `Store.Delete`'s "unknown item" error for a
  sentinel ID isn't one of the codes `opItemDelete` classifies as permanent
  (only `ErrHasChildren` is), so it would have fallen through to generic
  `CodeOpFailed` → `.serverUnreachable` — the exact misclassification shape
  Bug 1 and prompts/074 already fixed for other triggers. Reports success
  (nothing to delete; the sentinel is synthesized fresh on every
  item.get/dir.enumerate, not stored) instead.
- `opContentEnsure`/`opDirEnumerate` were checked too: both already return
  `CodeNotFound` (permanent) for an unknown sentinel ID via their existing
  `s.st.Get` miss path, so no storm risk there — left unchanged.

New test `TestNeverIndexSentinelModifyAndDeleteSucceed`
(`gokopiafp/session/never_index_test.go`): creates a `.git` directory,
calls `item.modify` and `item.delete` against its synthetic sentinel child,
asserts both succeed, and confirms the sentinel is still present afterward
(it's synthesized, not deletable). Full `go test ./...` green.

`actionaudit` run against a scratch copy of the live "a" domain's
`store.bbolt` (`-since "2026/09/12 00:00:00"`): 99 MISSING, 0 UNEXPLAINED,
0 MISMATCH. All 99 are the same handful of item IDs (`i1537395`, `i1537412`,
`i3170393`, `i3178885`, plus a few `making/project-a` build-tree tombstones)
recurring across dozens of consecutive manifests — the exact
[[088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots]]
signature, pre-existing and unrelated to this change (confirmed no sentinel
IDs appear in the findings). Zero new or unexplained findings from this fix.

## Task

- **Bug 1 (do first, higher impact):**
  - Decide the real fix shape: either (a) add genuine symlink write support —
    a `store.CreateSymlink` counterpart to `CreateFile`/`CreateDir`, a
    `snapshot.EntryTypeSymlink` case in `opItemCreate`'s switch, and
    Extension.swift reading the template's symlink target
    (`itemTemplate.contentType?.conforms(to: .symbolicLink)` plus whatever
    Apple's API surfaces the target path as — investigate, `contents:` won't
    carry it) and threading it through as a new FFI field; or (b) if
    symlink creation is deliberately out of scope for this source type,
    reject it with an explicit, correctly-classified permanent error instead
    of falling through to the generic `CodeOpFailed` path — do **not** leave
    the current empty-contentPath-versus-real-ENOENT ambiguity in place
    either way, since a *genuine* transient content-staging failure and "this
    is a symlink we don't support" currently produce byte-for-byte the same
    error.
  - Whichever shape is chosen, verify with `gokopiafp/cmd/actionaudit`
    (mandatory per `runbook.md` §9 for any write-path change) and confirm via
    live log that the retry stops (no more doubled timestamps for the same
    name+parent).
- **Bug 2:** add the same `isNeverIndexSentinelID` short-circuit to
  `opItemModify` that `opItemGet` already has, returning success (echoing
  back `neverIndexSentinelItemFor(parentID)`, ignoring whatever fields were
  requested to change) rather than `CodeNotFound`.
- Check whether other `op*` handlers (`opItemDelete` at minimum — same file,
  line 843) have the same sentinel gap as `opItemModify` did; fix uniformly
  rather than one call site at a time if so.

## Acceptance criteria

- [x] Copying (or otherwise creating) a symlink-containing directory tree
  into a live KopiaBrowser-mounted domain no longer produces a repeating
  `createItem failed ... opening content "": open : no such file or
  directory` loop — either the symlink is created correctly, or it fails
  once with a permanent, correctly-classified error and is never retried.
  Live-verified 2026-09-08 (see Status update above).
- [x] `modifyItem` against a `.metadata_never_index` sentinel item ID
  succeeds (or is silently ignored) rather than logging `error=not-found`
  every time. Fixed 2026-09-13 (see Resolution above); `opItemDelete` fixed
  the same way as a uniform sweep of the same gap.
- [x] `actionaudit` clean-of-new-findings after the fix, per the standard
  write-path-change verification (`runbook.md` §9) — not clean-of-all-findings
  (99 pre-existing 088-shaped MISSING entries remain, expected per that
  issue), but zero UNEXPLAINED/MISMATCH and zero findings touching this
  change's code path. See Resolution above.

## Notes

- This was found as a side effect of investigating a live user report of
  blocked-seeming operations, not sought out directly — the same discovery
  pattern `prompts/074` describes for itself (found via `prompts/073`'s
  investigation). Re-check current live state before assuming these
  specific parent/item IDs are still relevant; they're evidence of the
  *shape* of the bug, not a queue to drain by hand.
- Bug 1 is the one actually worth prioritizing — it reproduces the exact
  storm shape `prompts/074` fixed for a different trigger and evidently
  compounds the same way (unthrottled retry, `CodeOpFailed` →
  `.serverUnreachable`). Bug 2 is real but lower stakes: one spurious error
  per `.git` folder touched, not a retry loop.
- `Provider.appex` (PID 16037) had restarted at 6:43am that same morning,
  separately from the prior day's full reboot this session had otherwise
  been tracking (`prompts/restart.md`). Not investigated further here —
  worth a look if `Provider.appex` restarts recur without an accompanying
  full reboot.
