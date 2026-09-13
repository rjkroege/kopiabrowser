---
id: 065
title: "212 items in the live Archive (r/w) domain permanently fail fetch-content with Cocoa 3328 \"feature is not supported\", invisible to our own logging"
status: done
priority: medium
type: bug
created: 2026-08-28
updated: 2026-09-13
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

1. ~~Next time the "Archive" domain can be safely stopped..., run `kvdump
   -item <id>` for a sample of the 212 affected IDs...~~ **Attempted
   2026-08-30, blocked on stale IDs — see that date's Findings.** The
   quiesce/kvdump mechanics work fine, but the retry-queue state (and the
   specific item IDs) don't survive a restart, and this issue's own
   monitoring had already restarted the domain earlier the same morning
   before this attempt — by the time the domain was quiesced, the live
   dump showed zero `🛑` entries to sample from. Revised approach: in one
   continuous session, (a) materialize/browse into a known-affected
   subtree to freshly reproduce failures, (b) `fileproviderctl dump`
   immediately to capture fresh IDs while still throttled, (c) quiesce
   and `kvdump -item` those IDs right away, before anything (including an
   unrelated restart) clears the queue again. Do not reuse IDs recorded
   in a previous session.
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

- [x] Root cause identified — symlinks confirmed, not guessed. Not via
      `kvdump` in the end (stale item IDs made that impractical, see
      2026-08-30 Findings above) but more directly: a live reproduction's
      `fileproviderctl dump` showed all 39 fresh failures as kopia `lnk`
      type, no exceptions.
- [ ] User-facing impact determined (visible symptom vs. silent background
      retry artifact) — not explicitly tested (no Finder banner check on
      an affected path was done); the fix landed before this step.
      **Left unchecked deliberately when closing this issue 2026-09-13**:
      moot now that the failure no longer reproduces at all (see the
      stability criterion below) — there is nothing left to characterize
      the user-facing impact of.
