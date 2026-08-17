---
id: 050
title: "Seed the prefetch cache from the delta file on commit instead of deleting it"
status: backlog
priority: high
type: feature
created: 2026-08-17
updated: 2026-08-17
tags: [prefetch, delta, spotlight, performance]
---

## Goal

When a locally-written item's delta content is captured into a snapshot,
reuse that content to satisfy any subsequent read of the same item instead
of deleting it and re-downloading the bytes from the remote repo. Desired
behaviour: a file that already exists locally (as delta content we just
uploaded) is never downloaded again to serve a read of the same content.

## Context

Found live, 2026-08-17, while the user was exercising the freshly-deployed
domain (`AC0B99BD-...`) after the incident response in `open-work.md`/049.
Two newly-created files (~1.3GB and ~1.7GB, real content, not `.git`-tree)
went through this exact sequence, confirmed from `extension-stderr.log` and
a live `fileproviderctl dump`:

1. `item.create` + content write → bytes land in the delta area
   (`gokopiafp/store/store.go`, `deltaDir`, `WriteDeltaContent`-style path).
2. Debounce fires → `CreateSnapshot`/`CommitSnapshot` uploads the content to
   the kopia repo, marks the record clean, and **deletes the local delta
   file** (`store.go`, matches `prompts/design.md §7`: "flags clear,
   tombstones and delta content are released" — deliberate, frees local
   disk to honor the `downloadLazily`/evictable content policy).
3. Minutes later, Spotlight's `FPSpotlightIndexer` for this domain (visibly
   active in the same window — `batch-indexed` counter climbed from 2 to
   392 in the live `fileproviderctl dump`) requests full content for the
   now-clean item via `fetchContents`. With no local copy left and no
   existing prefetch region (`gokopiafp/prefetch`, `prompts/018-prefetch-
   cache.md`), this **re-downloads the entire file from the remote repo** —
   279s and 358s respectively for the two files observed live.

Net: we uploaded ~3GB, threw the local copies away, then immediately paid
to download the same ~3GB back down again, all within about 8 minutes, for
one indexing pass. This is a direct, measurable cost stacked on top of the
Spotlight-indexing-storm concern already tracked in
[[048-reconsider-snapshots-default-off-separate-domain]] and
[[049-snapshots-spotlight-mitigation-cheap-tactics]] — those issues are
about `.snapshots`/`.git` content specifically; this one is about ordinary
freshly-written files in the live mutable tree, so it's a distinct root
cause worth its own fix regardless of how 048/049 land.

Relevant code: `gokopiafp/store/store.go` (delta write/release, `deltaDir`,
`ContentFile` on `Record`, the `os.Remove(filepath.Join(s.deltaDir, ...))`
call sites in `CommitSnapshot`'s cleanup path), `gokopiafp/prefetch/cache.go`
(`Cache.Ensure`, the sparse-file-per-item region cache), `gokopiafp/session/
ops.go` (`opContentEnsure`).

## Task

Before the delta file for a just-committed record is deleted, hand it (or a
reference to it) to the prefetch cache as a pre-populated, fully-covering
region for that item — so a subsequent `content.ensure` call is a fast-path
hit against content already on disk, not a new remote fetch. Concretely:

- Extend `CommitSnapshot`'s cleanup path (or the point where a record
  transitions from dirty to clean with a released delta file) to call into
  `prefetch.Cache` with the delta file's path and full byte range, adopting
  it as that item's resident cache file (rename/move into the prefetch
  cache's sparse-file directory rather than deleting, or hard-link then
  remove — avoid a full copy of potentially multi-GB content).
  `gokopiafp/prefetch`'s existing region-list/cache-file model
  (`domains/<id>/store/prefetch/<itemID>`) should need no schema change,
  just a new entry point beyond the existing `Ensure` slow-path growth.
- The seeded region must respect the cache's existing caps (resident file
  count, LRU eviction) — a freshly-committed item competes for cache slots
  like any other, it doesn't get a permanent exemption.
- Confirm this doesn't interact badly with 016/017's delta-lock/read-write
  handle separation (`prompts/016-delta-file-deletion-outside-lock.md`,
  `prompts/017-separate-read-upload-repo-handles.md`) — the seeding must
  still respect whatever ordering those issues established between "delta
  content is durable" and "record is visible as clean."

## Acceptance criteria

- New test: create an item, write content, commit (debounce or manual
  snapshot-now), then immediately call `content.ensure` for the full range
  and assert it's served from the seeded cache file with zero repo reads
  (e.g. via a fake/counting `DirReader` or repo mock that fails the test if
  a content-fetch call is made).
- `go test -race ./...` clean.
- Live re-verification: repeat the same live scenario that surfaced this
  (create a large file, let it upload, wait for Spotlight to request it)
  and confirm via `extension-stderr.log` that the post-commit read no
  longer produces a multi-hundred-second `stats prefetch {"op":"new", ...}`
  entry for that item.

## Notes

- This is purely a local-cache-reuse optimization — it does not change
  upload correctness, the store's dirty/clean bookkeeping, or anything
  covered by 046/047's lineage-tracking work. Low risk to land independent
  of those.
- Does not address the *enumeration* cost of Spotlight indexing (048/049's
  concern) — only removes the redundant re-download once an item is
  already being read. Complementary, not a replacement.
