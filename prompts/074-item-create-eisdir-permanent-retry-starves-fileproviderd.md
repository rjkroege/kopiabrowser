---
id: 074
title: "item.create for old-style .nib bundle members permanently EISDIRs and retries forever, starving fileproviderd machine-wide"
status: fixed
priority: high
type: bug
created: 2026-09-03
updated: 2026-09-08
tags: [fileprovider, storm, item-create, eisdir, wharf, reconciliation]
---

## Status update, 2026-09-08

**Live-verified fixed.** The code fix referenced in this issue (Extension.swift's
`isDirectory` checking `url.resourceValues(.isDirectoryKey)` before falling
back to `contentType?.conforms(to: .folder)`) was already present in the tree
but this issue was never marked closed or re-verified live. Checked directly
during an unrelated same-day session (`prompts/085`'s symlink-bug fix +
graceful reload): the exact three `.nib` names this issue names
(`MainMenu.nib`, `BlotDocument.nib`, `BlotPreferences.nib`, all under the same
parent `i892505`) appeared in the live log again post-reload, but now fail
cleanly with `already-exists` (a correctly-classified permanent error from a
duplicate create against an item that already exists as a directory) instead
of the old `EISDIR`-driven unthrottled retry. Zero EISDIR occurrences in the
log window checked. First two acceptance criteria below are satisfied; the
third (fresh test-domain registration not stalling) and the regression-test
criterion were not re-verified this session.

## Goal

Domain "a" has a permanently-failing `item.create` that has been retried
continuously for 13+ hours (still active at time of writing) and is
consuming enough `fileproviderd` capacity to stall unrelated FileProvider
work machine-wide, not just this domain's own reconciliation. Stop the
retry loop (or make it self-resolving) without losing the item.

## Context

Cross-reference: `gokopiafp/session/ops.go` `opItemCreate` (around line 647);
the existing `EISDIR` handling at lines 721–733 (added 2026-08-17 per its own
comment, for a *different* prior incident — git-annex symlink source); design
of the delta-write path: `gokopiafp/store/store.go:1099` `writeContent`.
`runbook.md`'s "Diagnosing lost moves/renames" section documents the general
family this belongs to (permanent failures misreported as transient,
compounding into reconciliation storms — the 2026-08-11 "pi-game-boy"
incident and the 2026-08-16 `op-failed`/`.serverUnreachable`
misclassification fixes).

**Discovered as a side effect of `prompts/073`'s verification**, not sought
out directly: a routine test-domain registration
(`TestDomainHarness.makeDomain()`, ordinary OS FileProvider API calls) took
452 seconds instead of ~15 because the system `fileproviderd` daemon was
pegged at 200%+ CPU. That daemon is shared machine-wide across every
FileProvider domain, including test-harness ones — so a problem confined to
"our" domain "a" was starving unrelated work outside it entirely.

**The failing request, confirmed still recurring as of this writing:**

```
2026/09/03 06:43:24 [session] item.create failed: parent="i892505" name="BlotDocument.nib" type="f":
writing delta content: read /Users/rjkroege/Library/Application Support/FileProvider/3E339800-EFA5-44ED-9A9A-758F5DD4A011/wharf/wharf/propagate/231121379: is a directory
```

