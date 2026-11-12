---
id: 051
title: "Files excluded by .kopiaignore should be skipped by indexing/prefetch, not just upload"
status: done
priority: low
type: research
created: 2026-08-17
updated: 2026-11-12
tags: [kopiaignore, prefetch, spotlight, performance]
---

## Goal

A file excluded by `.kopiaignore` is already excluded from snapshot upload
(confirmed, [[011-kopiaignore-obeyed.md]]). It should also be left alone by
everything downstream that exists to serve or optimize *repo content* —
Spotlight indexing, the prefetch cache work in
[[050-seed-prefetch-cache-from-delta-file]] — since that content is never
going to be duplicated by the repo, and it stays resident/dirty locally
forever anyway (011's own Notes section: "the file stays visible/editable
locally in Finder, it just never leaves the domain inside a snapshot").

## Context

Follow-up to [[050-seed-prefetch-cache-from-delta-file]], filed the same
day (2026-08-17) after live investigation of redundant re-downloads of
freshly-uploaded content. 011 already established the upload-side behavior
(`ignorefs`, `.kopiaignore` honored at `CreateSnapshot` time). This issue is
about the *other* subsystems that don't know or care about `.kopiaignore`
today: Spotlight indexing (an ignored file still gets enumerated and
offered to `FPSpotlightIndexer` like anything else) and the delta/prefetch
interaction 050 is fixing (an ignored file's delta content is permanently
dirty, never released — so 050's seed-on-commit path never even triggers
for it, but it's still worth confirming nothing in the prefetch path tries
to treat it as a normal repo-backed item).

No specific line of investigation done yet — this is filed to capture the
concern found live, not a diagnosed root cause. Scope needs to be
established: does `dir.enumerate` currently expose kopiaignore'd files to
the FileProvider working set at all (if not, this may already be
substantially handled by ordinary enumeration, and the only gap is
Spotlight's separate indexing pass over already-enumerated items)?

## Task

- Establish whether ignored files are currently enumerated/exposed to
  Spotlight indexing at all, using the same live-domain diagnostic approach
  as 048/049/050 (log traffic + `fileproviderctl dump` before/after).
- If they are, determine the cheapest point to exclude them — likely
  wherever `.kopiaignore` parsing already happens for upload (`ignorefs`),
  reused or mirrored for the enumeration/indexing path, rather than a new
  parallel parser.
- Confirm 050's prefetch-seeding path is a no-op for permanently-dirty
  (kopiaignore'd) records — no seeding should be attempted for a record
  that never transitions to clean.

## Acceptance criteria

- Live confirmation, not just code inspection: a `.kopiaignore`-excluded
  file's `dir.enumerate`/indexing traffic before and after any change,
  matching this project's standing convention of live-verifying
  Spotlight/indexing claims (per 049's own "verify live first" note).
- If no change turns out to be needed (e.g. ignored files are already
  invisible to indexing), record that finding here rather than leaving the
  issue open on the strength of the original concern alone.

## Notes

Deliberately scoped low-priority/research — this is a "make sure we're not
doing pointless extra work" cleanup, not a correctness bug like 011 or a
measured cost like 050.

## Update 2026-11-12

- Third Task bullet (050's prefetch seeding must skip kopiaignore'd records) is moot: 050 closed 2026-11-07 via the persisted content version (76ad85de); seeding (`prefetch.Cache.Adopt`) was never built.
- Spotlight/enumeration half unchanged and unverified; the broader Spotlight lead is 081 (backlog).
- Resolution (2026-11-12, user): closed, not needed. Ignored files are real local files and must be enumerated; indexing them reads local delta bytes only (no repo fetch), so it is correct and cheap; prefetch only serves repo content, which they never have. Spotlight's real cost is repo content on production (081).
