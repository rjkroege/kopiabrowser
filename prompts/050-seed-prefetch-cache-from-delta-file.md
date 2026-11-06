---
id: 050
title: "Seed the prefetch cache from the delta file on commit instead of deleting it"
status: backlog
priority: high
type: feature
created: 2026-08-17
updated: 2026-11-03
tags: [prefetch, delta, spotlight, performance]
---

## Restart notes (2026-11-06): start here

Nothing for 050 is implemented yet. The user asked for it to be fixed next.
Main is at `755ebb91`; it includes 124 (KopiaWriter). Read this section,
then "Going-forward proposal (2026-11-03)" at the end, which is still the
plan. What 124 changed for it:

- **r/w sessions run in KopiaWriter, not the Provider.** The commit, the
  delta release and the prefetch cache are all in that one process, so
  the adopt hook stays in Go with no cross-process step. Design and
  operation: design.md Q1, runbook §0.1, 124 "B2: the build".
- **The commit call site moved.** It is now `session/backing.go:199`
  (`s.repo.CreateSnapshot`), not `session/debounce.go:312` /
  `session/ops.go:575` as the proposal says. `store.CommitSnapshot`
  (`store/store.go:2012`, `released` at ~2066, unlink at ~2107) and
  `freezeContent` (`overlay.go:195`) are unchanged.