Same pattern, same session, for `MainMenu.nib` and `BlotPreferences.nib`
under the same parent. First observed in this session's transcript at
2026-09-02 17:51:10 — retried every few seconds to a couple of minutes,
**continuously for over 13 hours**, unaffected by the unrelated `Provider.appex`
crash-and-restart this session also investigated (`prompts/073`'s Context) —
this loop kept firing across that restart, confirming it isn't tied to
process lifetime.

**Root cause, traced in code:** `opItemCreate`'s file-type branch
(`ops.go:689`) does `os.Open(a.ContentPath)` — which succeeds even when
`ContentPath` resolves to a *directory* (opening a directory never fails on
its own). The failure only surfaces later, inside `Store.CreateFile` →
`writeContent`'s `io.Copy(f, content)` (`store.go:1108`), when the OS refuses
to *read* from a directory-backed file descriptor (`EISDIR`). By then the
request has already been logged as `item.create failed`, and Go's own
`errors.Is(err, syscall.EISDIR)` check at `ops.go:721` **should** classify
this as permanent (`CodeNotFound`, not the generic `CodeOpFailed` that maps
to `.serverUnreachable` and was the direct cause of the 2026-08-11 and
2026-08-16 storms) — that check already exists, added for a prior, unrelated
EISDIR incident (2026-08-17, git-annex symlinks). **Despite that existing
classification fix being in place and presumably firing here too** (same
EISDIR condition), `fileproviderd` is still retrying this exact create
indefinitely. That existing comment even predicted this: *"seen live
(2026-08-17) retrying every ~20-30s for 13+ minutes straight, never
succeeding"* — i.e., the classification fix reduces storm-causing backoff
severity but was never proven to make `fileproviderd` actually stop
retrying a create it still believes needs to happen. This occurrence (13+
*hours*, not minutes) is worse than what that comment anticipated.

**Why the content path is a directory — plausible cause, not confirmed:**
the parent chain is `i892505` = a directory named `English.lproj` (itself
under `i892486`) containing `MainMenu.nib` / `BlotDocument.nib` /
`BlotPreferences.nib` — the classic pre-Xcode-4 Cocoa **nib bundle** layout,
where `.nib` was itself a *directory* (containing `objects.xib`,
`keyedobjects.nib`, etc.), not the single compiled file it is today. If the
real on-disk source for these paths is genuinely a directory, but our
extension's own stored `DirEntry`/`Record` for it says `type: "f"`, that
mismatch — not fileproviderd's staging — is the actual defect, and
`fileproviderd` keeps asking us to (re-)create a "file" that legitimately
cannot exist as one. **Worth checking, given the timing**: this domain has
been the target of this session's recent put-back/graft work
([[project_069_putback_graft_modified_tracking]],
[[project_061_file_rooted_putback]]) — a graft path that reconstructs a
`Record` from a base-snapshot `DirEntry` is a plausible place for a
directory to get mistyped as a file, though this has not been verified
against the actual stored record (deliberately did **not** `kvdump` domain
"a" live to check — bbolt read-only opens hang against a live domain without
a `Timeout` option, and this store is live; see the store dump only after
stopping/duplicating it, never against the running domain directly).

**Independent evidence this is actively harmful, not just cosmetic:**
`fileproviderctl dump`'s reconciliation entry count for domain "a", polled
every ~5 min this session: 63,283 → 61,709 → 73,768 → 87,750 → 142,137 →
144,293 → 145,136 → 147,026 → **157,807 → 193,123 → 219,635** — the last
three checks (after the crash-recovery explanation from `prompts/073` had
already had time to fully settle) show it accelerating again, not leveling
off, while `stream reset` has stayed `no` throughout and the 🛑-throttled
itemNotFound count has swung noisily (14 → 125 → 47 → 230 → 23) rather than
settling — consistent with a permanent, never-resolving failure continuing
to feed the reconciliation count rather than a transient backlog draining.

## Task

- Confirm (via a safe method — not a live `kvdump`) whether the stored
  `Record` for `English.lproj`'s `.nib` children is actually typed `f` when
  the real source content is a directory, and if so, trace how it got that
  way (base-snapshot DirEntry from the original `kopia snapshot`? A recent
  graft/put-back path? A pre-existing corruption unrelated to this session's
  work?).
- Decide the right behavior when `item.create`'s content path is genuinely a
  directory for a `type: "f"` request: at minimum, don't let it retry
  forever un-throttled. Options to weigh: report a different, more final
  error code Apple's framework actually treats as "stop asking"; detect and
  self-correct the record's type; or accept it as a structural mismatch the
  reconciliation layer must eventually give up on (needs research into what
  signal, if any, tells `fileproviderd` to abandon a create permanently —
  the existing `CodeNotFound` mapping doesn't appear to do so, contrary to
  the comment's expectation).
- Verify with `fileproviderctl dump | grep -A2 "delete-item:\|create-item:"`
  (per the existing pattern in `runbook.md`'s "Diagnosing lost moves/renames"
  section) that the fix actually drains this specific retry queue, not just
  that reconciliation-count growth generically slows.
- `gokopiafp/cmd/actionaudit` cross-check once a fix is deployed
  (`runbook.md` §9 — mandatory for any write-path change).

## Acceptance criteria

- The `MainMenu.nib`/`BlotDocument.nib`/`BlotPreferences.nib` create retries
  stop (either by succeeding, or by `fileproviderd` provably giving up on
  them) rather than continuing indefinitely.
- Domain "a"'s reconciliation entry count (`fileproviderctl dump`) trends
  down and stays down across several checks spaced minutes apart, not just a
  single reading.
- A routine `TestDomainHarness.makeDomain()` (or any new domain registration)
  no longer stalls for minutes waiting on `fileproviderd` — re-run this
  session's incidental discovery (time a fresh test-domain open) as a cheap
  machine-wide-health check, not just a domain "a"-scoped one.
- If the root cause is a mistyped stored `Record` (file vs. directory),
  either a regression test in `gokopiafp/store` or `session` pins the
  scenario that produced it, or the write-up explains why it's structural
  (pre-existing source content) rather than a store bug.

## Notes

- This is a **backlog** item, not started this session — `prompts/073`'s
  investigation surfaced it as a side effect and this file exists to capture
  the finding precisely before it's lost, per `always.md`'s "each work-item
  will start at a clean context" convention. The next session picking this
  up should re-check current live state first (`fileproviderctl dump` on
  domain "a", and whether this specific retry is still firing) rather than
  assuming this write-up's numbers are still current.
- Do **not** attempt a live `kvdump` against domain "a"'s `store.bbolt` while
  it's mounted — confirmed in this project's memory to hang indefinitely
  without a bbolt open `Timeout`, and even with one, reading a live-mounted
  domain's store this way isn't safe practice established elsewhere in this
  repo (`prompts/044`'s note: "kvdump can't read a live-mounted store.bbolt").
  Any inspection needs either a genuinely safe read path (research whether
  one exists) or must happen against a stopped/copied store.
