---
id: 048
title: "`.snapshots/` should not exist by default: make history browsing an explicit, separately-created read-only domain scoped to chosen snapshots, with a cross-domain put-back"
status: superseded
priority: high
type: refactor
created: 2026-08-17
updated: 2026-11-08
tags: [snapshots, spotlight, indexing, fileproviderd, reconciliation, domain-model]
---

## Closed (2026-11-08)

Was `moot`; closed at the user's request, superseded by 054 (see the Moot note below).

## Goal

Stop `.snapshots/` from existing, by default, as an always-on subtree of every
read-write domain. Replace it with an explicit, user-initiated flow: a
separate, fully read-only domain ("KopiaBrowser Snapshots for `<name>`"),
created via an app UI button, scoped to a user-chosen subset of the source's
retained snapshots — not automatically every one, forever. A domain with no
`.snapshots` companion created has nothing for the system to walk or index
beyond its own live tree.

## Context

Found live, 2026-08-16/17, while verifying [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]:
a reconciliation storm (`fileproviderctl dump`: `stream reset: yes`,
reconciliation entries growing from 730,879 → 1,250,226 over the session,
`fileproviderd` sustained at 94–199% CPU) traced to `fileproviderd` grinding
through SQLite WAL work (`walFindFrame` dominating a live `sample`) against
its own tracking database for this domain. Root chain, in order of actual
causal weight (see 047's Implementation section and the live investigation
transcript for the full evidence trail — not repeated in full here):

1. **`.snapshots/<ts>/` (design.md §4/Q3) exposes every retained snapshot's
   entire tree, fully recursively enumerable, with no way to exclude any of
   it from indexing.** One of the domain's sources is a git-annex working
   tree; nothing excluded `.git/annex/objects/` (git-annex's 2-level
   hash-bucket object store — tens of thousands of small directories) from
   being snapshotted. `.snapshots/` then walks that structure **once per
   retained snapshot** — kopia dedups the underlying content across
   snapshots, but each snapshot's `.snapshots/<ts>/.../.git/annex/objects/…`
   path is still a distinct, separately-enumerable FileProvider item chain
   (`snap:<manifestID>:<path>` IDs), so the indexing cost multiplies by
   retention depth.
2. **Confirmed, not assumed: there is no FileProvider API to exclude an item
   or a domain subtree from Spotlight indexing.** Checked the actual
   `FileProvider.framework` headers on disk (`NSFileProviderItem.h`,
   `NSFileProviderItemCapabilities`, `NSFileProviderDomain.h`,
   `NSFileProviderReplicatedExtension.h`) — indexing eligibility is
   documented as tied to what the extension exposes via enumeration/the
   working set, full stop. The classic local-filesystem dot-prefix exclusion
   convention (`.snapshots` already starts with a dot) is **not** honored on
   this path either — live `dir.enumerate` traffic showed Spotlight walking
   straight into it regardless. So "exclude `.snapshots` from indexing" is
   not achievable as a targeted fix; not creating the exposure in the first
   place is the only lever that actually exists.
