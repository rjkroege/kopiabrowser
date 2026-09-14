---
id: 079
title: "Survey: enumerate every plausible lever for making bulk materialization (mass item.create + dir.enumerate + snapshot) faster"
status: done
priority: medium
type: research
created: 2026-09-04
updated: 2026-09-14
tags: [performance, item-create, dir-enumerate, snapshot, ffi, research]
---

## Goal

This is a **survey issue**, not a fix: enumerate every plausible lever for
speeding up the specific workload this session spent hours watching live —
materializing/registering a very large number of new files into a domain
(bulk imports of real, large source trees) — so a future session can
prioritize from a complete list instead of rediscovering candidates one at
a time. Do not implement anything from this list without first confirming
it's actually the bottleneck (see "Task" — profile before optimizing).

## Context

Cross-reference: `design.md` §3-Q2 (FFI op table — `item.create` is one
call per item, no bulk variant), §5.1 (bbolt write-queue/drain batching),
§7 (snapshot debounce cadence); `runbook.md` §5 (stats log fields — `op`,
`store`, `snapshot`); [[005-dir-enumerate-cache]] (the enumerate-cache
half of this problem, already its own in-progress issue — don't duplicate
it here, just cross-reference).

**Concrete numbers observed live this session** (2026-09-03/04, domain "a",
bulk-importing several large real source trees — a large source tree, a Chromium
checkout, VTK archives, a Chromium web-platform-tests fixture tree):

- Sustained **~11 `item.create` calls/sec** (1,107 in ~101s) during active
  import — each is one full round trip through `kfp_call` (JSON-marshaled
  FFI call, `DispatchQueue` dispatch, Go-side unmarshal, store mutation,
  JSON response, unmarshal back).
- `dir.enumerate` observed at **0% cache hit rate** (`source:"repo"` on
  every call, never `source:"cache"`) for large stretches — [[005-dir-enumerate-cache]]
  is the tracked fix, still in-progress.
- A single snapshot batch: `files_reused:3379, files_hashed:5066,
  duration_ms:4605` — ~1.1ms/file average across a mix of reused
  (short-circuited, cheap) and hashed (real I/O) files.
- `clean_opens` in the stats log has read `1` in **every** snapshot event
  observed this entire session (never the `0` the stats table
  (`runbook.md` §5) documents as an invariant: *"clean_opens (must stay
  0)"*). Never investigated — flag as a possible standing inefficiency
  (or a wrong invariant) worth checking as part of this survey, not
  assumed to be either.
- `fileproviderd` itself (the system daemon, not our code) sustained
  150-360% CPU for hours during heavy reconciliation — confirmed via
  `sample` to be genuine SQLite tracking-DB writes (`libprequelite.dylib`),
  not a spin loop. This portion is **not ours to optimize** (closed-source
  system daemon), but understanding how much of it scales with *our*
  request volume (vs. being fixed per-item regardless of how we batch)
  matters for prioritizing the levers below.
- **Precise same-session comparison, 2026-09-04 11:11** (`ps aux`, both
  processes started ~5:40-5:41am same morning, so wall-clock-comparable):
  `fileproviderd` at 256.2% instantaneous CPU, 621:58 (≈10h22m) cumulative
  CPU time over ~5h47m wall time (≈179% average utilization — more than
  one full core continuously). Our own extension
  (`Provider.appex`) at 20.5% instantaneous, 56:03 cumulative over
  ~5h46m wall time (≈16% average). **`fileproviderd` is consuming roughly
  11x our extension's average CPU** (≈12.5x at the instantaneous reading);
  `KopiaBrowser.app` (the UI process) is essentially idle throughout
  (0:03 cumulative). Strengthens category F's framing with real numbers:
  most of the CPU cost this session has been observing isn't ours to
  reduce directly, and any of A-E's client-side levers would need to
  reduce `fileproviderd`'s own per-item reconciliation work (not just our
  request volume) to move the dominant cost.
