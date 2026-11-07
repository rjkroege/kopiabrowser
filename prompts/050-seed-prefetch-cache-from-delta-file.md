---
id: 050
title: "Seed the prefetch cache from the delta file on commit instead of deleting it"
status: done
priority: high
type: feature
created: 2026-08-17
updated: 2026-11-07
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


---

I don't understand why this happens. Let's begin with writing a test to show that this happens.


### Why it happens (2026-11-06, answer to the comment above)

Two steps, both shown by `gokopiafp/session/commit_refetch_test.go`
(both tests fail today, by design; they pass when 050 is fixed):

1. **The commit tells fileproviderd the content changed.** `itemFromRecord`
   reports `Version = "local:<gen>"` while dirty and the kopia ObjectID once
   clean. After the commit, `doSnapshot` / `snapshot.create` call
   `markItemsChanged(affected...)` to clear the upload badge, so the item goes
   out on the working-set feed with a new `contentVersion` and the same bytes.
   To fileproviderd, a new contentVersion on a clean item means the remote
   content changed, so the copy it already has is stale and gets dropped.
   `TestCommitKeepsContentVersionOfUnchangedFile`:
   `"local:1" → "5854f617…"`.
2. **We also threw our copy away.** `CommitSnapshot` unlinks the delta file
   and nothing puts it in the prefetch cache, so the next `fetchContents`
   (`content.ensure(0, size)`) reads the whole file from the repo.
   `TestReadAfterCommitIsServedLocally`: 1,800,000 bytes read back.

Step 1 is the trigger, and step 2 is why it's expensive. The fileproviderd
side of step 1 (does it really drop the copy when the version changes?) is
Apple's contentVersion contract plus the 2026-08-17 observation. It has not
been seen directly yet; the VM diagnostic would confirm it.

### Step 1 fixed: persisted content version (2026-11-06, uncommitted)

- `store.Record` gains `ContentVersion` and `ContentVersionObj`. When
  `CommitSnapshot` marks a dirty file clean, it stores the version
  fileproviderd already has (`local:<gen>`) and the ObjectID those bytes
  became. `itemFromRecord` reports that version while `Base` still has that
  ObjectID; otherwise it reports the ObjectID, as before. A local overwrite
  goes to `local:<gen+1>`. A rebase onto another client's different bytes
  changes the ObjectID, so the kept version lapses and fileproviderd fetches.
  No schema migration: old records have no token and report the ObjectID.
- Tests in `session/commit_refetch_test.go`: kept across the commit;
  overwrite after the commit; external change vs. unchanged neighbour; xattr
  edit. Step 2 (seeding) is `t.Skip`ped, not implemented.
  `go test -race` is green for gokopiafp, session (with the mkrepo fixture)
  and store.
- Not done: VM live check that fileproviderd no longer calls
  `fetchContents` after the commit, plus actionaudit.

### VM live check (2026-11-07): fix confirmed, cause confirmed

R124-media on the guest, gofakes3 unshaped, 300 MB random file copied into
the mount, debounce commit, 120 s wait, then `md5` of the mounted file.
fileproviderd lines from `/usr/bin/log`, process `fileproviderd`.

| run | code | at commit (fileproviderd FP snapshot) | after commit |
|---|---|---|---|
| new2, new3 | fix | `cver:local:1`, `diffs:evictionUrgency\|isUploaded` | no fetch-content; read 0–1 s; isDownloaded=1 |
| old2 | pre-fix | `cver:local:1 → Ixf226…`, `diffs:content\|…` | **fetch-content 2 s after the commit, unprompted**; writer `prefetch op:new fetched_bytes:314572800` |

- So the refetch never needed Spotlight: fileproviderd re-downloads a
  materialized file as soon as its contentVersion changes.
- The first run (new) also refetched, for a different reason: the guest's
  disk was nearly full and `deleted` ran `com.apple.cache_delete.CriticalPurge`
  at 00:47:08, which made the uploaded (`cp:lazy`) file dataless. Freed 8.5 GB
  (orphaned prefetch cache of domain 14A4615E from an earlier race124 setup).
  Eviction under disk pressure is the case step 2 (seeding) would still help.
- **deploy.sh race:** it stops KopiaWriter *before* the rsync, but a still-
  connected guest Provider makes launchd relaunch it at once, so it maps the
  previous framework. The first control run (old) was really the fix (its
  record had `contentVersion`). Restart the writer after deploying
  (`pkill -TERM -x KopiaWriter`), or move the stop after the rsync.
- actionaudit (guest, store copy): 5 MISSING + 5 UNEXPLAINED are the 5 test
  files paired as `c050-x.bin` vs `media/c050-x.bin` (actionaudit doesn't
  understand subpath slices; old-code runs show the same pairs). 15 MISMATCH
  are rebases from the 2026-11-06 race124 runs, all before today's commits.
  Nothing attributable to the change.
- Left on the guest: the fix build, writer restarted; five 300 MB c050-*.bin
  files in R124-media (committed).

### Closed (2026-11-07)

Done by the persisted content version (76ad85de): a file this session
uploads is no longer re-downloaded after its commit, verified live in the
VM. The title's approach, seeding the prefetch cache from the delta file,
was not built. It would only help after fileproviderd evicts its own copy
(for example the disk-pressure purge seen in the first VM run), and it
still needs the byte-cap vs. size-threshold decision. File it separately if
that case matters.

### Host live check (2026-11-07, release d04949508687)

Domain debugexercise (throwaway source, r/w, via KopiaWriter,
`stream reset: no`). 50 MB random file `c050-live-060959.bin` (item i8,
kept in place): createItem 06:09:59, snapshot.completed 06:10:34. 120 s
later `fileproviderctl evaluate`: isDownloaded=1,
isMostRecentVersionDownloaded=1, version `local:1`; read 0 s, md5 matches.
No `fetchContents` in the Provider's log (its createItem and snapshot
lines are there). The host's fileproviderd logs no item-level lines, so
the VM run is the one with fileproviderd's own view. `stream reset: no`
afterwards.