3. A real, separate, already-fixed-in-source bug
   ([[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]'s
   `store.ErrParentNotFound` classification fix) plausibly *triggered* this
   specific storm: a rapid retry loop of `item.create` against a stale
   `.snapshots`-rooted parent ID was reported as `op-failed` →
   `.serverUnreachable` (transient) instead of a permanent rejection — the
   same shape as the 2026-08-11 "pi-game-boy" incident (`runbook.md` §2).
   That fix reduces *triggering* frequency but does nothing about the
   underlying exposure this issue is about: even correctly-classified
   errors don't stop Spotlight from being handed an enormous, low-value tree
   to index once a domain has any git-annex-shaped (or similarly
   deep/sparse) content anywhere in its retained history.

`.snapshots/` was scoped in design.md Q3 as "a requirement (not deferred)"
with retention thinning propagating as deletions — the retention-thinning
piece is unaffected by this issue; only *default visibility/existence* and
*scope* change.

## Task

Four pieces, per the user's own framing of the fix:

1. **`.snapshots/` does not exist by default.** A normal read-write domain's
   root no longer contains a `.snapshots` entry unless a companion has been
   explicitly created (see #2). This likely means: `SnapshotsID`
   (`gokopiafp/session/snapshots.go`) and the working-set/`.snapshots`
   change-feed machinery (`snapshotFolders`, `snapshotsBaseline`,
   `snapshotsChanges`, the `"snapshots.*"` ops in `session.go`'s dispatch
   table) become conditional on the domain actually having a
   snapshots-companion configured, rather than unconditionally wired into
   every domain's root enumeration.
2. **App UI: a button that creates "KopiaBrowser Snapshots for `<name>`"** —
   a new, separate `NSFileProviderDomain`, fully read-only (`DomainConfig`
   already supports `readOnly: Bool`, `DomainModel.addDomain` — this is
   existing machinery, not new), pointed at the **same source** as the
   corresponding r/w domain (same underlying kopia repository content).
3. **Pressing the button first shows a dialog to pick which snapshots to
   include** — not "every retained snapshot, forever" as today. Needs: a
   way to list a source's manifest history for the picker (`snapshot.list`
   op / `ListSnapshotManifests` already exist), a persisted, *bounded* set
   of chosen manifest IDs the new domain's `.snapshots/` companion actually
   exposes (contrast with today's `reportedSet`/`currentManifestIDs`, which
   track *all* current manifests unconditionally), and a way to add more
   later without recreating the domain.
4. **A "put back" right-click action on a file in this read-only tree
   updates the corresponding r/w domain.** `history.putback`
   (`gokopiafp/session/putback.go`) already does exactly this *within one
   session* (grafts the historical DirEntry straight into the live store by
   reference — no re-upload, no re-hash, `design.md`'s "Q3 follow-up").
   Splitting `.snapshots` into a separate domain makes this **cross-domain**:
   the read-only session doesn't have the r/w domain's store open. Needs a
   new op shape (`Manager` already holds a registry of all open sessions
   keyed by handle — resolving "the r/w domain for this source" and
   grafting into *its* store via the same content-addressed-reference
   mechanism is the natural extension, not a redesign of the grafting logic
   itself).

## Acceptance criteria

- [ ] A freshly added r/w domain's root enumeration contains no
      `.snapshots` entry, and no `.snapshots`-related polling/working-set
      traffic occurs for it, until a companion is explicitly created.
- [ ] The app UI button creates a new, separate, read-only domain scoped to
      user-selected manifests; the picker dialog lists the source's
      snapshot history and persists the chosen subset.
- [ ] `history.putback`'s existing content-addressed graft mechanism (no
      re-upload/re-hash) works cross-domain, from the read-only snapshots
      domain into its corresponding r/w domain.
- [ ] Live re-verification: a domain with no snapshots-companion created
      shows zero `.snapshots`-shaped `dir.enumerate` traffic in
      `extension-stderr.log`, confirmed against a real (not synthetic)
      Spotlight-indexing pass, not just `go test`.
- [ ] `gokopiafp/cmd/actionaudit`/`kvdump` and the existing `.snapshots`
      test suite (`historical_test.go`, `touched_containers_test.go`,
      `write_test.go`'s `TestWriteIntoHistoryRejected`, etc.) updated to
      match the new default-off/scoped-selection model rather than
      assuming `.snapshots` is always present and always-complete.

## Notes

- **Moot, 2026-08-30**: [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]]
  was implemented and is now `status: done`, exactly the "if 054 is
  implemented, this issue should be closed as superseded" call the
  2026-08-18 note below already made. 054 removes the `.snapshots/<ts>/`
  shape this issue's own proposal would have kept (just companion-domained
  and subset-scoped) entirely — a normal domain has no `.snapshots` entry
  at all, exposure/indexing cost is a non-issue by construction, and
  cross-domain put-back (this issue's Task 4) shipped via 054/062/064/069.
  Closed as superseded, not done — the fix that landed is 054's design, not
  this issue's own.
- **Status update, 2026-08-21**: the acute reconciliation-storm symptom this
  issue was originally motivated by is resolved — see
  [[053-eisdir-contentpath-retry-storm]] and [[049-snapshots-spotlight-mitigation-cheap-tactics]],
  both confirmed live via a ~74-hour no-recurrence watch (former
  `open-work.md`, now folded into those two files). This issue itself
  remains open: the cheap tactics in 049 reduce indexing cost for `.git`
  trees specifically, they don't remove the underlying exposure (every
  retained snapshot's entire tree, still fully enumerable, still no
  FileProvider API to exclude it) — a *different* deep/sparse source in the
  future would hit the same wall. Downgrade from "actively firing" to
  "structural defense-in-depth, not urgent."
- **Alternative proposal, 2026-08-18**:
  [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]] takes
  the same root-cause diagnosis further — instead of a companion domain
  scoped to a *picked subset* of manifests (still `.snapshots/<ts>/`-shaped,
  still multiplies by however many are picked), it deletes the
  `.snapshots/<ts>/` shape entirely and mounts exactly one manifest per
  ephemeral read-only domain, created on demand via a "Restore from…"
  action. Also documents a live, present-tense bug found the same day: a
  brand-new domain on current `main` cannot materialize `.snapshots` at all
  (`itemNotFound`, never recovers). If 054 is implemented, this issue should
  be closed as superseded rather than done alongside it — pick one.
- This does not change retention-thinning propagation (design.md Q3: kopia
  thinning an old manifest still surfaces as a deletion of that manifest's
  `.snapshots/<ts>` subtree) — only for manifests that were ever *chosen* to
  be in a companion domain's scope in the first place.
- Independent of, but discovered alongside, the ancestor-Base-refresh and
  lineage-tracking work in [[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]
  — this issue is about exposure/indexing cost, not delete-resurrection
  correctness. Don't conflate the two when picking this up.
- The `.git/annex/objects/` exposure that surfaced this is itself worth a
  `.kopiaignore` fix at the source (excluding `.git/` from the
  `musics-annex` snapshot source going forward) — that's an operational
  fix outside KopiaBrowser's own code, orthogonal to this issue, and does
  not substitute for it: *any* source with a deep/sparse directory shape
  anywhere in its retained history hits the same problem today.
- Re-verify every file:line/API citation above against current `main`
  before relying on it — written same-day as the investigation, but the
  code will have moved by the time this is picked up.