- **`sample`-based profile of `fileproviderd` itself, 2026-09-04 11:15**
  (`sample 59209 10`, no sudo needed): 7 live threads, ~54,700 leaf-frame
  samples over 10s. Categorized breakdown by leaf symbol:
  - **58.4% idle/parked** — `__workq_kernreturn` (worker threads blocked
    on the GCD workqueue) + `mach_msg2_trap` (the main thread, blocked in
    `-[NSRunLoop run]` waiting for XPC the entire window — confirmed by
    its sample count matching the main thread's total sample count
    almost exactly). Genuinely idle, not compute.
  - **14.4% disk I/O** — `pread`/`write`/`guarded_pwrite_np`/`madvise`
    against the live SQLite tracking DB (the `db`/`db-wal` files under
    `~/Library/Application Support/FileProvider/<instance-uuid>/database/`,
    see [[080-measure-fileproviderd-backlog-size-proposal]]).
  - **9.3% SQLite compute** — `sqlite3VdbeExec`, `sqlite3BtreeIndexMoveto`,
    `vdbeRecordCompareInt`: real query execution (index seeks, record
    comparisons) against `reconciliation_table`.
  - **9.2% Swift/ObjC bridging overhead** — `Hasher.combine`,
    `_NativeDictionary.init`, `swift_dynamicCast`, `objc_retain`/`release`:
    overhead converting SQLite rows into Swift/ObjC model objects.
  - **8.7% other** — Foundation/CoreFoundation (NSProgress tracking,
    string/URL handling).

  Active threads by name: `database` (RW queue), `database RO`,
  `waiting-items-watching` — consistent with genuine reconciliation work
  against the multi-million-row table, not a spin loop or a bug. Of the
  ~42% of sampled time that isn't idle, no single function dominates —
  it's a fairly even three-way split between disk I/O, SQLite query
  execution, and Swift↔ObjC bridging. This confirms and quantifies the
  earlier "genuine SQLite writes, not a spin loop" finding rather than
  changing it — still not ours to optimize (closed-source daemon), but
  now with a real breakdown instead of a qualitative impression.

## Task

**Profile first.** Before picking anything off this list, get a real
breakdown of where time actually goes during a sustained bulk import (e.g.
`sample` on the extension process during an active import burst, plus the
existing `tools/statsview.sh <log> opcalls` / `fetches` / `prefetch`
breakdowns) — several of these candidates could be irrelevant if the real
bottleneck turns out to be system-side (`fileproviderd`'s own per-item
dispatch rate, which no amount of client-side optimization changes).

Candidate levers, roughly grouped:

### A. Reduce per-item FFI/marshaling overhead
- A **bulk `item.create`** op (design.md §3-Q2 explicitly keeps the ABI at
  "growth adds ops, not symbols" — a bulk op fits that stance) that accepts
  an array of creates in one `kfp_call`, amortizing JSON marshal/unmarshal
  and dispatch overhead across N items instead of paying it N times.
  **Caveat to verify first**: does `fileproviderd` itself ever call our
  `createItem` with more than one item per invocation, or does the *system*
  always serialize to one-at-a-time regardless of what our API could
  accept? If the system-side call pattern is inherently one-per-request,
  a bulk FFI op only helps if we queue/coalesce on our side before
  flushing to Go — a different (and riskier) design than just widening the
  FFI surface.
- Profile whether JSON marshal/unmarshal itself (vs. the actual store
  mutation) is a meaningful fraction of the ~1ms/item-ish cost implied by
  the numbers above.

### B. Finish the dir.enumerate cache (005)
- Already tracked; cross-reference only. 0% cache hit rate observed live
  means every directory listing during a bulk import re-walks the repo —
  likely one of the largest single levers here, and already has its own
  issue.

### C. Store/bbolt write path
- Current drain-batching (design.md §5.1) already coalesces writes into
  bbolt transactions — confirm the batch sizes/flush cadence observed
  (`stats store {"op":"drain","batch":N}` — batches seen this session
  ranged roughly 1-22) are actually amortizing fsync cost well, or whether
  a larger target batch size (time- or count-based) would help without
  risking more data loss on crash.
- Check whether the `modified` bucket range-scan-at-open cost (design.md
  §5.1: loaded once at open, O(delta)) is still cheap at the item counts
  observed this session (millions of items registered) — the design's own
  scale target was "~100k registered items" (P2 acceptance); this session's
  domain is well past that.