- **Logs.** Go logs for r/w mounts go to
  `$CONTAINER/logs/writer-stderr.log` (Debug builds), not
  `extension-stderr.log`. Release builds turn Go logging off in the
  writer. The unified log (`/usr/bin/log`, subsystem
  `org.liqui.kopiabrowser`) still has the Provider's `fetchContents
  start/done` lines and the writer's `category == "writer"` lines.
- **Read path (rechecked 2026-11-06):** a clean item's `fetchContents` is
  `content.ensure(0, size)` → `prefetch.Cache.Ensure` → `growTo` (4 MB
  sequential `ReadFile`s) → the Provider clones the cache file. A
  seeded cache file makes this a local clone, as the proposal says.
- **Imported content:** `createItem`/`modifyItem` now hand Go a clone in
  `$CONTAINER/writer-incoming/`, which Go copies into `store/delta`. So the
  delta file 050 wants to adopt is still Go's own file.
- **The disk-use guard is no longer optional.** Two new data points:
  - 124 B4: the prefetch cap counts files (`DefaultMaxFiles = 64`), not
    bytes. Benchmark files filled the VM guest's disk: 8.5 GB in one
    domain's `store/prefetch`.
  - 128: "Download Now" on a 13 GB folder puts the whole 13 GB into the
    prefetch cache.

  Seeding would add every uploaded file to the same cache. **Ask the user
  before implementing:** a byte cap on `prefetch.Cache` (recommended; it
  fixes the existing problem too), or seed only files under a size
  threshold.
- **Related:** [[128-download-now-much-slower-than-kopia-restore]] also
  works in `prefetch.Cache` (`growTo`). Don't change `growTo`'s read
  pattern as part of 050.

**Where to run things:**
- Go: `cd gokopiafp && go test -race ./...` on the host is fine.
- Live: **VM only**, never the host's production repo.
  `tools/vm/race124.sh setup` gives four r/w subdomains (R124-docs, -code,
  -media, -meta) on a local fake S3 (gofakes3, 127); `race124.sh slow
  [flags]` shapes it. `tools/vm/readbench.sh` has helpers for large files
  in R124-media (`prep`, `--poll-now`). Build and deploy with `make
  vm-build` and `tools/vm/deploy.sh`; Swift tests with `make
  vm-test-swift`. Watch the guest's disk (`df -h /tmp`); `race124.sh
  setup` rebuilds the repo and domains from scratch.
- After the change: `actionaudit` (runbook §9) against a copy of the
  store, never the live `store.bbolt`.

**Order of work:**
1. The cheap diagnostic from the proposal, in the VM. Write a large file
   into R124-media, let it commit, and check the log order. Does the item
   come back with a new `contentVersion` (`local:<gen>` → ObjectID), and
   does fileproviderd drop its copy and call `fetchContents` again?
   Spotlight may not run on the guest; reading the file from the shell
   after the commit also shows whether a refetch happens. Record the
   result here.
2. Get the user's answer on the byte cap versus a size threshold.
3. Implement steps 1–5 of the proposal, plus the cap the user chose, with
   the tests listed there.
4. A live re-check in the VM, then report. Don't deploy to the host
   unless asked.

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

## Summary of existing text (2026-11-03)

- **Problem (seen live 2026-08-17):** after a debounced snapshot uploads a
  freshly-written file, `CommitSnapshot` unlinks its delta file. Minutes
  later Spotlight's indexer calls `fetchContents` on the now-clean item, and
  with no local copy the extension downloads the whole file back from the
  repo (two files, ~3GB in all, took 279s and 358s).
- **Proposed fix:** when a record goes from dirty to clean, move or hard-link
  its delta file into the prefetch cache as a region covering the whole file
  (instead of deleting it), so the next `content.ensure` is a cache hit. The
  seeded entry follows the normal LRU and file-count caps, and must keep the
  016/017 ordering (record updated first, delta released after).
- **Acceptance:** a Go test (create, write, commit, then a full-range
  `content.ensure` with a reader that fails the test on any repo read),
  `go test -race ./...` clean, and a live re-run in which the post-commit read
  no longer logs a long `prefetch op:"new"`.
- **Code as of today (unchanged since filing; nothing implemented):**
  - `store.CommitSnapshot` (`gokopiafp/store/store.go` ~2012–2110) collects
    `released` delta basenames and `os.Remove`s them after dropping the lock.
    It skips release for items edited during the upload
    (`Generation > captured`).
  - `BuildOverlay.freezeContent` (`gokopiafp/overlay.go`) already hard-links
    each dirty delta file into a staging dir, and `CreateSnapshot`
    (`gokopiafp/createsnapshot.go`) `RemoveAll`s that dir when it returns.
    So the exact uploaded bytes already sit on a second inode-sharing path
    while the upload runs.
  - `prefetch.Cache` (`gokopiafp/prefetch/cache.go`) has only `Ensure`
    (grows a region by reading from the repo) and `Evict` (wired up by 076,
    `prefetch.evict`). There is no entry point that adopts an existing file.
    Each entry is keyed by the item's **ObjectID** and cleared when it
    changes. The cap is a count of files (`DefaultMaxFiles=64`), not bytes.
  - The cache is owned by `session.Session` (`session/session.go`), but the
    commit runs inside `gokopiafp.CreateSnapshot`, which does not see the
    cache. `SnapshotResult` does not return which items were released or
    their new DirEntries.
  - Swift `fetchContents` (`app/KopiaExtension/Extension.swift` ~249–265):
    dirty item → `kfp_read` from the delta file; clean item →
    `content.ensure(0,size)` and then a clone of the cache file. So a seeded
    cache would make the post-commit full read a local clone.
- **Related work landed since filing, none of which addresses this:**
  - 112: the kopia fork, plus xattrs, BSD flags and birth time stored in
    kopia.
  - 113 (closed today) and 074: packages materialize via kopia's restore
    (`package.materialize`), a path separate from the prefetch cache.
  - 076: eviction reaches the prefetch cache.
  - 073 and a93155b5: enumeration caching.
  - 049: Spotlight tactics, done. 048: moot.
  - Open follow-ups: 051 (backlog; it depends on 050 being a no-op for
    `.kopiaignore`d records that stay dirty forever). 052 is moot.
- **An untested lead not in the original text:** `Item.Version` goes from
  `local:<generation>` while dirty to the kopia ObjectID once clean
  (`session/ops.go` ~129–138, mapped to `contentVersion` in `Item.swift`).
  fileproviderd sees that as a remote content change. That may be why it
  dropped or refreshed its own materialized copy and fetched again, rather
  than Spotlight simply asking for bytes it had already been given.

## Going-forward proposal (2026-11-03)

- **Keep 050 open; nothing has replaced it.** Before writing seeding code,
  run one cheap diagnostic that only reads logs (it needs a live session, so
  it belongs to whoever picks this up). Create a file, let it commit, and
  check `extension-stderr.log` and the unified log for the order of events:
  is the item reported with a new `contentVersion` before the refetch, and
  does fileproviderd evict its own copy?
  - **If yes:** the larger fix is to keep `contentVersion` the same across the
    dirty→clean transition when the bytes did not change. For example, report
    a version derived from the content, or keep the `local:<gen>` version
    until the content really changes. That would avoid the fetch entirely,
    making seeding a secondary optimization. Record that as a sibling issue,
    or fold it into 050's Task, before implementing.
  - **Either way,** seeding is still worth doing. Eviction followed by a
    later reread, or `fetchPartialContents` from a sequential reader, would
    then be served locally.
- **Implementation shape given today's code:**
  1. Add `prefetch.Cache.Adopt(itemID, objectID, srcPath string, size int64)
     error`. It renames `srcPath` (or `os.Link`s it, then lets the caller
     unlink) to `pathForLocked(itemID)` and sets `regions=[{0,size}]` and the
     new objectID. It persists the entry, touches the LRU, and calls
     `evictOldestLocked` when over the cap. Under `e.lock`, it replaces any
     existing entry (stale ObjectID).
  2. Have `store.CommitSnapshot` hand the released items back instead of
     dropping them silently: return (or pass a callback with)
     `[]Released{ID, ContentFile, NewBase}`. `NewBase` is the `updates[id]`
     DirEntry, which carries the new ObjectID and size. Keep the unlink after
     the lock is released. For each item, adopt the file first; only if
     adopting fails, fall back to `os.Remove`.
  3. Thread this from `CreateSnapshot` → `SnapshotResult` (for example, a
     `Released` slice), or pass an adopt hook from the `Session` callers
     (`session/debounce.go:312`, `session/ops.go:575`). The cache stays owned
     by the session, and `gokopiafp` does not import `prefetch`.
  4. Skip packages and their descendants: 074/113 materialize them through
     restore, not the cache. Skip records that never go clean (051), and items
     whose captured generation was superseded, which `CommitSnapshot` already
     leaves out of `released`.
  5. Crash safety: if the process dies between the commit and the adopt,
     reconcile at open already drops a delta file whose record is clean. No
     new reconcile state is needed. A half-adopted cache file without a
     persisted entry is removed by `Cache.reconcile`; confirm that in a test.
- **Disk-use guard:** design §7 says delta content is released to keep the
  item evictable and save local disk. Because the cache cap counts files, not
  bytes, 64 seeded multi-GB files could pin a lot of disk. Either add a byte
  cap to `prefetch.Cache` along with Adopt, or seed only files below a size
  threshold. Decide which and record it here before implementing.
- **Tests (Go only):** the acceptance test as written, using `fakeReader`
  from `prefetch/cache_test.go` set to fail on any read. Also test: Adopt
  over a stale ObjectID entry, Adopt exceeding the cap evicts the oldest
  entry, an item edited during the upload is not seeded, and
  `go test -race ./...`.
- **Live check:** as in the acceptance criteria. Also check
  `stats prefetch {"op":"hit"}` for the item after the commit. Use
  `actionaudit` (runbook §9), because this changes behaviour after commit.
