---
id: 083
title: "UI and system support to create a domain-slice for mounting purposes"
status: superseded
priority: medium
type: feature
created: 2026-09-04
updated: 2026-09-15
tags: [domain-model, fileprovider, performance, ui, scaling]
---

**Superseded 2026-09-15 by
[[091-subpath-domain-mounts-disjoint-slices-shallow-placeholder]].** All
five open tasks below (A-E) are answered there: A (data model) resolved as
`DomainConfig.subpath: String?`; B (Go/session-side scoping) bounded to
091's Task 3; C (UI) given concrete shape in 091's Tasks 1/4; D (sizing
guidance) folded in as 091's Task 6; E (overlap handling) resolved as
disjoint-only. Left in place as historical record, not deleted — see 091
for the current, actionable version of this work.

## Goal

Let a user mount a *subtree* of a kopia source as its own FileProvider
domain — a "slice" — instead of always mounting the entire source as one
domain. This session established, repeatedly and from several angles,
that `fileproviderd`'s own cost (CPU, reconciliation table size,
Spotlight indexing backlog) scales with the number of items tracked
*per domain*, not with total data volume in the abstract. Slicing a large
source into several smaller domains is a structural way to bound that
per-domain cost, rather than trying to make `fileproviderd` itself
tolerate a multi-million-item domain (which the evidence below suggests
may not be fully fixable from our side at all).

## Context

**The evidence this session actually gathered, not a hunch:**
[[079-survey-bulk-materialization-performance-levers]] profiled
`fileproviderd` directly (`sample`) and found ~42% of its time is real
compute against a table sized by domain item count, not idle;
[[080-measure-fileproviderd-backlog-size-proposal]] confirmed via direct
SQL access that domain "a"'s `reconciliation_table` holds 2,858,389 rows
— independently confirmed three separate ways (SQL count, the
`FPSpotlightIndexer`'s own total, and `fileproviderctl dump`'s own
reconciliation count); [[081-spotlight-indexing-performance-vs-icloud-drive-comparison]]
found the same 2.86M figure is what's driving a multi-million-item
Spotlight indexing queue for this one domain, and that iCloud Drive
(Apple's own reference implementation) never seems to face a domain
anywhere near this scale; the external research reviewed this session
(`~/Downloads/Investigating Slow Apple Fileproviderd Performance.md`,
cross-referenced into 079) independently corroborates that large domains
are the whole documented failure class for this daemon across every
third-party FileProvider integration (Dropbox, OneDrive, Nextcloud) —
not something specific to our implementation.

**Current data model has no concept of this.** `DomainConfig`
(`app/Shared/SharedConstants.swift:103`) is explicitly "one FileProvider
domain ↔ one (repository, snapshot source) pair" — `source` is "a fully
qualified kopia source, e.g. `user@host:/path`" with no sub-path/root
restriction. Every domain today mounts its entire source; there is no
existing mechanism to scope a domain to a subtree.

**This directly intersects the current branch's own work
(`064-cross-domain-putback-separate-processes-per-domain`)**: slicing
necessarily creates more cross-domain scenarios (multiple domains
potentially over the same underlying source, or over overlapping
subtrees), so whatever cross-process/cross-domain discipline 064 is
establishing for put-back needs to already account for — or be extended
to cover — sliced domains, not be designed against a "one domain per
source" assumption that slicing breaks.

**Also intersects**:
[[072-rw-mount-side-effects]] (project memory: mounting any source
read/write can commit a real snapshot even with zero edits — if two
slices overlap or a slice and its full-source domain coexist, this
side-effect risk compounds); the existing conflict/lineage machinery
(047's single-writer actor, 046's second-writer resurrection fix) — any
new overlapping-write handling for slices should reuse that machinery,
not duplicate it.

## Task

This is under-specified by design — several of the sub-questions below
need a decision from the user before implementation, not just
engineering judgment. Treating this issue as a design/scoping pass first,
implementation second.

### A. Data model
Extend `DomainConfig` with an optional sub-path (or equivalent root
anchor) that scopes the domain to a subtree of `source` rather than the
whole thing. Needs a decision on representation: a path string relative
to the source root, a manifest-entry/object-ID anchor (more robust to
renames upstream of the slice root, matches how `pinnedManifestID`
already anchors a domain to a specific manifest), or both.

### B. Go/session-side scoping
`DomainSession` and the session layer currently assume the domain root
*is* the source's top-level manifest root. Enumeration, item-ID
resolution, and put-back all need to resolve relative to the slice's
subtree root instead. Look for where "source root" is currently assumed
to be "domain root" throughout `gokopiafp/session` — this is likely the
largest single piece of work here, and worth its own investigation pass
before estimating scope.

### C. UI: creating and managing slices
No existing UI component was found for browsing into an arbitrary
subtree path within a source (checked `SnapshotPickerView.swift` and
searched for a tree-browsing view — neither exists yet). Needs: a picker
to choose a subtree root when creating a new domain as a slice of an
existing/mountable source (the existing `dir.enumerate` FFI op, already
used by `DirectoryEnumerator`, is the natural thing to reuse for listing
candidate subtrees rather than adding new Go-side support); a management
view distinguishing slice domains from full-source domains and showing
which source/subtree each slice covers, so a user with several slices of
the same large source can tell them apart.

### D. Sizing guidance
Since the entire point is bounding per-domain item count, consider
surfacing an estimated item count for a candidate subtree *before* the
user commits to creating the slice — lets them judge whether a proposed
slice is actually small enough to matter. This is a distinct counting
exercise from 080's `reconciliation_table` counting (that counts
`fileproviderd`'s own tracking DB; this would count entries under a
subtree in *our own* store/kopia tree) — don't conflate the two, but the
SQL-access technique from 080 is a useful precedent for "how do we get a
real count without an expensive full walk."