### D. Snapshot/hashing efficiency
- Investigate the standing `clean_opens:1` (never `0`) invariant violation
  noted above — either a real, fixable inefficiency (one unnecessary clean
  file open per snapshot) or a stale/wrong invariant in the stats table
  documentation. Resolve which, rather than leaving it unexplained.
- Kopia's own uploader hashing — is it single-threaded per snapshot? If so,
  parallel hashing (kopia upstream may already support this — check before
  assuming it needs custom work) could shrink the `files_hashed` portion
  of snapshot duration for large batches.
- Reconsider debounce tuning (design.md §7: 30s quiet / 5min cap) under
  sustained high-throughput import specifically — the cap exists to bound
  staleness, but a bulk import that never goes quiet for 30s always hits
  the 5-minute cap; whether that cadence is still right for this workload
  (vs. e.g. a throughput-aware trigger) is worth a deliberate decision, not
  an accident of the original tuning target (interactive editing, not bulk
  import).

### E. Concurrency
- `Extension.queue` (`Extension.swift`) is a concurrent `DispatchQueue` —
  confirm actual parallelism is being achieved for independent creates
  (not serialized by Go-side locking despite the concurrent dispatch queue
  — design.md §5.2's lock-discipline note says the store mutex is "only
  ever held across in-memory map operations," which should be compatible
  with real concurrency, but this has not been directly measured under
  load this session).

### F0. Ghost/orphaned FileProvider domains sharing the daemon (new, 2026-09-04)

