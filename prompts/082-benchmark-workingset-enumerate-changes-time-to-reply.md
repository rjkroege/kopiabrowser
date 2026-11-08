---
id: 082
title: "Benchmark WorkingSetEnumerator.enumerateChanges time-to-reply, without touching the live domain"
status: done
priority: medium
type: research
created: 2026-09-04
updated: 2026-11-08
tags: [performance, enumerator, working-set, benchmark, spotlight]
---

## Closed (2026-11-08)

Was `moot`; closed at the user's request, nothing left to do (see the moot resolution below).

## Goal

Measure how long `WorkingSetEnumerator.enumerateChanges` (`Enumerator.swift:178`)
takes to reply — wall-clock time from the OS's call in to
`observer.finishEnumeratingChanges(...)` going out — at realistic backlog
scale, **without disrupting the live, in-use "a" domain**. The metric that
matters is time-to-reply, not throughput: this is the "goal is to
minimize time-to-reply" framing the user gave when filing this issue, and
matches the risk the two 2026-09-04 research threads below actually care
about (a slow reply here is what a caller — `fileproviderd`, or
indirectly Spotlight — would perceive as a stall).

## Context

Cross-reference:
[[081-spotlight-indexing-performance-vs-icloud-drive-comparison]] (found
that Apple's own docs describe the working-set enumerator as driven by
the system specifically to feed Spotlight's background indexer, not user
browsing — meaning this method's latency may directly gate how fast
Spotlight's 2.86M-item queue can drain, and a slow reply here could be
why that queue isn't draining faster);
[[079-survey-bulk-materialization-performance-levers]] (category A: FFI
round-trip overhead; category G: a kernel watchdog reportedly kills
partial fetches that stall — a slow `enumerateChanges` reply is a
different, plausible contributor to a similar-shaped symptom);
[[078-workingset-enumerate-changes-missing-pagination-crashes-large-reorg]]
(this is the same method, already fixed this session for a pagination
crash — the batching logic added there,
`EnumerationPaging.chunks(added, size: batchSize)`, is itself part of
what this benchmark needs to characterize: does chunking into many
`didUpdate`/`didDeleteItems` calls before the final
`finishEnumeratingChanges` add meaningful latency at large `added`/`removed`
counts?).

**What the method actually does** (`Enumerator.swift:178-224`): one FFI
round trip (`self.ext.session().workingSetChanges()`, ultimately a
`kfp_call` into the Go core, per `design.md` §3), then client-side
chunking of the `added`/`removed` arrays via `EnumerationPaging.chunks`
(size from `DirectoryEnumerator.resolvedSize(observer.suggestedBatchSize)`),
delivered to the observer, then `finishEnumeratingChanges`. Time-to-reply
is the sum of: (a) the FFI round trip itself (Go-side query against the
bbolt `modified` bucket, per `design.md` §5.1), (b) chunking/dispatch
overhead scaling with the number of changed items, and (c) the
`signalEnumerator` calls for touched containers at the end (currently
fired synchronously in a loop before the method returns control — worth
confirming whether these block the *reply* or happen after
`finishEnumeratingChanges` has already been called, since that changes
what "time-to-reply" even means here).

## Proposed mechanism

Two complementary approaches — do (1) first since it's free; build (2) as
the real benchmark.

### 1. Check whether we already have this data, before building anything

The project already has a stats-log convention with per-op timing
(`runbook.md` §5, e.g. `stats store {"op":"drain","batch":N,...}`).
Before writing a single line of benchmark code: check whether
`workingSetChanges()`'s underlying FFI op already logs its own duration.
If it does, this issue may already be answerable by analyzing the
*existing* production log from the live "a" domain — zero new code, zero
redeploy risk, and real production numbers rather than a synthetic
approximation. Only proceed to (2) if this doesn't already exist or
doesn't cover the client-side chunking/dispatch portion.

### 2. Isolated synthetic-domain benchmark (the primary mechanism)

Reuse `TestDomainHarness.makeDomain()`/`.teardown()`
(`EnumeratorTests.swift`) — this is already the established pattern for a
throwaway domain fully separate from the live "a" domain's store,
container, and `fileproviderd` registration, so nothing here can disrupt
or even be observed by the running app. Concretely:

- Seed a synthetic domain's store with a working-set changeset at
  controlled scale — not the tiny P0 fixture already used elsewhere in
  `EnumeratorTests.swift`, but a generated set of N synthetic
  added/removed items written directly via the same store API the real
  extension uses, so the benchmark exercises the real code path (FFI call
  included) rather than mocking it away. Parameterize N across at least
  {10k, 100k, 1M, ~2.86M} to see how time-to-reply scales with backlog
  size — the top of that range matches this session's live-observed
  `reconciliation_table` total (see 080), so it's not an arbitrary upper
  bound.
- Drive `WorkingSetEnumerator.enumerateChanges` directly (as
  `EnumeratorTests.swift`'s existing tests already do), using a spy
  observer (extend the existing `PagedChangeObserverSpy` pattern) that
  records a high-resolution timestamp (`DispatchTime.now()` or
  `mach_absolute_time()`) at call-in and again inside
  `finishEnumeratingChanges` — the delta is time-to-reply for that run.
- Also parameterize `suggestedBatchSize` (the observer's advertised
  value, already plumbed through `DirectoryEnumerator.resolvedSize`) —
  this directly tests whether 078's chunking fix has a latency cost
  proportional to chunk count, which matters for prioritizing any of
  079's category A (bulk FFI op) or E (concurrency) levers.
- Report: time-to-reply vs. N (backlog size) and vs. batch size, as a
  simple table or chart (the reconciliation-backlog artifact chart
  published this session is a template for how to present this kind of
  data if a visual is useful).

**Explicit non-goals**: this is not a throughput or CPU-profiling
benchmark (079 already covers system-side profiling via `sample`) — it's
specifically the wall-clock latency of one call, since that's the number
that determines whether a caller perceives a stall. Don't conflate with
079's broader survey; this issue should stay narrowly scoped to this one
method and metric so it can be picked up independently.

### 3. Optional real-world corroboration (only if (1) comes up empty)

If (1) finds no existing timing data, and the synthetic benchmark in (2)
suggests time-to-reply is a real concern at production scale, a small
amount of *passive* timing instrumentation (log-only, no behavior
change) could be added to `enumerateChanges` and picked up at the next
already-planned rebuild/redeploy of the live extension — not a
redeploy forced solely for this benchmark, given the project's own
documented rebuild-while-running risk (a plain rebuild while the
extension is running can trigger a full stream reset). Treat this as a
"free-rider" addition to some other change's redeploy, not a standalone
action.

## Acceptance criteria

- A reproducible benchmark (new XCTest target or a small standalone tool,
  whichever fits the existing test infrastructure better) that reports
  time-to-reply for `WorkingSetEnumerator.enumerateChanges` across at
  least the four backlog sizes above, using only a `TestDomainHarness`
  domain — verified to never touch or require the live "a" domain to be
  running.
- A clear answer to whether time-to-reply scales linearly, superlinearly,
  or is dominated by a fixed FFI round-trip cost — enough to say whether
  this method's latency is a plausible contributor to the Spotlight
  indexing slowness in 081 and the anchor-expiry/stream-reset thread in
  080, or can be ruled out.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Filed 2026-09-04 alongside disabling two confirmed ghost FileProvider
  domains found during the same investigation (see 079's new "F0"
  section) — unrelated action, noted here only for same-session context.

## Resolution, 2026-09-14: deprioritized (moot), not measured

**Honest scope note**, same as [[052-filesystem-perf-benchmark-kopiabrowser-vs-local]]'s
identical closure today: this issue's specific question —
`WorkingSetEnumerator.enumerateChanges` time-to-reply, and whether it gates
Spotlight's indexing drain rate — was never measured. `workingset.changes`
dispatch-cadence data (the same `prompts/090` instrumentation that closed
006/087/079) shows zero entries in today's live log, meaning this op isn't
firing often enough in the current session to have flushed even one
500-call dispatch window — no live signal either way was available to
check.

Closed as a priority call, not a technical finding: given
[[006-item-get-dominates-storm-call-volume]]/[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]/[[079-survey-bulk-materialization-performance-levers]]'s
same-day conclusion that `fileproviderd`'s own external pacing dominates
observed performance by orders of magnitude, a dedicated benchmark harness
for one more method's reply latency isn't currently justified effort. If
[[081-spotlight-indexing-performance-vs-icloud-drive-comparison]]'s
Spotlight-indexing-slowness thread gets picked back up and this method's
latency becomes a live suspect again, reopen rather than re-file — the
Task/Acceptance criteria above are unchanged and still the right starting
point.
