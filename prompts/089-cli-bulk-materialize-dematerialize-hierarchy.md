---
id: 089
title: "CLI to eagerly materialize or de-materialize (evict) an entire directory hierarchy on demand"
status: backlog
priority: medium
type: feature
created: 2026-09-11
updated: 2026-11-12
tags: [fileprovider, eviction, materialization, tooling, cli]
---

## Goal

A command-line tool, callable outside Finder, that can force an entire
directory subtree of a domain to either fully materialize (download
everything under it) or fully de-materialize (evict every downloaded
descendant back to a dataless placeholder) — on demand, for a path the
caller names, without depending on Finder's per-folder "Remove Download"
menu item being available.

## Context

Prompted directly by two live findings this session:

1. **Materializing at scale**: domain "a"'s `reconciliation_table` currently
   covers only ~4.0M of kopia's ~6.2M total items (`prompts/080`-style
   monitoring, 2026-09-11) — the remaining ~2.2M items simply haven't been
   enumerated/materialized yet, because FileProvider enumeration is
   demand-driven (a directory's children only get registered once something
   asks to see them — Finder browsing, Spotlight indexing, etc.), not an
   eager upfront crawl. There's currently no way to say "I want this
   specific large hierarchy fully present locally" without either opening
   every folder in Finder by hand or waiting for Spotlight to eventually
   get there.
2. **De-materializing at scale**: investigated live why Finder's "Remove
   Download" isn't offered for some folders. Root cause (`app/KopiaExtension/Item.swift:83-90`):
   only **files** carry `contentPolicy = .downloadLazily` (the setting that
   makes eviction possible at all, per `prompts/020`); directories always
   keep `.inherited` and are never independently evictable — Finder's
   folder-level "Remove Download" works by the OS walking descendants and
   evicting each materialized *file* it finds, and (per `prompts/020`'s own
   note) requires the whole walk to succeed. A single un-evictable
   descendant — e.g. a dirty (unsynced) file, or one of the permanently-stuck
   dirty items tracked in `prompts/088` — can plausibly block the
   folder-level option for an entire large hierarchy even though most of it
   is perfectly evictable individually.

**What already exists, and the gap**:
- `fileproviderctl materialize <path>` (documented `runbook.md:516`) forces
  a download of a single item, but has no recursive/bulk form.
- `fileproviderctl` has **no evict subcommand at all** (confirmed live,
  2026-09-11: full command list is `dump | diagnose | evaluate | check |
  repair | obfuscate` — nothing else). Eviction today is exclusively via
  Finder's native "Remove Download," which the OS gates on-aggregate per
  the mechanism above.
- The extension itself never calls `evictItem` (`app/KopiaExtension/`
  grep confirms no `evictItem`/`allowsEvicting` reference anywhere) — the
  OS calls `NSFileProviderManager.evictItem(identifier:completionHandler:)`
  natively, driven purely by each file's `contentPolicy`/`isUploaded`
  state. A CLI tool forcing this would call the same public API directly,
  per-item, bypassing Finder's own all-or-nothing aggregate gating for a
  folder.
- `gokopiafp/session/eviction_test.go` already exists and pins the
  content-policy/isUploaded eviction-safety invariants at the unit level —
  cross-reference so a new CLI tool's behavior stays consistent with what's
  already tested (never evict a dirty/unsynced file).

## Task

- **Walk the hierarchy via the FileProvider item-identifier graph, not
  POSIX `find` on the live mount.** Per existing project guidance
  ([[feedback_no_find_on_mount]]), a recursive `find` over the mounted
  `~/Library/CloudStorage/KopiaBrowser-a` forces full enumeration of every
  dataless placeholder it touches — exactly the *opposite* of what a
  de-materialize tool should do as a side effect of merely walking. Use
  `fileproviderctl enumerate <itemIdentifier>` (or the store's own
  `ChildrenOf`, if a small new read-only debug FFI op is cheaper) to
  discover descendants without forcing materialization.