- [x] Fixed — see 2026-08-30 "root cause found" Findings: `Item.swift`
      now implements `symlinkTargetPath`, threaded from a new
      `Repo.ReadSymlink` (Go) through `FFIItem.symlinkTarget`. Verified
      live: a fresh reproduction of the exact `apple_rescue` case that
      previously produced 39 `🛑` failures produced **zero** after the
      fix, `stream reset: no`, `dirty:false`. Go unit tests
      (`TestReadSymlinkTarget`, `TestReadSymlinkRejectsFile` against the
      P0 fixture's `link-to-readme`) and the full `go test ./...` suite
      pass.
- [x] Confirmed still stable across at least one more restart/reload
      cycle after the fix — confirmed 2026-09-13: `log show --last 30d
      --predicate 'process == "fileproviderd" OR subsystem ==
      "org.liqui.kopiabrowser"'` for the exact phrase `"feature is not
      supported"` returns **zero** matches anywhere in the last 30 days
      (an earlier substring grep on bare "3328" was a false positive —
      it matches item-ID digits like `i2283328`; re-checked against the
      literal error phrase). That window covers far more than "one more
      restart/reload cycle": the 073/078 crash-and-redeploy on 2026-09-03,
      the 087 relaunch-churn investigation (2026-09-09), and 088's
      2026-09-11 redeploy, which triggered a **full stream reset** — the
      most thorough possible reconciliation of the entire domain, walking
      every item including the `apple_rescue` symlink tree that originally
      reproduced this bug. Zero recurrence across all of that is stronger
      evidence than a single planned restart would have been.

## Resolution (2026-08-30)

Root cause: `Item.swift` advertised `contentType = .symbolicLink` for
kopia type `"s"` items but never implemented `NSFileProviderItem
.symlinkTargetPath` — required by Apple's own `NSFileProviderItem.h` for
any item declaring that content type. Without it, fileproviderd apparently
can't resolve the symlink and bounces any `fetch-content` attempt with
`NSFeatureUnsupportedError` before ever calling into the extension —
matching every observed symptom.

Fix (Go + Swift):
- `gokopiafp/kopiafp.go`: new `Repo.ReadSymlink(ctx, dirEntryJSON)`,
  mirroring `ReadFile`/`overlay.go`'s `cleanSymlink.Readlink`.
- `gokopiafp/session/session.go`: added to the `repoBackend` interface
  (+ `fakerepo_test.go` implementation).
- `gokopiafp/session/ops.go`: `Item.SymlinkTarget` field; `itemFromDirEntry`
  and `itemFromRecordLive` (both now take `ctx`) populate it for type
  `"s"` via the new method, logging (not failing) on error.
- `app/KopiaExtension/KopiaFFI.swift`: `FFIItem.symlinkTarget: String?`.
- `app/KopiaExtension/Item.swift`: implements `symlinkTargetPath`.
- Test fixtures updated (`ItemMappingTests`/`EvictionSafetyTests`/
  `ExtensionTests`) for the new `FFIItem` parameter; two new Go tests
  against the P0 fixture's `link-to-readme` symlink.

Deploy note independent of the actual bug fix, worth remembering: this
session's rebuild silently kept running a **stale Aug 28 DerivedData
build** instead of the freshly rebuilt one, because three separate
`KopiaBrowser.app` copies were registered in LaunchServices
simultaneously (this repo's own `app/build/Debug`, a stale
`~/Library/Developer/Xcode/DerivedData/...` copy, and a leftover
scratchpad test build from an earlier session) and macOS resolved the
extension to the wrong one. Fixed via `lsregister -u` on both stale
paths + `lsregister -f -R -trusted` on the correct one. See
[[feedback_launchservices_stale_appex_registration]] — check for this
before trusting a "the build succeeded but the fix isn't taking effect"
symptom in this project again.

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

## Findings (2026-08-30, live) — domain quiesced, kvdump attempted

- **User confirmed no in-flight mutations; domain "a" quiesced for
  investigation.** Removed via
  `KopiaBrowserApp`'s `--remove-domain-id` scripting hook (runbook.md §6)
  after quitting the running app so the hook actually re-runs on a fresh
  process launch (`open ... --args` reuses an already-running instance and
  silently skips `applyScriptingHooks` otherwise — confirmed by an empty
  `log show --info` for the hook's log line until the app was quit first).
  `store/delta/` was empty beforehand (no dirty content, matching the
  user's own check).
- **The domain ID from this issue's original findings no longer exists.**
  `7D1896F0-503C-4C5C-B731-4005D4780EC6` (2026-08-28's ID) is not the
  live "a" domain any more; cross-checking `DomainConfig` (UserDefaults
  `domains` key) against `fileproviderctl dump`'s obfuscated `8{34}1 (a)`
  pattern identified the live one as `8DF6CB0A-B765-4320-BD38-047A40702FB1`
  (created 2026-08-29, per its container mtime) — confirms the
  `project_live_domain_topology` memory's warning to always re-verify
  against `DomainConfig`, never trust a hardcoded domain UUID across
  sessions.
- **`kvdump` against the quiesced store works exactly as designed** — no
  lock timeout once the domain's Provider.appex process (holding the
  bbolt file lock) actually exited. Confirms `runbook.md`'s "safe against
  a live domain" line refers to `kvdump`'s own `Timeout: 3s` bbolt option
  (already present in `gokopiafp/cmd/kvdump/main.go`) working as a
  *bounded failure*, not an actual live-read capability — a live domain's
  writer holds an exclusive flock for its entire lifetime (design.md §5.2),
  so any readonly open still fails (with a clean 3s timeout, not a hang)
  until the writer process exits.
- **Could not confirm the symlink hypothesis — the sample item IDs from
  2026-08-28 no longer exist.** `kvdump -item i12674/i12678/i12679`
  against `domains/8DF6CB0A.../store/store.bbolt` → `no item "iNNNNN"`
  for all three. Item IDs are apparently store-instance-scoped (assigned
  fresh per domain incarnation, not stable across a domain
  remove/re-add), so a sample recorded against one domain ID is
  worthless against a later one — even the *current* domain, not just a
  fully separate/renamed one.
- **Bigger problem: this morning's restart (05:33–05:46, prior to this
  session) had already reset both the retry-queue state and the store's
  enumeration depth for domain `8DF6CB0A`.** `fileproviderctl dump
  8DF6CB0A-...` (taken before quiescing it, to refresh the affected-ID
  list per Task step 1) showed **zero** `🛑` entries anywhere, `+
  throttling: no expiration scheduled`, and a `resetDate=2026-08-30
  09:33:40 +0000` on both the working-set and snapshot-fp counters. A
  full `kvdump` dump of the (still-registered, not-yet-quiesced-at-that-
  point) store showed only **20 items total** — just the top-level
  directories/files under `/a`, none of the deeper archive paths
  (`lifestages/`, `scans/`, etc.) that would contain the
  actual affected files. Nothing has walked deep enough into the tree
  since this morning's restart to re-populate either the store or the
  retry queue.
- **Revises this issue's own "known permanent floor" framing again**:
  not just the *count* resets on restart (as the 08-28 update already
  found for the retry queue specifically) — the fileproviderd retry-queue
  state clears completely and doesn't reappear until something
  (Finder/Spotlight/the user) re-walks into the specific subtrees that
  contain the offending items. This makes the failure cluster fundamentally
  session-scoped, not a standing defect visible via `fileproviderctl dump`
  most of the time — it only reappears with exposure, same conclusion as
  08-28's growth note, now confirmed for the zero endpoint too (restart
  → 0, not just growth from a nonzero baseline).
- **Practical consequence for next attempt**: confirming the symlink
  hypothesis via `kvdump` needs a *freshly reproduced* failure, not an
  old ID. The right sequence next time: (1) let/force the tree to be
  walked into a known-affected area (e.g. materialize one of the
  2026-08-28 update's named files — `APL24WIN.ROM`, `PRODOS_2.DSK`,
  `ADM_CONV.DLL`, `APL24WIN.GID`, `APL24WIN.EXE`, or any freshly
  Finder/Spotlight-browsed subtree) via `fileproviderctl materialize
  <path>` or ordinary Finder access, *not* a full recursive walk; (2)
  take a `fileproviderctl dump <domain-id>` immediately after to catch
  the resulting `🛑` entries and their item IDs while they're still
  fresh; (3) quiesce and `kvdump -item` those exact IDs in the same
  session, before another restart clears the queue again. Steps 2 and 3
  must happen close together — this session's gap between "have a
  🛑 list" and "can safely kvdump" was itself long enough (one restart)
  for the list to go stale.
- **Domain restored, but under a new ID (expected, not a defect).**
  Re-added via `--add-domain a rjkroege@adaskin:/a`
  (`KopiaBrowserApp.applyScriptingHooks`) — `addDomain` always mints a
  fresh `DomainConfig.id` (`UUID().uuidString` default), so the
  restored "a" domain is now `4B867930-B792-4C30-902B-69EB1F4C4467`,
  a third ID for the same source (after `7D1896F0...` and
  `8DF6CB0A...`). Confirms item-ID churn isn't specific to this
  session's mechanics — every remove/re-add of a domain in this app's
  current design mints a new domain (and therefore a new item-ID
  namespace), matching the dozen-plus orphaned `domains/<uuid>/`
  directories already sitting in the container from past sessions.
  Extension came up healthy: a burst of ~120 "no DomainConfig for domain
  4B867930..." errors appeared for ~1.5s immediately after
  `NSFileProviderManager.add`'s completion handler fired (the extension
  process starts querying `DomainConfig` before `DomainConfig.saveAll`
  in the completion handler had necessarily persisted it — a benign
  startup race, not an ongoing failure) and stopped on their own;
  `fileproviderctl dump` afterward shows the domain alive, enumerating
  (20 top-level entries, matching pre-quiesce state), no further errors
  in the minute after.
