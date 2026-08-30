---
id: 054
title: "Delete `.snapshots/` entirely; browse history by mounting one chosen snapshot as its own ephemeral read-only domain"
status: done
priority: high
type: refactor
created: 2026-08-18
updated: 2026-08-30
tags: [snapshots, spotlight, indexing, fileproviderd, reconciliation, domain-model]
---

## Goal

Remove the `.snapshots/<timestamp>/` virtual subtree (design.md §Q3) from
every domain, full stop — not make it optional, not scope it down, delete
the machinery. Replace history browsing with an explicit, on-demand action:
"Restore from…" picks one manifest from the source's history and mounts
*that single snapshot* as its own separate, ephemeral, fully read-only
`NSFileProviderDomain` — a plain, flat, immutable tree, structurally
identical to an ordinary domain's root except it never changes and never
accepts writes. The user browses it, puts back or copies out what they
need, then removes the domain (or leaves it — it costs nothing extra to
enumerate/index beyond any other read-only mount of that size, exactly
once, not once per retained snapshot).

## Context

[[048-reconsider-snapshots-default-off-separate-domain]] already
established, from the 2026-08-16/17 storm investigation, that
`.snapshots/<ts>/` is the root cause of unbounded indexing cost: it exposes
**every retained snapshot's entire tree**, and because kopia dedups content
but not FileProvider item identity, each retained snapshot is a distinct,
fully-enumerable `snap:<manifestID>:<path>` item chain. Indexing cost scales
with retention depth × tree size, not tree size alone, and there is no
FileProvider API to exclude any of it from Spotlight (048's Context,
verified against the framework headers directly).

048's fix keeps the same shape — a `.snapshots/<ts>/` subtree, just moved to
a separate companion domain and scoped to a user-picked *subset* of
manifests instead of all of them. That bounds the multiplier but doesn't
eliminate it: picking N snapshots in the companion still creates N
separately-enumerable trees, still needs the picker to persist a *set* and
support adding to it later, and still needs `.snapshots`'s change-feed
machinery (`snapshotFolders`, `snapshotsBaseline`, `snapshotsChanges`,
`reportedSet`) — all of which exists to answer "which manifests are
currently exposed," a question this proposal makes moot by exposing exactly
one, chosen at mount time, that never changes for the life of that domain.

**Live evidence for doing this found today (2026-08-18)**, independent of
048's original storm: while re-running the storm-recurrence experiment
(`open-work.md`) against a freshly re-added domain (new domain, `.snapshots`
never touched before), the very first `fileproviderctl dump` — taken ~90
seconds after domain creation, before any user activity — already showed
**68 reconciliation entries, all `⧗parentCreation`**, every one of them a
`.snapshots/<manifestID>` placeholder waiting on its parent
(`fileID(221615417)`, the `.snapshots` directory itself) which was itself
stuck retrying `itemNotFound(.snapshots)` against fileproviderd's own
FileTree. Confirmed this is not transient: checked again ~6 hours later
(reconciliation count now driven by real delete activity from ~68 up into
the 400s and back down as deletes settled) and the same `.snapshots`
`itemNotFound` entry was still present, retry count climbed to 14, backoff
now over an hour. **A brand-new domain, on the current `main`
(`3ab2a2c5`), cannot materialize `.snapshots` at all and never recovers on
its own** — a live, present-tense bug on top of 048's indexing-cost
argument, and exactly the kind of permanently-stuck reconciliation floor
that makes "is the count back to baseline yet" hard to answer during any
future storm-recurrence watch. Removing `.snapshots` removes this bug by
removing what it's a bug in.

## What already exists (verified against current `main`, 2026-08-18)

The single-manifest-hydrate primitive this proposal needs is **already
implemented**, just not wired to domain-open:

- `Repo.LoadManifestInfo(ctx, manifestID)` (`gokopiafp/kopiafp.go:175`) loads
  one manifest by ID and returns its `RootEntry`, already used by the
  lineage-ancestry walk (047).
- `Repo.ManifestRoot(ctx, manifestID)` (`gokopiafp/kopiafp.go:162`) is the
  same thing pre-encoded as placeholder-compatible JSON — what
  `.snapshots/<ts>/` uses today to serve a historical root
  (`session/snapshots.go:105` `manifestRoot`).
- `Repo.ListSnapshotManifests(ctx, source)` (`gokopiafp/kopiafp.go:110`) is
  already exposed to Swift as the `snapshot.list` op
  (`session/ops.go:293` `opSnapshotList`, dispatched at
  `session/session.go:447`) — this is the data source for a manifest
  picker; no new Go↔Swift surface needed for listing.