### E. Overlap and conflict handling — needs a user decision, not just
implementation
If two domains slice overlapping regions of the same source (or a slice
and a full-source domain of the same source coexist), what happens on a
write to the overlapping region from either domain? This is the same
shape of problem 046/047 already solved for concurrent writers to one
domain, but slicing introduces a *structural* overlap (two independently
mounted domains, not two processes racing on one domain) that may need
either (a) an explicit rule preventing overlapping slices at creation
time (simplest, most restrictive), or (b) extending the existing
lineage/conflict machinery to treat sliced domains over a shared source
the same way it already treats concurrent writers. Flagging as an open
question rather than picking one, since (a) is much cheaper to build but
constrains what's useful about slicing.

## Acceptance criteria

This issue starts as a design/scoping item: closing the *research* half
means the questions in D and E have answers (from the user, where noted)
and task B's scope is understood well enough to estimate. Closing the
*implementation* half means a user can create a domain scoped to an
arbitrary subtree of an existing source via UI, that domain's real
`fileproviderd`-tracked item count is verified (via 080's SQL technique)
to be bounded to roughly the subtree's actual size rather than the whole
source's, and existing whole-source domains are unaffected.

## Notes

- This is a **backlog** feature/design item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Filed 2026-09-04, directly motivated by this session's `fileproviderd`
  performance investigation (079-082) — re-read those for the evidence
  base before starting design work here, since this issue's entire
  premise rests on their findings.
- **Ghost-domain cleanup, same session, same day (see 079's "F0"
  section)**: found and disabled (renamed, reversibly) two orphaned
  FileProvider domains still `Enabled: true` on this machine with no
  live app/extension behind them — one an old prototype of this same
  project (`org.liqui.fp9.p9provider`), one Apple's own sample code.
  Directly relevant here: slicing means *more* domains created over a
  project's lifetime, so this feature needs a real removal/lifecycle
  story from day one — reuse 070/071's `DomainConfig` sync +
  `--remove-domain-id` work (already handles cleanly unregistering a
  domain) rather than let unused/abandoned slices accumulate into
  exactly the same ghost-domain pattern just found and cleaned up by
  hand. Task C's management UI should make removing a slice at least as
  easy as creating one, not just an afterthought — this project has now
  directly experienced what happens when that discipline is missing.