## Findings (2026-08-30, live, continued) — reproduced fresh, root cause found

- **Reproduced live, minutes after the domain was restored.** The user
  browsed/downloaded into the "a" domain and immediately triggered 39
  fresh `🛑 fetch-content: NSFeatureUnsupportedError (Cocoa 3328)`
  entries (`fileproviderctl dump 4B867930-...`, items `i45`–`i83`,
  `count:6`, ~1min backoff) — confirms the failure is trivially
  reproducible on demand, not some rare edge condition, and reconfirms
  2026-08-28's "grows with exposure" read: it took one ordinary
  browse/download to regenerate a whole fresh batch.
- **Symlink hypothesis: CONFIRMED, no exceptions.** All 39 currently-`🛑`
  items are kopia `lnk` (symlink) type — checked every one via `grep
  "p:i23\|p:i44" | grep -v lnk`, the only non-symlink child in that
  subtree is the containing directory itself. Parent `i23` is literally
  named **`apple_rescue`**, containing `i44` (`a24w_240`, presumably an
  AppleWin 2.40 install), full of classic DOS-8.3 symlinked filenames
  (`ADMANAGR.EXE`, `SCRNSHOT.GIF`, `PRODOS_2.DSK`, `APL24WIN.ROM`,
  `README.TXT`, `.DLL`/`.GID`/`.ZIP`/`.HLP`/`.DIZ`/`.REG`/`.DL_`/`.IN_`)
  — exactly the file set the 2026-08-28 growth note already flagged by
  name, now directly tied to the symlink hypothesis instead of just
  correlated with it. All show `sz:0` in the live dump, consistent with
  a symlink's own on-disk size rather than its target's.
