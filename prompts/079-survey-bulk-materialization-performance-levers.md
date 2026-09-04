---
id: 079
title: "Survey: enumerate every plausible lever for making bulk materialization (mass item.create + dir.enumerate + snapshot) faster"
status: backlog
priority: medium
type: research
created: 2026-09-04
updated: 2026-09-04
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

### F. Reduce system-side reconciliation cost (indirect, speculative)
- Everything in `fileproviderd` itself is out of our control, but the
  *volume* of reconciliation work it does is presumably proportional to
  the number of distinct item creates/changes we generate. If any of A-E
  reduce round trips (e.g., batching), it's worth checking afterward
  whether that also reduces `fileproviderd`'s own CPU burden as a
  side effect, or whether its cost is purely a function of final item
  count regardless of how many client calls it took to get there.

## Acceptance criteria

This issue's own acceptance criterion is the survey itself: a task list
above that's complete enough for a future session to pick one item,
profile to confirm it's real, and implement — not that any performance
work has actually happened yet. Closing this issue (or splitting pieces
into their own numbered issues) should happen only after at least one
candidate has been profiled and confirmed as a real bottleneck, not from
reading this list alone.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
  Re-check current live numbers before trusting this session's snapshot of
  them; the domain's item count and workload shape will have changed.
- Explicitly **not** in scope here: `fileproviderd`'s own performance
  (closed-source system daemon, nothing to optimize on our side beyond
  reducing the request volume we generate).