- `DomainConfig` (`app/Shared/SharedConstants.swift:86`) already has
  `readOnly: Bool`; `DomainModel.addDomain` (`app/KopiaBrowser/DomainModel.swift:419`)
  already wires a read-only domain through to `NSFileProviderManager.add`.
  What's missing is a way to say *which* manifest a read-only domain is
  pinned to — today `readOnly` only affects whether writes are rejected
  (`Session.readOnly`, checked in `opPutBack` and the write ops), the
  domain still resolves to **latest**, same as a normal domain.
- `Manager.opRepoOpen` (`session/session.go:633`) always hydrates from
  `r.LatestSnapshot(ctx, a.Source)` (`session/session.go:691`) on first
  open — there is currently no code path that opens a session pinned to an
  older manifest at all.

So the core of this proposal is: **thread a manifest ID through the one
existing code path that already knows how to load an arbitrary manifest's
root**, and delete everything that exists solely to serve the
always-show-every-retained-snapshot subtree.

## Task

1. **`repo.open` gains an optional `manifestID` arg.** When present,
   `opRepoOpen` hydrates the store from `r.LoadManifestInfo(ctx, a.ManifestID)`
   instead of `r.LatestSnapshot(ctx, a.Source)` (`session/session.go:689-701`).
   A session opened this way is inherently `readOnly` (reject at open time if
   the caller sets `manifestID` without `readOnly: true` — pinning to a
   fixed manifest and allowing writes makes no sense) and should skip
   `rebaseToLatest`/poll entirely: the whole point is that this view never
   changes, so there is nothing to poll for (design Q4's 15-minute manifest
   poll is pure overhead here).
2. **Delete `.snapshots/` machinery, not gate it.** Remove
   `session/snapshots.go`'s historical-subtree code —
   `snapshotFolders`, `snapshotsBaseline`, `snapshotAnchorValue`,
   `snapshotsChanges`, `reportedSet`/`setReported`, `histCache`,
   `encodeHistID`/`decodeHistID`/`isHistoricalID`, `enumerateHistorical`,
   `historicalItem`, `resolveHistEntry`, `readHistorical` — and the
   `"snapshots.*"` dispatch entries in `session.go`. A domain opened at a
   pinned manifest doesn't need historical-ID encoding at all: every item in
   it *is* the live tree of that domain, addressed the same way a normal
   domain's items are, just permanently clean/undirtyable. This is
   meaningfully less code than 048's version, which keeps this machinery
   and only bounds/relocates it.
3. **App UI: "Restore from…" action**, not a persistent per-source toggle.
   Available from a domain's context menu or the app's domain list. Calls
   `snapshot.list` on that domain's open session (or opens a throwaway
   session against the same source if none is open — `snapshot.list` only
   needs read access) to populate a picker (timestamp + description),
   creates a new `DomainConfig` with a new field (`pinnedManifestID:
   String?`) set, `readOnly: true`, and a generated display name like
   "`<name>` @ `<timestamp>`". No persisted *set* to manage — each mount is
   independent, and the user can create as many or as few as they want,
   removing each via the existing remove-domain flow when done.
4. **Cross-domain "put back."** `history.putback`
   (`session/putback.go` `opPutBack`) currently grafts within one session
   because `.snapshots/<ts>/<path>` items live in the same domain as the
   live tree they're pushed back into. Once the historical view is a
   separate domain, putback needs to: resolve the item's path within the
   pinned-manifest domain (trivial — it's just that domain's normal
   path-from-root, no `snap:` ID decoding needed since there's no per-item
   manifest tag to carry), then find the sibling r/w session for the same
   underlying source via `Manager.sessions` (`session.go:311-317`, already a
   `map[uint64]*Session` the Manager holds — matching on `Session.source`
   equality is the natural key) and graft into *its* store using the same
   content-addressed-reference mechanism `opPutBack` already uses
   (`resolveHistEntry` → `DirEntry` → grafted-by-reference record). If no
   r/w session for that source is currently open, fail with a clear
   "open `<name>` first" error rather than silently opening one — opening a
   domain has side effects (hydration, debounce recovery) that shouldn't
   happen as a side-channel of a put-back call.