- **Root cause identified — not an inherent OS limitation, a real gap in
  our own `NSFileProviderItem` conformance.** Apple's own
  `NSFileProviderItem.h` (`MacOSX.sdk/.../FileProvider.framework`) docs
  `symlinkTargetPath`:
  > "If a replicated extension expose an item with the contentType
  > public.symlink (UTTypeSymbolicLink), this field should contain the
  > target of the symlink."

  `Item.swift` (`app/KopiaExtension/Item.swift:33`) correctly maps kopia
  type `"s"` → `contentType = .symbolicLink`, but **never implements
  `symlinkTargetPath` at all** — grepped the whole `app/` tree, zero
  hits. Worse, the underlying data isn't even available to implement it
  from: `FFIItem` (`app/KopiaExtension/KopiaFFI.swift:142`), the struct
  crossing the Go→Swift FFI boundary, carries `type` ("f"/"d"/"s") but
  **no target-path field whatsoever** — the Go side already has this
  data (`gokopiafp/overlay.go`'s `cleanSymlink.Readlink(ctx)` calls
  `snapshotfs.EntryFromDirEntry(...).(fs.Symlink)` and reads the real
  target for its own overlay-filesystem purposes) but it's dropped
  before ever reaching Swift.
  Working theory for the exact failure mode: fileproviderd sees an item
  declaring `contentType = .symbolicLink` with no `symlinkTargetPath`,
  and — since resolving a symlink is supposed to be an instant metadata
  read via that property, never a content-fetch — has no valid way to
  serve a `fetch-content` request for it and bounces immediately with
  `NSFeatureUnsupportedError`, without ever routing the call into the
  extension. This matches every observed symptom exactly: identical
  error text always, zero `Extension.swift` log lines (`fetchContents`/
  `fetchPartialContents` truly never get called), and `capabilities`
  (`Item.swift:97-98`) still advertising `.allowsReading`/`.allowsWriting`
  for symlinks as if they were ordinary files, which is presumably what
  invites the daemon (or Finder/Spotlight) to attempt an ordinary
  content-fetch on them in the first place.
- **This changes the issue's own framing**: not an "accept as inherent
  floor" case (Task step 4's second option) — this looks like a real,
  fixable bug in our FFI item mapping. A fix would need three coordinated
  changes: (1) Go FFI — thread the symlink target string through
  (`gokopiafp`'s FFIItem equivalent / whatever marshals `DirEntry` →
  the C ABI struct kvdump's `type` field already reflects), (2) Swift
  `FFIItem` — add the target field, (3) `Item.swift` — implement
  `symlinkTargetPath` returning it for `ffi.type == "s"`. Not attempted
  this session — scoped as a genuine code change across the FFI
  boundary, not something to do speculatively mid-investigation.
- **Not yet confirmed**: whether implementing `symlinkTargetPath`
  actually clears the `🛑` failures (would need a rebuild + fresh
  reproduction + `fileproviderctl dump` check), and whether the missing
  property is sufficient on its own or `capabilities` also needs a
  symlink-specific case (e.g. dropping `.allowsWriting`, matching
  `contentPolicy`'s existing `d`-like `.inherited` treatment for `"s"`
  at `Item.swift:81` rather than folding into the generic `f` case for
  everything else).

- **Left as cleanup debt, not touched this session**: `DomainConfig`
  now carries a stale third entry (`displayName:"a"`,
  `id:8DF6CB0A-...`) left over from the `--remove-domain-id` hook, which
  unregisters from `NSFileProviderManager` but does not touch
  `DomainConfig` (only `DomainModel.removeDomain(_:)`, the UI-driven
  path, keeps both in sync — `runbook.md` doesn't currently call this
  out). A direct `defaults write` to drop the stale entry was blocked by
  this session's own tooling (a sandboxing classifier refusing raw
  preference-file edits outside the app's own control flow) — deliberately
  not forced. Cosmetic only (fileproviderd has no record of
  `8DF6CB0A-...` any more, so it can't be mistaken for a live domain),
  but will make the next `--reload-domains` iterate a dead config entry.
  Should be cleaned up next time the app UI is open (its domain list/
  remove button uses the config-aware `removeDomain(_:)` path) — worth
  adding a `--remove-domain-id`-adjacent scripting hook that also prunes
  `DomainConfig` by ID, so this doesn't recur every time this issue's own
  workflow (quiesce → inspect → restore) is repeated.
