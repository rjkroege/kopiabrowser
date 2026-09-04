---
id: 081
title: "Make Spotlight indexing of KopiaBrowser domains performant — including reverse-engineering how iCloud Drive's own FileProvider extension handles it"
status: backlog
priority: medium
type: research
created: 2026-09-04
updated: 2026-09-04
tags: [spotlight, fileproviderd, indexing, performance, icloud-drive, research]
---

## Goal

Make Spotlight's background indexing of KopiaBrowser-mounted domains not
dominate/block `fileproviderd` under large imports — ideally informed by
how Apple's own first-party FileProvider extension
(`com.apple.CloudDocs.iCloudDriveFileProvider`, i.e. iCloud Drive) handles
the same problem, since it runs on the same machine, faces the same
`fileproviderd` API surface, and is presumably tuned by the team that
actually owns the constraints we're guessing at.

## Context

Cross-reference: [[080-measure-fileproviderd-backlog-size-proposal]] (found
the live 2.86M-item `FPSpotlightIndexer` queue this issue exists to fix, and
already corrected the false lead that `SupportsSearch`/`supportsStringSearchRequest`
governs this — it doesn't, see that issue's Context section);
[[049-snapshots-spotlight-mitigation-cheap-tactics]] (`.metadata_never_index`
+ generic content types under `.git` trees — the existing, `done`-but-
partial mitigation this issue's own indexer queue suggests isn't fully
covering current workloads).

**One comparison point already gathered, 2026-09-04**: iCloud Drive's own
domain (`~/Library/Application Support/FileProvider/com.apple.CloudDocs.iCloudDriveFileProvider/Domains.plist`)
reports the *exact same* `SupportsSearch: false` / `SupportsStringSearchRequest:
false` as our own domain. Apple's own reference implementation doesn't rely
on that flag to manage indexing either — further confirmation (beyond the
SDK header text already checked in 080) that whatever iCloud Drive does
differently, it isn't that.

## Task

All of the following are **read-only, observational** — never modify
iCloud Drive's own state or domain; the point is comparison, not
interference (same discipline as this project's standing rule about the
production kopia repository).

1. **Compare `fileproviderctl dump` for iCloud Drive's domain** against
   ours: does it show an active `FPSpotlightIndexer` at all under normal
   operation? At what scale (`pending-indexable-count`/`total-indexable-count`)
   relative to how much content it's actually syncing? If iCloud Drive
   *never* accumulates a queue anywhere near 2.86M, that's itself a useful
   (if inconclusive) data point — but see the confound below before reading
   too much into it.
2. **Confound to rule out first**: iCloud Drive's normal workload is
   incremental/streaming (files trickle in over time as they change), not
   "import several million files in one afternoon" — this session's
   KopiaBrowser workload (a large source tree, a Chromium checkout, VTK archives,
   a web-platform-tests fixture tree, all at once) may simply be an
   access pattern iCloud Drive rarely if ever hits organically. If so, the
   comparison may say more about *why* we're seeing this queue (bulk import
   is inherently harder on the indexer, regardless of implementation) than
   about a technique we're missing. Worth confirming which is the reality
   before assuming there's a missing lever to find.
3. **Look for `NSFileProviderItem`-level signals we might not be setting.**
   049 already found `.metadata_never_index` (an extended attribute on
   *content*) — check whether iCloud Drive's on-disk materialized files
   carry that attribute (or others, e.g. via `xattr -l` on a materialized
   iCloud Drive file vs. a materialized KopiaBrowser one) as a concrete,
   comparable data point, rather than guessing from documentation alone.
4. **Check `mdimport`/Spotlight importer behavior directly**: `mdls` on a
   materialized file from each domain — does Spotlight have already-indexed
   metadata for iCloud Drive content that it doesn't have (or is slower to
   get) for KopiaBrowser content? This probes the *consequence* of whatever
   iCloud Drive does, even without knowing the mechanism.
5. **Search Apple's public documentation and WWDC material** for
   `NSFileProviderItem` capabilities or `NSFileProviderDomain` settings
   related to Spotlight/CoreSpotlight specifically (distinct from the
   `NSFileProviderSearching` interactive-search protocol already ruled out
   in 080) — the `FPSpotlightIndexer`/`FPSpotlightIndexOneBatchOperation`
   class names seen in `dump` output aren't in the public SDK headers
   (checked this session — only `NSFileProviderSearch.h` and the
   `supportsStringSearchRequest` property are public), so this may be
   entirely private API with no documented lever at all; confirm that
   rather than assume it before giving up on a public solution.
6. **Only after 1-5**: decide whether the fix is (a) extending 049's
   `.metadata_never_index` coverage to whatever trees aren't covered yet,
   (b) a different technique discovered via 3-5, or (c) accepting that bulk
   imports at this scale will always produce a large indexer queue and
   focusing instead on making sure it doesn't block other things (which
   overlaps with [[080-measure-fileproviderd-backlog-size-proposal]]'s own
   goal — a large-but-non-blocking queue may be an acceptable outcome even
   without eliminating it).

## Acceptance criteria

This is a research issue: closing it means a clear answer exists for
"does iCloud Drive actually avoid this problem, and if so how" (even if
the answer is "it doesn't hit this workload shape, so there's nothing to
learn from comparison") — not that indexing has necessarily been changed.
If a concrete, reproducible technique is found, split it into its own
implementation issue rather than doing it here.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- iCloud Drive is closed-source; everything here is external
  observation/comparison, not code reading. Manage expectations
  accordingly — this may conclude "no lever found, iCloud Drive just
  doesn't face this workload" rather than a fix.
