---
id: 193
title: "Downloads use too few parallel reads: a package's large file gets one sequential reader, and a plain file a fixed 4. Raise the reads in flight until the repository starts throttling, then back off"
status: open
priority: medium
type: performance
created: 2026-12-10
updated: 2026-12-10
tags: [download, prefetch, package, materialize, parallelism, throttling, cdnread, b2]
related: [074, 128, 139, 190]
---

## The report (user, 2026-12-10)

During the host test of 190 (build 3789), the whole-package download of
`KopiaBrowser-vmimages/macOS 2.utm` ran at about 10–15 MB/s, with
KopiaWriter at only 5–20% CPU. The user: "usually we see more". Even
the plain file `storp-vms.tgz` (8.4 GB) could have gone faster.

The user's direction: **adapt the threading. Raise the number of fetches
in flight until the repository starts complaining, then drop back.** Do
this for both paths: a package's files and plain files.

## What was measured (host, 2026-12-10, writer sampled every ~7 s)

| Download | Path | Readers per file | Rate in | Writer CPU |
|---|---|---|---|---|
| `storp-vms.tgz`, 8.4 GB, Finder Download Now | `content.ensure` → `prefetch.Cache.growTo` | 4 (`DefaultGrowReaders`) | ~25–28 MB/s | 30–40% |
| `macOS 2.utm`, whole package (one large disk image) | `package.materialize` → `Repo.Materialize` → kopia `restore.Entry` | 1 | ~10–15 MB/s | 5–20% |

Both are waiting on the network, not working: CPU is far from saturated.

## Why (code)

- **Packages (prompts/074, 139):** `gokopiafp/materialize.go` calls kopia's
  `restore.Entry` with `restore.Options{RestoreDirEntryAtDepth: MaxInt32}`.
  `Parallel` is 0, so kopia restores up to `runtime.NumCPU()` *files* at
  once, but each file is copied start to end by one reader:
  `FilesystemOutput.copyFileContent` → `write` → `iocopy.Copy`, reading
  the kopia object sequentially, one content (blob range) after another.
  A VM bundle is essentially one huge disk image, so it gets a single
  sequential reader.
  - 190's `cancellableOutput` wrapper hides no faster path: kopia's object
    reader implements neither `io.WriterTo` nor `ReaderAt` (checked
    2026-12-10 in the fork `rjkroege/kopia@…41c60ef2a82e`), so `iocopy.Copy`
    was already doing plain `Read`s. This was slow before 190 too.
- **Plain files (prompts/128):** `prefetch.Cache.growTo` hands out 4 MiB
  chunks (`growChunk`) in file order to `GrowReaders` readers, each with
  its own `OpenFile`'d object reader and `WriteAt` into the sparse cache
  file. `DefaultGrowReaders = 4`, fixed. 128's growbench: one file, cold,
  4 readers 95 MB/s, 8 readers 113 MB/s. 128 left "8 readers per growth
  for the cold large-file tail" as an unfiled follow-up; this issue
  replaces that.
- **Reads go to a CDN (`cdnread`, kopia fork):** reads are served from an
  unauthenticated CDN URL in front of the B2 bucket; writes go through B2's
  S3 API. `cdnread_storage.go` already treats 429, 500, 502, 503 and 504
  as transient (`transientCDNError`) and retries them with exponential
  backoff (`retry.WithExponentialBackoffNoValue`). So **today the
  repository's complaints are silent**: they only show up as slower reads.
  *Confirm that the production repository uses `cdnread` before relying
  on this; if it is plain B2/S3, find where that backend retries 429/503.*

## Proposal

### 1. One adaptive limit on reads in flight, per repository

- A per-repository controller (lives with the `Repo`, shared by every
  session and every download on it) holds the current limit `L` on
  concurrent blob reads. Every chunk read, for packages and plain files,
  takes a slot first.
- **Raise until it complains (additive increase):** start at `L = 4`
  (today's value). While reads succeed and aggregate throughput over the
  last window (e.g. 5 s) is still rising, add 1 per window, up to a
  ceiling (e.g. 64).
- **Drop back (multiplicative decrease):** on a complaint, halve `L`
  (floor 1) and don't raise again for a cool-down window. Complaints:
  - the CDN's 429 / 503 (and 500/502/504) — needs a hook out of `cdnread`
    (a callback or a counter the controller reads), since the fork retries
    them internally today;
  - a read slower than some multiple of the recent median for the same
    size (latency inflating = the link or CDN is saturated);
  - throughput that stops rising when `L` goes up: hold, don't keep adding.
- Keep the learned `L` for the life of the `Repo` (no need to persist it
  across launches at first; start from 4 again).
- Respect the network state from 191 (`net.state`): on an expensive or
  constrained network, cap `L` low (e.g. 2) and don't probe upward.
- Log each change: `fetch parallelism L: 8 → 4 (cdn 429)`, and expose the
  current `L` in the stats so a backlog/diagnose run can see it.

### 2. Plain files: `growTo` uses the controller

- Replace the fixed `GrowReaders` with "as many readers as the controller
  grants, up to the file's chunk count". A reader that can't get a slot
  waits; when `L` drops, readers above it finish their chunk and exit.
- Keep 190's ctx check before each chunk and 180's hole handling.

### 3. Packages: large files go through a parallel chunked copy

- In `Repo.Materialize`, wrap the restore output (as 190's
  `cancellableOutput` already does) so that `WriteFile` for a file above
  a threshold (e.g. 64 MiB) does **not** stream sequentially. Instead it:
  - truncates the destination to the file's size;
  - fetches 4 MiB chunks in parallel through the controller's slots, each
    reader with its own opened object reader (the `growTo` pattern), and
    `WriteAt`s them in place;
  - keeps holes for all-zero blocks (VM disk images are very sparse; same
    rule as 180), and keeps 190's cancel checks.
- Small files keep kopia's own copy; kopia already runs those in parallel
  across files.
- Write straight to `destPath`, not through the prefetch cache: a 56 GB
  package must not evict the cache's working set (and the cache's disk
  cap would refuse it).
- Attributes, mode, times and xattrs stay with kopia's `FilesystemOutput`
  (only the content copy changes), so 113/118's package fixes still hold.

## Measurements to make first

1. Confirm the production repository's storage type (`cdnread` or not).
2. growbench (128's tool) on one large cold file at 4, 8, 16, 32, 64
   readers: MB/s, and how many 429/503s `cdnread` retried at each step
   (add a counter for this). That gives the ceiling and shows whether the
   CDN complains before the link saturates.
3. The same for a package: `macOS 2.utm` today (1 reader) vs a prototype
   with N chunk readers.
4. Two downloads at once (a package plus a plain file) to check the
   per-repository limit is shared, not per download.

## Tests

- Go: the controller raises `L` while a fake storage succeeds with
  rising throughput, halves it on a fake 429, holds when throughput stops
  rising, and never exceeds the ceiling or drops below 1.
- Go: a package with a large file materializes byte-identical (and with
  the same holes and attributes) through the parallel path; a cancel in
  the middle stops within 1 s and leaves nothing at `destPath` (190's
  tests, extended).
- Go: `growTo` with readers granted and revoked mid-growth still produces
  correct bytes.
- Guest: `vm-package-roundtrip`, plus a timed package download before
  and after.
- Host: re-time `macOS 2.utm` and `storp-vms.tgz` (cold) against the
  numbers above.

## Open questions for the user

- Ceiling for `L` (64?), and whether to persist the learned value.
- Should a running upload (commit) get priority over downloads when the
  limit is tight? Uploads go to B2's S3 API, not the CDN, so they may not
  need to share the limit at all.
