---
id: 065
title: "212 items in the live Archive (r/w) domain permanently fail fetch-content with Cocoa 3328 \"feature is not supported\", invisible to our own logging"
status: backlog
priority: medium
type: bug
created: 2026-08-28
updated: 2026-08-28
tags: [fetchContents, reconciliation, symlinks, fileproviderd, live-finding]
---

## Goal

Find out why 212 items in the live "Archive" (read-write) domain permanently
fail `fetch-content` with `NSFeatureUnsupportedError` (Cocoa code 3328,
"The requested operation couldn't be completed because the feature is not
supported."), and decide whether that's a real bug to fix or an inherent,
ignorable characteristic worth documenting as a known floor.

## Context

Found incidentally during [[063-ui-for-cross-domain-putback-send-extension]]'s
live deployment session (2026-08-28), while setting up a
`fileproviderctl dump`-based reconciliation monitor per
`prompts/skills-reconciliation-monitoring.md` — not related to 063's own
`PutBackTo` work, which is why it's filed separately. Read
`prompts/design.md` §6 (read path) for how `fetchContents`/
`fetchPartialContents` and symlink mapping work, and §5.2's "Lock
discipline" note (a live domain's `store.bbolt` cannot be opened read-only
by `kvdump` — confirmed again this session, see Findings) before
investigating further. Also read `runbook.md`'s "Diagnosing lost
moves/renames" section — the "pi-game-boy" incident it documents is the
precedent for this issue's own leading hypothesis (a reconciliation retry
queue entry that never actually reaches the extension).

## Findings (2026-08-28, live)

- `fileproviderctl dump 7D1896F0-503C-4C5C-B731-4005D4780EC6` (the "Archive"
  r/w domain, source `rjkroege@adaskin:/a`) shows **212 distinct items**
  (our own `i<number>` ID format, e.g. `i12674`, `i12678`, `i12679` —
  confirmed not iCloud Drive or any other provider's items) each with a
  `🛑` (actively throttled, not expired) `fetch-content` failure:
  ```
  i:i12674 fetch-content: 🛑 last:'... (-16min57s)' next:'... (1h10min)' count:30
    error:'NSError: Cocoa 3328 "The requested operation couldn't be
    completed because the feature is not supported." ...'
  ```
  All 212 share the exact same error text and are already at `count:30`,
  backed off to ~1–2 hour retry intervals.
- **Pre-existing, not caused by 063/064's changes, not currently growing**:
  compared a `fileproviderctl dump` taken immediately before 063's live
  restart against one taken after — **212 in both**, byte-identical.
- **Isolated to this one domain.** The sibling pinned (read-only) domains
  for the same source (`Archive @ Sep 28, 2024`, and the unrelated
  `gubaidalina-2018-Jul30` pinned domain) show **zero** `🛑` entries each.
  Whatever's happening is specific to the mutable-top r/w domain.
- **Invisible to our own logging — never reached the extension.** Grepped
  `extension-stderr.log` for three sampled item IDs and for any
  `fetchContents failed`/`fetchPartialContents failed` line mentioning
  "not supported" or "3328": nothing. `fetchContents`/`fetchPartialContents`
  (`Extension.swift`) both log `start`/`done`/`failed` at `.info` on every
  call (runbook.md §2) — zero log lines for these items means fileproviderd
  never actually called into our extension for them, the same pattern
  runbook.md's "pi-game-boy" incident documents for a different retry
  queue (`deleteItem`/recursive-delete case): the daemon can hold and retry
  a reconciliation queue entry entirely without routing it through the
  extension.
- **Not our own code returning this error.** Grepped the whole `app/` tree
  for `NSFeatureUnsupportedError`: the only use is
  `Extension.performAction`'s `default:` case (an unrecognized custom
  action identifier) — nothing in the content-fetch path ever constructs
  it. Since these are `fetch-content` failures, not `performAction`
  failures, our own code is very unlikely to be the direct source of this
  specific error for these items.
- **Leading, unconfirmed hypothesis: symlinks.** Cocoa 3328 paired with a
  content-fetch operation that never reaches the extension is consistent
  with fileproviderd itself deciding a given item's *type* doesn't support
  ordinary content fetching — and `design.md` §6 confirms this codebase
  does map DirEntry symlinks to `.symbolicLink`
  (`Item.swift`), a content type FileProvider may handle differently than
  regular files. The P0 test fixture already includes one deliberately
  (`link-to-readme`, `design.md` §11 P0), so symlinks are a real, modeled
  case, not an oversight — but whether *this specific* live archive's
  symlinks are what's failing is not confirmed.
- **Could not confirm item types directly this session.** `kvdump -item
  <id>` against the live domain's `store.bbolt` timed out — expected per
  `design.md` §5.2: the store's OS file lock is held for the domain's
  entire lifetime, so external inspection needs the domain safely
  quiesced first (not attempted here — the domain was live and in active
  use).
