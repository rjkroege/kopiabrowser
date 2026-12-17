---
id: 128
title: "\"Download Now\" of a 13 GB folder takes 102 s in the mount; `kopia restore` of the same folder takes 13 s"
status: done
priority: high
type: bug
created: 2026-11-06
updated: 2026-11-13
tags: [performance, download, fetchContents, writer, prefetch]
related: [124, 129, 132]
---

Terms as in design.md §0.

## Restart notes (2026-11-06)

- Filed from the user's report. Nothing has been changed for it yet.
- **First check whether the 13 s was a warm cache** (see "Is the comparison
  fair?"). If it was, the gap is smaller than 8x, and the first job is a
  fair measurement, not a fix.
- The host runs the notarized release with KopiaWriter (124, `ea61ea23`
  plus a `-dirty` stamp). Every download goes through the writer.

- 124 closed 2026-11-07; its download-speed re-test and any performance
  fixes live here now. Keep the in-process read path as the control:
  [[129-writer-only-remove-go-from-appex]] is blocked on this issue.

## The report

> **User (2026-11-06):** right-clicking on moviez/R, "download now":
> 1 minute, 42 seconds. [`kopia restore` below] that's clearly a
> discrepency. file an issue.

```
; time kopia restore kaa0a868ce3992d58920b4937ef252530/moviez/R test
Restoring to local filesystem (/Users/rjkroege/tools/kopiabrowser/test) with parallelism=8...
Processed 13 (13 GB) of 12 (13 GB) 1 GB/s (100.0%) remaining 0s.
Restored 12 files, 1 directories and 0 symbolic links (13 GB).

       13.36 real        10.57 user         5.70 sys
```

So 13 GB in the mount ran at about 128 MB/s, and `kopia restore` reported
about 1 GB/s.

## What the app did (host unified log, 17:50:48 to 17:52:29)

`fetchContents start/done` lines from the Provider (pid 74872); writer pid
74876:

- fileproviderd started **8 fetches at once** (i99–i104, i107, i108). It
  started the next one as each finished, so at most 8 ran at a time.
- Each file ran at **16–30 MB/s**. Examples: i99 655 MB in 22.4 s
  (29 MB/s); i107 1569 MB in 74.9 s (21 MB/s); i110 1235 MB in 76.5 s
  (16 MB/s).
- i105 (1159 MB) finished in 0.0 s: it was already downloaded from an
  earlier attempt.
- Total: about 13 GB in 101 s, about 128 MB/s.
- After the priority fix (124 B4) the writer runs at priority 31, the same
  as the Provider.
- An earlier attempt (about 17:47–17:49) ran slower: i96 697 MB in 137 s,
  i98 1199 MB in 138.5 s.

## Is the comparison fair?

Probably not, as measured. The CLI's cache for this repo
(`~/Library/Caches/kopia/<repo-id>/contents`, 12 GB) received
**13.0 GB of content files between 17:46:13 and 17:49:40**, before the
app's download. A restore of 13 GB that writes its content to the cache
over 3.5 minutes, followed by a 13 s restore, looks like one cold CLI run
(about 63 MB/s) and then a warm one (1 GB/s, from local disk). Not
confirmed: ask the user whether they ran the restore more than once.

The app has its own kopia cache in the App Group container, separate from
the CLI's, so the app's download was cold for the app.

## Measurements to make first

All on the host, with the production repo read-only (no commits). A
different subfolder each time, or caches cleared, so each run is as
stated:

1. **CLI cold:** `kopia restore` with `--cache-directory=<new empty dir>`
   (or check that `kopia restore` takes a cache flag; if not, a fresh
   `--config-file` with its own cache). Same folder size.
2. **CLI warm:** the same restore again.
3. **App cold:** "Download Now" on a folder neither cache has seen. Record
   the `fetchContents` lines.
4. **App warm:** Remove Download, then Download Now again. This measures
   the app reading from its own kopia cache, with the network out of the
   picture.

Comparing 1 and 3 gives the real network-path gap; 2 and 4 give our
per-byte overhead (the sequential 4 MB fill of the prefetch cache file, then the clone).

## Hypotheses (not yet tested)

- **Each file is one sequential stream with no read-ahead.** A clean
  file's `fetchContents` calls `content.ensure(0, size)`
  (`Extension.swift`, the `else` branch), and Go fills the item's
  prefetch cache file in `prefetch.Cache.growTo`: a loop of 4 MB
  (`growChunk`) `repo.ReadFile` calls, each waiting for the last. The
  Provider then clones the cache file. This all runs in Go inside the
  writer, with one XPC call per file, not per chunk. The 4 MB
  `kfp_read` loop over XPC (`DomainSession.read`) is used only for dirty
  items. `kopia restore` also runs 8 files in parallel, but its per-file
  reader may keep more fetches in flight.
- **Every downloaded file is written twice locally:** once into the
  prefetch cache, then cloned for fileproviderd (cheap on APFS). It also
  stays in the prefetch cache, which is capped at 64 files, not bytes, so
  a 13 GB folder also adds 13 GB to `store/prefetch`. Per-stream rate:
  app 16–30 MB/s; CLI warm ~125 MB/s per file, cold ~8 MB/s per file if
  the 3.5-minute fill was one run.
- **fileproviderd's concurrency of 8.** The same as `--parallelism=8`, so
  probably not the gap on its own.
- **The writer.** The VM benchmark (124 B4, `tools/vm/readbench.sh`)
  found reads through the writer as fast as in-process. That was against
  a local fake S3, not a remote backend with real latency.
- **Writing to the FileProvider temp file and the prefetch cache.** A
  warm-cache app run (measurement 4) separates this from the network.

## Related

- [[124-subpath-slice-concurrent-commit-lost-update]] B4: writer priority,
  the VM download benchmark.
- The prefetch cache is bounded by file count, not bytes
  (`prefetch.DefaultMaxFiles = 64`); found in 124 B4, not filed.

## Update 2026-11-12

- Side finding fixed: the prefetch cache is now byte-capped (132 done, `4da46e57`, `prefetch.DefaultMaxBytes` = 2 GiB), so a 13 GB Download Now no longer leaves 13 GB in `store/prefetch`; with the writer the clone is Go-side into the App Group (`2ab4b0cc`).
- Core gap unchanged: none of the four measurements made; `prefetch.Cache.growTo` still a sequential 4 MB `growChunk` loop (only change: errors on a short read, `db478a51`).

## Update 2026-11-12

- Bulk Download Now on `making` (~100k items selected, mostly small files; see 081's 2026-11-12 update): ~3 min with no fetches while fileproviderd registered the selection; then ~2.5 fetches/s (760 in 5 min at 08:05). Our handler: avg 234 ms, max 1.3 s, `queue_wait_ms` 0. fileproviderd's `fetchContentJobs` was 🛑 8/8 (all slots busy), so each slot holds an item ~3.2 s of which ~0.23 s is in our handler: most of the time per file is outside the extension (fileproviderd ingest + `⧗setEvictionUrgency` bookkeeping + Spotlight queuing in the same daemon, 100–180% CPU). 55,623 items still `⧗materialized` at 08:07.
- Points the fix away from our fetch path for many small files; the 13 GB/102 s case (large files) still needs its own measurement.

## Update 2026-11-13: measurements 1–4 (user, host, production repo read-only)

Folder `moviez/G`: 21 files, 30.2 GB (largest 5.62 GB). Both caches cleared before the cold runs (`kopia cache clear`; the App Group `kopia/cache/<repo>` emptied with nothing mounted). App timings from `fetchContents start/done` captured live with `log stream` (build/dl128-2026-11-13.ndjson).

| run | CLI `kopia restore` (parallelism 8) | KopiaBrowser Download Now (8 fetches) |
|---|---|---|
| cold | 349.2 s, 87.8 MB/s | 351.8 s, 86 MB/s; per file 5–24 MB/s, median 11 |
| warm | 34.5 s, 896 MB/s | 70.3 s, 430 MB/s; per file 25–130 MB/s, median 67 |

- Cold: a tie. The backend is the limit for both; the 2026-11-06 report compared a warm CLI run with a cold app run.
- Warm: the app is 2x slower, and per-file rate sets the wall time: the 5.62 GB file took 58.9 s alone (95 MB/s), the 4.27 GB one 38.6 s (111 MB/s). The CLI finished all 30.2 GB in 34.5 s, so its per-file rate is well above ours.
- Cause found in code: `prefetch.Cache.growTo` calls `Repo.ReadFile` once per 4 MB chunk, and `Repo.ReadFile` (`kopiafp.go:309`) decodes the DirEntry, **re-opens the object** (for a large file, loading and parsing its indirect index object), seeks, and reads 4 MB, every call. A 5.6 GB file is ~1,400 opens. Then each chunk waits for the previous one.
- Fix plan: (1) open the object once per `growTo` and read it sequentially; (2) keep several chunk reads in flight per file (own reader per offset, `WriteAt`), which also targets the cold, latency-bound case. Measure each step with a read benchmark against the warm cache before deploying.

## Fix (2026-11-13, branch fix-128)

- `Repo.OpenFile` (`kopiafp.go`): open a file's object once; `ReadFile` now wraps it.
- `prefetch.Cache.growTo`: with a `FileOpener` Reader, `GrowReaders` (default 4) chunk readers each open the object once and take 4 MB chunks in file order, `WriteAt` into the sparse file; first error stops the rest; a short object is still an error. Readers without `OpenFile` (test fakes) keep the one-at-a-time `ReadFile` path.
- `DefaultMaxConcurrentGrowth` 4 → 8: fileproviderd runs 8 `fetchContents` at once, so 4 of them were waiting on the growth semaphore.
- Tests: `prefetch/parallel_test.go` (one open per reader, no `ReadFile`, 2–4 reads in flight, bytes correct, short object and open errors). `make test` passes.
- `cmd/growbench`: whole-file growths through the real `prefetch.Cache.EnsureInto` against a repository (read-only), `-legacy` for the old behaviour. Host, production repo through the kopia CLI's config and cache, one 4.27 GB file:

| | cold | warm |
|---|---|---|
| legacy (reopen per chunk, 1 reader) | 88.2 s, 48 MB/s | 9.5 s, 449 MB/s |
| new, 4 readers | 44.9 s, 95 MB/s | 4.5 s, 943 MB/s |
| new, 8 readers | 37.9 s, 113 MB/s | — |

- Five files under 1.2 GB, legacy, warm: ~400 MB/s each, 1.1 GB/s total; the reopen cost grows with file size.
- §10 gate on 3e1d7c6b: `make test`, `vm-test-swift --fixture` (ext 214/0 failed, app 91/0), `vm-e2e` (accept, write-accept), `vm-package-roundtrip` pass; `vm-ui-smoke` PASS after the guest was unlocked.
- Host Release 3e1d7c6b (build 3607, notarized) deployed 2026-11-13 (user go-ahead). Same Download Now of `moviez/G`, app kopia cache emptied first (build/dl128-fixed-2026-11-13.ndjson):

| run | `kopia restore` | before (2026-11-13 04:50) | after (3e1d7c6b) |
|---|---|---|---|
| cold | 349.2 s, 88 MB/s | 351.8 s, 86 MB/s | 264.8 s, 114 MB/s |
| warm | 34.5 s, 896 MB/s | 70.3 s, 430 MB/s | 28.5 s, 1063 MB/s |

- The app now beats `kopia restore` both cold (-24%) and warm (-17%). Warm per file 138–303 MB/s (was 25–130); the 5.62 GB file 28.4 s (was 58.9 s). Cold, the two largest files (5.62, 4.27 GB) set the wall at ~20 MB/s each once the other files are done; more readers per file (8 gave 113 vs 95 MB/s for one file in growbench) could shorten that tail.
- Deploy note: fileproviderd first launched a stale ArchiveIntermediates Provider record (directory already deleted); fixed by `lsregister -u` on those paths, then `--reload-domains`.
- Resolution (2026-11-13, user): done; merged to main. Optional follow-up not filed: 8 readers per growth for the cold large-file tail.