5. **Deletion-recovery UX updates** (design.md §Q3/§Q9, currently "no trash;
   users copy files back out of `.snapshots/<older>/`"): becomes "no trash;
   Restore from… the snapshot before the deletion, copy or put back." Update
   the design doc's Q9 resolution line (`prompts/design.md:552`) once this
   lands.

## Acceptance criteria

- [x] A freshly added r/w domain's root enumeration contains no
      `.snapshots` entry and no `.snapshots`-shaped `dir.enumerate` or
      reconciliation traffic, ever — verified live via `fileproviderctl
      dump` immediately after domain creation (this is the exact
      reproduction that surfaced today's `itemNotFound(.snapshots)` finding;
      re-run it as the regression check). **Live-verified 2026-08-27** (user
      manual check against the running production domain) in addition to the
      earlier code-complete state (`opDirEnumerate` no longer injects a
      `.snapshots` entry at root — `gokopiafp/session/ops.go`).
- [x] `session/snapshots.go`'s historical-subtree functions are deleted
      (not `#ifdef`'d off); `grep -rn "snap:" gokopiafp/session/` after the
      change should only match the pinned-manifest-domain's ordinary item
      IDs, not historical-ID encoding. Verified: the grep now matches
      nothing at all (no more `snap:`-prefixed ID scheme of any kind — a
      pinned domain's items are ordinary store item IDs, ID-shape
      indistinguishable from a live domain's).
- [x] "Restore from…" creates a new read-only domain pinned to a chosen
      manifest (`DomainModel.addRestoreDomain`, wired to the picker's r/o
      toggle); that domain's `repo.open` never issues a manifest-list poll
      (design Q4's 15-min timer is skipped for pinned-manifest sessions —
      `Extension.session()` checks `DomainSession.isPinned` before starting
      the timer; `Session.poll`/`rebaseToLatest` also short-circuit
      Go-side as defense in depth).
- [x] `history.putback` works cross-domain: grafting an item from a
      pinned-manifest domain into its sibling r/w domain's store produces a
      `CleanReuse` record (no re-hash, no re-upload) identical to what
      today's same-domain putback produces — confirmed by
      `TestPutBackGraftsWithoutMaterialization` (`gokopiafp/session/putback_test.go`),
      which asserts `CleanReuses > 0`/`DirtyFileOpens == 0`/`CleanFileOpens == 0`
      on the destination's next snapshot, the same assertions the old
      same-domain version made. **Live cross-check (2026-08-27, user manual
      test) surfaced two real bugs** the go-test suite doesn't catch — see
      [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]]
      for root cause, fix, and the test-gap each one exposes. Not closing
      this box on the strength of the go-test suite alone anymore; leave open
      until 062 lands and a fresh live cross-check (`cmd/actionaudit`) is
      clean. **2026-08-27 update: 062's two bugs are fixed and (the
      error-code one) live-verified, but a live-check attempt surfaced a
      bigger blocker underneath both of them** —
      [[064-cross-domain-putback-separate-processes-per-domain]]:
      fileproviderd hosts each domain in its own OS process, so the
      in-memory sibling lookup `history.putback` depends on
      (`Manager.readWriteSibling`) can never find the sibling domain's
      session live, at all, regardless of 062's fixes. This box stays open
      until 064 lands, not just 062. **2026-08-28 update: `cmd/actionaudit`
      finally run against the live domain (`-since` scoped to today), now
      that [[063-ui-for-cross-domain-putback-send-extension]]'s app-based
      Put Back gave put-back its first real live traffic — not clean (5
      missing, 3 unexplained). Root-caused and filed as
      [[069-putback-graft-bypasses-modified-tracking]]: every put-back
      graft bypasses the store's `modified` tracking, a distinct bug from
      046/047. This box stays open until 069 lands and a fresh
      `cmd/actionaudit` run is clean — do NOT close on the strength of a
      successful live graft alone; the graft working is necessary but not
      sufficient, exactly what today's run demonstrated.** **2026-08-30:
      closed.** [[069-putback-graft-bypasses-modified-tracking]] landed
      (`Store.Graft` replaces the `Register` reuse) and was live-verified
      the same day: a real cross-domain put-back (from "Pictures @ Dec 25,
      2024" pinned into the "a" r/w domain) now logs `[snapshot] modified
      going into upload` for the graft, and a `-source`-scoped
      `cmd/actionaudit` run afterward came back **0 UNEXPLAINED, 0
      MISMATCH** (the one MISSING finding was a `-store`-unavailable
      path-resolution artifact, confirmed via a direct `kopia diff`
      cross-check, not a real gap). Checked above.
- [x] Existing `.snapshots` tests (`historical_test.go`,
      `touched_containers_test.go`, `write_test.go`'s
      `TestWriteIntoHistoryRejected`) are replaced with pinned-manifest-domain
      equivalents, not left asserting removed behavior. `historical_test.go`
      → `never_index_test.go` (the live-`.git`-sentinel and working-set
      op-dispatch coverage that survives); `touched_containers_test.go` kept
      in place, retargeted at the renamed `workingset.changes` op;
      `TestWriteIntoHistoryRejected` → `TestPinnedManifestDomain`. Also
      rewrote `snapshots_test.go` and `putback_test.go` (not named above but
      equally full of now-removed-behavior assertions). `go test ./...` and
      `go test -race ./session/...` both green; `make test-swift` and
      `make test-swift-app` both green.

## Relationship to 048

This is an alternative to [[048-reconsider-snapshots-default-off-separate-domain]],
not a refinement of it — both start from the same root-cause diagnosis
(exposing retained history costs indexing/reconciliation overhead per
snapshot, unboundedly) but 048 keeps the `.snapshots/<ts>/` shape and scopes
its *audience* (a separate domain) and *extent* (a picked subset), while
this proposal removes the shape entirely (one manifest per domain, chosen
at mount time, no persisted set, no change-feed). If this lands, 048's
picker-with-persisted-scope design and its `.snapshots`-companion framing
become unnecessary — 048 should be closed as superseded rather than
implemented alongside this. Pick one; implementing both would mean
maintaining two different history-browsing UX and code paths for the same
problem.

## Notes

- **Status update, 2026-08-27**: user manually live-verified the
  no-`.snapshots`-at-root acceptance criterion against the running
  production domain — checked off above. Also manually exercised
  cross-domain `history.putback` live and found it broken in two ways
  (missing-path-hierarchy recreation invisible to Finder; sibling-not-open
  reported as a generic connection failure). Root-caused both against
  current code and filed
  [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]]
  with fix + test proposals; un-checked the cross-domain-putback AC above
  until that lands and a fresh live cross-check is clean. Also filed
  [[063-ui-for-cross-domain-putback-send-extension]] for the still-missing
  UI affordance to put back into a *different* domain than the auto-detected
  same-source sibling.
- **Status update, 2026-08-26**: implementation landed on branch
  `054-ondemand-readonly-snapshot-picker`. UI iterated first (see that
  branch's commit history) into `app/KopiaBrowser/SnapshotPickerView.swift` —
  a tree of the app's domains with their snapshot history nested underneath,
  now the app's whole window content; repository connection moved to a
  toolbar/File-menu "Pick Backing Repository" dialog. Then the backend:
  Go-side `manifestID` threading through `repo.open`
  (`gokopiafp/session/session.go`), deletion of the `.snapshots` historical
  machinery (`gokopiafp/session/snapshots.go` rewritten — see its own header
  comment), cross-domain `history.putback`
  (`gokopiafp/session/putback.go`, `Manager.readWriteSibling`), and the
  Swift-side wiring (`DomainConfig.pinnedManifestID`, `Extension.swift`'s
  poll-timer skip, the PutBack action's sibling-domain signaling,
  `Provider/Info.plist`'s activation rule widened to `TRUEPREDICATE` since a
  pinned domain's items are no longer distinguishable by ID shape — the
  Go/Swift session-kind checks are the real gate now, not the Finder menu
  predicate). One deliberate scoping choice not spelled out in the Task
  section above: the picker's top-level rows are the app's *existing*
  `DomainConfig` entries (what the old always-visible "Domains" section
  showed), not a live scan of every source in the connected repository —
  this issue's task 3 only asked for "Restore from…" on an already-known domain, and
  building "discover unmounted sources repo-wide" felt like unrequested scope
  beyond this issue.
  **Deliberately not done this session**: no live redeploy to the running
  production domain (`make app` + Reload Extension) — the acceptance
  criteria's `fileproviderctl dump` regression check and `cmd/actionaudit`
  cross-check both need that and are still open. Do those before closing
  this out; see this file's Acceptance criteria section for exactly which
  boxes are code-complete-but-not-live-verified.
  **Known follow-up, found but not fixed**: `tools/testsnap.sh` (its
  `folders`/`nfolders`/`state`/`accept` subcommands) and the P6-era parts of
  `prompts/runbook.md` §3 still assume `$MOUNT/.snapshots` exists
  (`find "$MOUNT/.snapshots" ...`) — both now test/document removed
  behavior. Left alone rather than rewritten blind in the same pass as the
  removal; needs a redesign for the pinned-domain model (there's also no
  scripting hook yet for creating a pinned/"Restore from…" domain
  non-interactively, which any replacement acceptance script would need).
- **Status update, 2026-08-21**: the reconciliation *storm* this issue was
  filed alongside is now resolved (see
  [[053-eisdir-contentpath-retry-storm]], live-verified over ~74 hours) —
  that resolution does **not** touch this issue's own live bug (a
  brand-new domain's `.snapshots` never materializing, `itemNotFound`
  permanently backing off but never recovering). That specific floor was
  still present and unchanged throughout the entire multi-day watch used to
  close 053 (see `open-work.md`'s final entries before it was retired).
  This issue stays open on its own merits.
- Independent of the ancestor-Base-refresh and lineage-tracking work in
  [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]] — this is
  about exposure/indexing cost and a live materialization bug, not
  delete-resurrection correctness. Don't conflate the two.
- The `.git/annex/objects/` exposure that motivated 048 is orthogonal here
  too: a `.kopiaignore` fix at the source is still worth doing independently
  (048's Notes), and still doesn't substitute for removing the
  always-on multiplication this issue targets.
- Re-verify every file:line/API citation above against current `main`
  before relying on it — written same-day as the finding, but the code
  will have moved by the time this is picked up.