- **Materialize direction**: given a root path, recursively enumerate then
  call `fileproviderctl materialize <path>` (or the equivalent
  `NSFileProviderManager` API directly) on every discovered file leaf.
  Needs a concurrency/rate cap — bulk-materializing a multi-terabyte
  hierarchy naively in a tight loop would generate the same kind of
  sustained request volume `prompts/079` already flags as a
  `fileproviderd`-load concern; this tool should be a well-behaved,
  throttled client of that same system, not a stress test.
- **De-materialize direction**: recursively enumerate, then call
  `NSFileProviderManager.evictItem(identifier:)` directly per discovered
  file (this requires a small Swift helper — `evictItem` is a
  FileProvider-client API, not reachable from the pure-Go side of this
  codebase). Skip (and report, don't silently drop) any item that's
  currently dirty/unsynced or otherwise fails eviction — never override the
  safety invariant `eviction_test.go` already pins. Report a summary count
  (evicted / skipped-dirty / skipped-other) rather than just succeeding or
  failing as a whole, since the motivating case (`prompts/088`) is
  precisely "a few permanently-stuck items poisoning an otherwise-healthy
  large hierarchy" — the tool should make that distinction visible instead
  of stopping at the first un-evictable item.
- Decide where this tool lives: a new `gokopiafp/cmd/` entry (matching
  `kvdump`/`actionaudit`/`childaudit`) can drive the Go-side
  enumeration/store queries, but the actual `evictItem`/materialize calls
  need to run as a process with the FileProvider client entitlement (likely
  a small Swift companion binary, or an `NSExtensionFileProviderActions`-style
  helper invoked by the Go tool) — resolve this split before implementing,
  not as an afterthought.

## Acceptance criteria

- A single command materializes an arbitrarily large named subtree end to
  end, verified via `fileproviderctl evaluate <path>` showing
  `isRecursivelyDownloaded = 1` afterward (or the closest available
  equivalent signal) for a real multi-thousand-item test hierarchy.
- A single command de-materializes an arbitrarily large named subtree,
  verified the same way (`isDownloaded` back to 0 / dataless for every
  non-dirty descendant), and reports which items it skipped and why for any
  it couldn't evict.
- Running the de-materialize command against a hierarchy containing one of
  `prompts/088`'s permanently-stuck items successfully evicts everything
  *else* under that hierarchy instead of refusing the whole operation —
  directly resolving this session's motivating complaint ("why do some
  folders not offer Remove Download").
- No recursive `find` (or equivalent full-tree POSIX walk) is used anywhere
  in the implementation against the live mount.
- `gokopiafp/cmd/actionaudit` run clean per `runbook.md` §9 if any
  write-path-adjacent code changes (the materialize direction touches
  fetch/download machinery even though it's not a content mutation).

## Notes

- This is a **backlog** feature request, not started — filed per this
  project's "each work-item starts at a clean context" convention
  (`always.md`). No code was written investigating this; the capability
  gap was confirmed by reading `Item.swift`'s `contentPolicy`/`capabilities`
  getters directly and by running `fileproviderctl` and `fileproviderctl
  evaluate <path>` live against several real top-level folders in domain
  "a" (`documents`, `photos`, `moviez`, `_mergedarchives`, `making`,
  `software`) on 2026-09-11.
- Directly motivated by, and would directly help diagnose/work around,
  [[088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots]]
  — once this tool exists, "evict everything healthy under a hierarchy
  despite a few permanently-stuck items" becomes possible without waiting
  for 088's root cause to be fixed.
- Cross-reference [[020-finder-remove-download]] (the original
  eviction-capability work this session's `contentPolicy` reading builds
  on) and [[079-survey-bulk-materialization-performance-levers]] (bulk
  *materialize* request-volume concerns apply symmetrically here).

## Update 2026-11-12

- De-materialize half partly covered: 076 (done 2026-09-14) ships the Finder action `org.liqui.kopiabrowser.action.EvictHierarchy` plus the reusable Go op `hierarchy.evictable` (`gokopiafp/session/hierarchy_evict_test.go`). Still no CLI; materialize direction untouched.
- The "needs a FileProvider-client-entitled Swift helper" question looks answered: an unentitled `swift` script calling `FileManager.evictUbiquitousItem` evicts mount files (`tools/fp120-scenario.sh` `evict()`, `tools/vm/readbench/main.swift`).
- Rescoped (2026-11-12, user): the eviction half is unnecessary (Finder action from 076 is enough); drop it. The materialize half has a concrete need: a Linux container cannot read dataless files mounted into it over virtiofs (presumably a macOS bug: the virtio path does not trigger FileProvider materialization). So a script-invokable tool must materialize a tree before the container uses it.

### Proposal (2026-11-12)

`gokopiafp/cmd/materialize` (name TBD): `materialize [-whole | -bytes N] [-j N] [-v] <dir>...`

- Walk with `os.ReadDir` (the readdir forces each directory's enumeration, which is intended here). Skip symlinks; treat a package as a directory (its files are ordinary files on the mount).
- Each file: open, read the first N bytes (`-bytes`, default 1024) or to EOF (`-whole`), discard, close. Report counts, bytes, failures, wall time; exit non-zero on any failure.
- **Bounded worker pool, not a goroutine per file.** A read on a dataless file blocks in the kernel while fileproviderd fetches, so each in-flight read holds an OS thread. Go aborts the process past 10,000 threads (`debug.SetMaxThreads`), and a 100k-file tree would get there. fileproviderd serves only 8 fetches at a time (`fetchContentJobs 8/8`, 128), so `-j` default 32 is enough to keep its slots full; measure 8/32/128.
- **The virtiofs case needs `-whole` mode.** The extension implements `NSFileProviderPartialContentFetching` (149). If fileproviderd answers a 1 kB read with a range fetch, the rest of the file stays dataless and the container still fails. The host log showed no `fetchPartialContents` calls in 14 days (149), so a small read probably materializes the whole file anyway. Check on the guest with a large file: read 1 kB, then `ls -lO` (`dataless` flag) and `du`. If the flag clears, `-bytes` is the cheap default; if not, `-whole`.
- Done check: `-verify` walks again and reports any file still flagged `SF_DATALESS` (stat flags), without reading it. This is the right gate before starting the container.

### Prefetch cache (answer to "64 GB?")

Not 64 GB. 132 (done 2026-11-08) added a byte cap of min(2 GiB, max(2 x window, 10% of free + cached)) and kept the 64-file count cap (`prefetch/cache.go`, `session.go:985`). It does not limit this tool: it is the extension's staging cache for repository reads; materialized files live in fileproviderd's domain storage. It would only matter for a design that stages a whole tree in the extension ahead of fileproviderd.

### Better ways / speed vs. Finder

- Finder's Download Now (081/128 test, ~100k small files): ~35 min registering the selection before steady downloads, then ~2.5 files/s with fileproviderd's 8 slots full and our handler at 234 ms average. Direct reads skip the registration step. Whether they also go through the same 8-slot pool is unknown; measure. If they do, the tool beats Finder on start-up and on scripting, but not on steady-state rate. The ceiling is fileproviderd (175).
- `FileManager.startDownloadingUbiquitousItem(at:)` is what Download Now uses: async, no blocked thread per file, same fileproviderd queue. Not faster; worth comparing only if the Go pool has problems.
- Materialized files can be evicted later under disk pressure, and the container would then fail mid-run. macOS 15+ `NSFileProviderContentPolicy` (`.downloadEagerlyAndKeepDownloaded`, Finder's "Keep Downloaded") on the subtree would make fileproviderd fetch it and keep it. That needs the extension to report a per-item content policy. Probably the better long-term answer for a container working directory; a separate issue if wanted.
- Fastest for read-only snapshot content: skip FileProvider and restore the snapshot path to a plain local directory (`kopia snapshot restore`, parallel, no fileproviderd), then share that directory over virtiofs. Loses live sync and the r/w top, so it suits a fixed dataset, not a working tree.
- Measure on the guest against `making`-sized trees: Finder Download Now vs. the tool at `-j` 8/32/128, both modes. Record files/s and time to the first fetch.