- **A full-repo item-type census is not a reasonable diagnostic
  shortcut**: `kopia snapshot list rjkroege@adaskin:/a` shows the latest
  snapshot is **3,101,386 files across 1,241,176 dirs, 9 TB** — a
  recursive `kopia ls -r` (or any full-tree walk) over that is a
  multi-minute-to-hour operation against the real repository backend, not
  an appropriate quick check. Confirming the symlink hypothesis needs
  targeted `kvdump` lookups of the actual 212 affected IDs (available from
  a fresh `fileproviderctl dump`), not a blind full-tree scan.

## Task

1. Next time the "Archive" domain can be safely stopped (removed or the
   app quit with no risk of losing in-flight state — check `kvdump -meta`
   / `delta/` for dirty items first, per runbook.md §6), run `kvdump
   -item <id>` for a sample of the 212 affected IDs (re-fetch the current
   list via `fileproviderctl dump <domain-id>` first, since IDs could in
   principle change) and confirm whether they're symlinks, a particular
   file type, or something else entirely.
2. If symlinks are confirmed: check whether `Item.swift`'s capability
   advertisement for `.symbolicLink` items is requesting/allowing a kind of
   content fetch FileProviderReplicatedExtension can't actually service for
   that type (capabilities like `.allowsReading` combined with
   `contentType = .symbolicLink` — cross-check against Apple's own
   NSFileProviderItem documentation for the two ever needing different
   treatment), or whether this is an inherent, expected characteristic of
   how the framework handles symlinked items that has no real fix.
3. Determine user-facing impact: does this ever surface to the user (a
   stuck spinner, a Finder error banner on the specific items) or is it a
   purely background retry-queue artifact with zero visible symptom? Test
   by locating one of the 212 affected paths in Finder (via the item ID →
   path mapping `kvdump`/`fileproviderctl dump` gives) and observing it
   directly.
4. Either fix the root cause (if it's a real bug in our capability/type
   mapping) or, if it's an inherent/unfixable characteristic, document it
   in `runbook.md` §5 or `prompts/skills-reconciliation-monitoring.md`'s
   "Known permanent floor" section so future monitoring sessions don't
   re-flag a stable 212 as a fresh concern.
5. Re-confirm stability: compare the count across another full app
   restart/reload once this issue's own investigation is done, the same
   way this issue's own baseline was established.

## Acceptance criteria

- [ ] Root cause identified — symlinks confirmed or ruled out via `kvdump`
      against a safely-quiesced domain, not guessed.
- [ ] User-facing impact determined (visible symptom vs. silent background
      retry artifact).
- [ ] Either fixed, or documented as an accepted, inherent floor in
      `runbook.md`/`skills-reconciliation-monitoring.md` so it stops
      looking like an open question every time someone checks
      reconciliation state.
- [ ] Confirmed still stable (not growing) across at least one more
      restart/reload cycle after this issue's own changes (if any) land.

## Notes

- Found purely incidentally, by unusually thorough monitoring-script
  verification (comparing per-domain `fileproviderctl dump` output
  before/after an unrelated restart) — not something anyone was looking
  for. A good example of why `prompts/skills-reconciliation-monitoring.md`'s
  checklist (stream reset / 🛑-vs-expired / drains-or-not) is worth running
  in full even for a routine restart, not just during active incidents.
- Deliberately not chased further at discovery time: fixing or even fully
  diagnosing this was out of scope for the session that found it (063's
  live deployment), and confirming the symlink hypothesis needs a
  quiesced-domain `kvdump` session, which risks nothing but wasn't set up
  to do speculatively mid-investigation.
- Not currently urgent: stable count, isolated to background retry
  bookkeeping, no evidence yet of user-visible impact or of it
  contributing to a reconciliation storm (`stream reset: no` throughout).
- **Count grew, 2026-08-28 (later same day): 212 → 254 (+42), not stable
  after all — but still not a storm.** Caught live by the reconciliation
  monitor from [[063-ui-for-cross-domain-putback-send-extension]]'s
  session. `stream reset: no` throughout, `fileproviderd`/`Provider.appex`
  both at 0% CPU when checked (not actively churning), and — importantly —
  every one of the 42 new throttled entries carries the exact same error
  text as the original 212 ("The requested operation couldn't be
  completed because the feature is not supported."), not a new failure
  mode. `extension-stderr.log` around the same window shows ordinary
  `item(for:)` traffic including several `.ROM`/`.DSK`/`.DLL`/`.GID`/`.EXE`
  names (`APL24WIN.ROM`, `PRODOS_2.DSK`, `ADM_CONV.DLL`, `APL24WIN.GID`,
  `APL24WIN.EXE` — plausibly an archived Apple II emulator install,
  interspersed with ordinary `DSCN*.JPG` photo browsing) — consistent with
  something (the user, Spotlight, a Finder preview) walking into a
  previously-untouched part of the Archive tree and finding more items
  with the same unexplained characteristic, not a new or escalating
  problem. **Revises the "stable count" framing above**: this floor is not
  fixed, it grows as more of the tree is visited — but growth tracks
  *exposure*, not runaway retries, so still doesn't look like a storm.
  Correlation only, not confirmed: whether these specific `.ROM`/`.DSK`
  files are symlinks (this issue's leading hypothesis) was not checked
  directly (same `kvdump`-needs-a-quiesced-domain limitation as before).