External research (a user-supplied ChatGPT transcript, "Investigating Slow
Apple Fileproviderd Performance," `~/Downloads/Investigating Slow Apple
Fileproviderd Performance.md`) documents a well-attested pathology:
`fileproviderd` is a **single daemon shared by every registered
provider** on the machine, and dead/uninstalled providers' domains often
stay registered (`Enabled: true`) forever with no supported purge tool —
one user reported 574 stale containers and 16+ hours of continuous
rescans from this alone. **Confirmed live on this machine, 2026-09-04**:
```
~/Library/Application Support/FileProvider/org.liqui.fp9.p9provider/Domains.plist
  NSFileProviderDomainDefaultIdentifier: {Connected: false, Enabled: true}
~/Library/Application Support/FileProvider/com.example.apple-samplecode.FruitBasketL3UL39T9CD.Provider/Domains.plist
  NSFileProviderDomainDefaultIdentifier: {Connected: false, Enabled: true}
```
`fp9.p9provider` is an old prototype of this same project; FruitBasket is
Apple's own sample code (referenced early in this project's history as a
pagination-pattern source, see `Enumerator.swift`'s cursor design). Both
are still `Enabled`, meaning `fileproviderd` may still periodically try
to reconcile them even though nothing uses them. Also found a stale
root-level instance directory,
`~/Library/Application Support/FileProvider/99FAD67D-806D-4A16-A56C-56D807EA14B2/database/`
— `db`/`db-wal` untouched since Dec 2024, but `db-shm` touched as
recently as **Jul 2026** — almost certainly an orphaned per-instance
tracking DB from an earlier incarnation of our own domain (cf. the
"4th ID churn" noted in project memory), never cleaned up by domain
removal. **Not yet acted on** — disabling/removing these needs explicit
user confirmation (touches state outside this project's own domain) —
but if daemon-wide load is even partly attributable to housekeeping
across *all* registered domains rather than purely our own domain's
reconciliation, this is a real, low-risk, code-free lever worth
prioritizing over anything in A-E.

### F. Reduce system-side reconciliation cost (indirect, speculative)
- Everything in `fileproviderd` itself is out of our control, but the
  *volume* of reconciliation work it does is presumably proportional to
  the number of distinct item creates/changes we generate. If any of A-E
  reduce round trips (e.g., batching), it's worth checking afterward
  whether that also reduces `fileproviderd`'s own CPU burden as a
  side effect, or whether its cost is purely a function of final item
  count regardless of how many client calls it took to get there.

### G. Other leads from the same external research, not yet verified

- **Kernel watchdog kills partial/chunked fetches on high-latency
  backends.** The transcript describes a documented pathology: full
  materialization is lenient (OS waits minutes for large downloads), but
  once partial/range fetching is used, a kernel watchdog treats repeated
  ~3s-plus chunk stalls as a "stalled drive" and kills the read — making
  slow/high-latency backends pathologically broken rather than just slow.
  This is a plausible, **not yet checked**, alternate explanation for this
  session's original "extreme poor performance downloading .../making/bigtree"
  symptom (the report that opened this whole investigation) — distinct
  from the reconciliation-backlog story this issue and 080/081 have been
  chasing. Our backend is Backblaze B2 over the open internet (a real
  ~2.5hr B2 DNS outage already happened this project's history, per
  project memory), so range-fetch stalls under real network conditions
  are plausible. Worth checking unified-log for kernel-watchdog/timeout
  kill messages correlated with `fetchContents` calls before assuming
  this doesn't apply.
- **Non-convergent feedback loop, ruled unlikely by our own data.** The
  transcript documents a real Nextcloud bug where Spotlight-triggered
  re-marking of items as "dataless" never converges (items re-marked ~120
  times each over 2+ hours, starving all real work). Our own
  `is_pending` trend chart (published this session, ~3 hours of 5-minute
  samples) shows the opposite: `is_pending=11` (largest bucket) declining
  steadily and monotonically, `is_pending=0`/`7` climbing steadily — real
  net progress, not oscillation. This is reassuring evidence we're *not*
  in a Nextcloud-style non-convergent loop, worth stating explicitly
  rather than leaving as an unexamined risk.
- **"Delete/rebuild the tracking database" is a documented folk fix** for
  a wedged `fileproviderd` (deleting the per-domain SQLite DB forces a
  clean rebuild). Given this session's direct, working read-only access
  to that exact database (see 080), this is now a concretely
  understood option — but genuinely risky at our scale (millions of
  rows): a rebuild could as easily re-trigger the same reconciliation
  storm as fix anything. Documented here as a known lever, explicitly
  **not recommended** without much more confidence than this survey has
  reached.
- **macOS 27 "Golden Gate" shows no evidence of fixing this class of
  problem** (per the same transcript's follow-up research: no
  FileProvider-related release notes or framework changelog entries,
  fresh Nextcloud FileProvider crash reports during the beta as of
  August 2026). Don't factor "wait for the next OS" into prioritization.

## Acceptance criteria

This issue's own acceptance criterion is the survey itself: a task list
above that's complete enough for a future session to pick one item,
profile to confirm it's real, and implement — not that any performance
work has actually happened yet. Closing this issue (or splitting pieces
into their own numbered issues) should happen only after at least one
candidate has been profiled and confirmed as a real bottleneck, not from
reading this list alone.

## Resolution, 2026-09-14: closing — profiled, no lever here is the bottleneck

This issue's own bar for closing ("only after at least one candidate has
been profiled") is now met, by the same instrumentation that closed
[[006-item-get-dominates-storm-call-volume]] and
[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]:
`prompts/090`'s dispatch-cadence stats directly profile `item.create`'s
per-call inter-arrival gap in production, the exact quantity this survey's
category-A "FFI round-trip overhead" lever would need to be large relative
to. It isn't: `fileproviderd`'s own pacing between dispatches reaches tens
of seconds to minutes (`item.modify` p99 ≈59s, `item.get` one window's max
≈17.3 minutes), while `store.Store.mu` wait is sub-millisecond. This
matches and sharpens the CPU-ratio finding already recorded above
(`fileproviderd` ~11x our extension's average CPU): not just "most of the
cost isn't ours," but specifically that the per-request FFI/store path
this survey's levers target is not where the time goes at all.

None of categories A-E (bulk FFI calls, store batching, snapshot debounce
tuning, etc.) would move a bottleneck that turned out to live entirely in
`fileproviderd`'s own external request pacing. Not implementing anything
from this list — that's the correct outcome per this issue's own framing
("do not implement anything from this list without first confirming it's
actually the bottleneck"), just resolved as "confirmed not the bottleneck"
rather than "confirmed and fixed." The `clean_opens` invariant question
(Notes below) is unrelated to this survey's performance question and
worth its own issue if anyone wants to chase it, but doesn't block closing
this one.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
  Re-check current live numbers before trusting this session's snapshot of
  them; the domain's item count and workload shape will have changed.
- Explicitly **not** in scope here: `fileproviderd`'s own performance
  (closed-source system daemon, nothing to optimize on our side beyond
  reducing the request volume we generate).
