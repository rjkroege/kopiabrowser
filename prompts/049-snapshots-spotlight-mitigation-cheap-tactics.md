---
id: 049
title: "Lower-road alternative to 048: try .metadata_never_index + generic content types under .git trees before the full .snapshots redesign"
status: done
priority: medium
type: research
created: 2026-08-17
updated: 2026-08-21
tags: [snapshots, spotlight, indexing, fileproviderd, reconciliation]
---

## Goal

Before committing to [[048-reconsider-snapshots-default-off-separate-domain]]'s
full redesign (default-off `.snapshots`, separate domain, scoped picker,
cross-domain put-back — real work, real UI, real migration), try two much
cheaper tactics that might reduce the Spotlight-indexing cost of
`.snapshots/` enough to matter, without changing the domain model at all.
Both are **experiments to validate empirically, not known-good fixes** —
this doc's own research already found reason to doubt tactic 1 specifically
(below); ship it only if a live check confirms it actually does something.

## Context

Same root cause as 048 — see that issue's Context section for the full
evidence trail (git-annex's `.git/annex/objects/` fan-out under
`.snapshots/`, multiplied by retention depth, driving `fileproviderd`
reconciliation/CPU). This issue exists because the two tactics below are
cheap enough to try *first*, in parallel with or instead of 048's larger
change, if either one meaningfully helps.

## Task

**1. Place a `.metadata_never_index` sentinel file inside `.snapshots`.**

This is a real, historically-documented macOS convention: an empty file
named exactly `.metadata_never_index` inside a directory tells Spotlight's
indexer to skip it. For a FileProvider domain we don't write real files to
disk, but the enumerator can trivially fake one — have `.snapshots`'s
(or every `.snapshots/<ts>/`'s) child listing always include a synthetic,
zero-byte item literally named `.metadata_never_index`, the same pattern
already used for the synthetic `.snapshots` folder itself.

**Found while researching this, before writing any code — flag prominently,
don't skip:** `.metadata_never_index` is reported as **no longer reliably
honored on recent macOS** (independent live reporting: "no longer obeyed by
macOS Sequoia" — and this project's own deployment target, design.md Q11,
is macOS 26 "Tahoe," newer still). Separately, this project's own dot-prefix
finding (048's Context, point 2) already showed the FileProvider-Spotlight
integration doesn't honor the *dot-prefix* convention the way real local
mdworker indexing does — raising real doubt that `.metadata_never_index`,
a same-era mdworker-side convention, transfers over either. **Do not ship
this as a fix on the strength of the convention's historical reputation —
verify live first**: place the sentinel, force a Spotlight re-index (or wait
for the next natural indexing pass), and check `dir.enumerate`/`item.get`
traffic into `.snapshots/…/.git/…` actually stops or drops. If it doesn't,
say so and close this half of the issue rather than leaving a dead sentinel
file in place.

**Worth trying alongside, since the reliability finding above applies
specifically to `.metadata_never_index`, not to every legacy convention:**
the `.noindex` *folder name suffix* (e.g. exposing the folder as
`something.noindex` rather than `something`) is reported as still working
in the same research pass that found `.metadata_never_index` unreliable. Cheap
to test in the same experiment — rename the synthetic folder rather than
adding a sentinel child, check the same way.

**2. Return minimal metadata for content under `.git` trees.**

`Item.swift`'s `contentType` (`app/KopiaExtension/Item.swift:28`) currently
derives a real `UTType` from the filename extension whenever one resolves
(`UTType(filenameExtension:)`), falling back to generic `.data` only when it
doesn't. git-annex's hashed key names *preserve* the original extension
(confirmed from live log evidence: real names like
`SHA256E-s76170154--a583c4f…mp3`), so today these get a rich, specific
content type (`public.mp3-audio`, etc.) exactly like a normal media file —
inviting whatever deeper content-analysis Spotlight does for that type.
Concrete, scoped change: for any item whose path passes through a `.git`
path component (anywhere — not `.snapshots`-specific; the same source's
live view has the same `.git` content), force a maximally generic content
type (`.data`) regardless of the file's own extension.

**`tagData`/`userInfo` are already not implemented** (`Item.swift` doesn't
declare either property at all — matches design.md §9/Q9's "v1 declines
these fields" note) — nothing to change there; the user's ask on this point
is already satisfied by the current code, noted here so it isn't
re-investigated as if it were open.

**Caveat, stated plainly**: this tactic can't stop the *enumeration* cost
(Spotlight still has to walk the directory tree to discover these items in
the first place — the dominant cost this whole investigation traced) — at
best it reduces whatever *follow-on* content-analysis Spotlight does per
item once it's already been enumerated. Don't oversell it as a fix for the
reconciliation-storm shape itself; it's a narrower, complementary mitigation.

## Acceptance criteria

- [ ] Both tactics tried live against the actual storm-affected domain (or a
      reproduction of comparable shape), each verified independently via
      before/after `dir.enumerate`/`item.get` traffic in
      `extension-stderr.log` and, ideally, a fresh `fileproviderd` CPU
      sample — not assumed effective from documentation alone.
- [ ] `.metadata_never_index` (and/or the `.noindex`-suffix alternative)
      explicitly confirmed working or not working on the deployed macOS
      version before being relied on or left in place.
- [ ] Content-type genericization for `.git`-tree paths lands as a small,
      targeted `Item.swift` change with a test, regardless of whether
      tactic 1 pans out — it's low-risk and correct on its own terms even
      if its impact turns out to be marginal.
- [ ] Findings (worked / didn't / partially) recorded back into this file
      or a follow-up note, so [[048-reconsider-snapshots-default-off-separate-domain]]
      is picked up (or not) with accurate information about whether the
      cheap path was sufficient.

## Notes

- **Resolved 2026-08-21**: both tactics landed, in commits alongside 053
  rather than as their own PR (see `open-work.md`'s "Not yet filed as its
  own issue" note, now stale) — `.metadata_never_index` generalized to
  every `.git` directory (live and historical), and content-type
  genericization for `.git`-tree paths extended to the live mutable tree
  (commit `714f7135`) as well as historical/`.snapshots` paths. Live
  verification came via the same multi-day, no-storm-recurrence watch
  documented in [[053-eisdir-contentpath-retry-storm]] and `open-work.md`'s
  final summary, rather than an isolated tactic-1-vs-tactic-2 before/after
  comparison — the two landed together and were not independently
  attributed. Declared fixed by the user 2026-08-21.
- This is explicitly framed as a *lower-road alternative*, not a
  replacement for 048's investigation of the underlying design gap (no
  FileProvider API exists to exclude content from indexing, confirmed
  against the actual framework headers — see 048's Context). Even a fully
  successful outcome here is a mitigation for one specific
  git-annex-shaped source, not a structural fix; a *different* deep/sparse
  source in the future hits the same wall again.
- Re-verify every claim about current macOS Spotlight-exclusion behavior
  before relying on it — this is an area Apple has visibly changed across
  recent OS versions (per the research above), so "documented to work" and
  "actually works on the deployed OS" are not the same claim.
