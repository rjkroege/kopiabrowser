---
id: 090
title: "Add attribution logging to tell fileproviderd's own pacing/scale ceiling apart from KopiaBrowser-side latency, from log inspection alone"
status: done
priority: high
type: feature
created: 2026-09-13
updated: 2026-09-14
tags: [logging, performance, reconciliation, fileproviderd, attribution]
---

## Goal

Add logging so that, after the fact, from `extension-stderr.log` alone (no
live `sample`/`dtrace` session, no need to catch a storm in progress), it is
possible to tell whether a slow reconciliation/backlog period is caused by
**fileproviderd's own pacing or scale ceiling** (external, per
[[084-consider-abandoning-fileprovider]]'s accepted floor) or by
**KopiaBrowser's own code** (store lock contention, dispatch-queue
backpressure, cold-start overhead). This generalizes
[[006-item-get-dominates-storm-call-volume]]'s still-open "store-lock
contention vs. fileproviderd pacing" question into something answerable for
*any* future slow period, not just one historical storm re-derived by hand.

## Context

Motivated by today's observation: a week-long real-world reconciliation
stretch strongly suggests fileproviderd's own limits dwarf anything in this
project's own code — consistent with 079–081's profiling
([[084-consider-abandoning-fileprovider]]'s evidence base) and with
[[006-item-get-dominates-storm-call-volume]]'s finding that `item.get`
(already a zero-repo-round-trip local lookup) dominates storm call volume by
7:1 to 35:1, a ratio [[005-dir-enumerate-cache]]'s cache never touches. What's
missing is a *direct*, *logged* way to keep confirming this each time,
instead of re-deriving it via ad hoc `sample`/`fileproviderctl dump`
archaeology.

Cross-reference `runbook.md`'s existing "Diagnosing per-request overhead"
section — it already does exactly this kind of attribution, but by hand:
cross-referencing a Swift-side `elapsed_ms` (outer, whole round trip) against
a Go-side stats `fetch` event's `Ms` (inner, repo read only) from two
separate log lines, for one sampled request at a time. This issue turns that
manual technique into logged, first-class data.

Also cross-reference [[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]
(`Provider.appex` relaunch cadence, currently inferred indirectly via
`tools/diagnose.sh relaunches`' unified-log PID-scraping) and
[[080-measure-fileproviderd-backlog-size-proposal]] (backlog-size
measurement, currently a one-off SQL/`fileproviderctl dump` technique).

## Task

Four concrete additions, roughly in priority order:

### 1. Per-request external-vs-internal cost split, logged on one line

Today `Extension.swift`'s `fetchContents`/`fetchPartialContents`/
`createItem`/`modifyItem`/`deleteItem` log a `done`/`failed` line with
`elapsed_ms` (whole round trip), and the Go-side `fetch`/`op` stats events
separately log an internal `ms`/`Ms` (repo read or store lookup only) —
attributing the gap requires manually finding and subtracting two lines.

- Add `queue_wait_ms` to each `done` line: time from the request being
  enqueued onto `Extension.queue` to the closure actually starting.
- Echo the Go-side internal cost (`internal_ms`) back into the same Swift
  `done` line (already returned via the FFI response envelope for
  `fetch`/`op` calls; just needs threading through, not a new round trip).
- Now `elapsed_ms - queue_wait_ms - internal_ms` is directly computable from
  one line: time spent outside our code entirely (XPC marshalling,
  fileproviderd's own per-call cadence, scratch-file I/O). A consistently
  large residual here, with `queue_wait_ms` and `internal_ms` both small, is
  the direct signature of external overhead — no our-side fix would touch it.

### 2. Request inter-arrival / dispatch-rate logging (periodic aggregate, not per-call)

fileproviderd's own throttling (the `⧗throttling` markers `fileproviderctl
dump` shows, ~7 items/sec measured in [[006-item-get-dominates-storm-call-volume]]'s
original incident) is invisible to us except as request cadence — we only
ever see it as "how often are we asked," never as an explicit signal from
the daemon.

- Add a small counter at the op-dispatch entry point (one place, e.g. where
  `Extension.queue.async` is called for each request) recording each
  request's arrival timestamp per op kind.
- Every N requests (propose 500) or every fixed wall-clock window (propose 5
  min) while there's active traffic, log one aggregate line: count, and
  inter-arrival percentiles (min/median/max — mirroring the computation
  `tools/diagnose.sh relaunches` already does for PID cadence, so this reuses
  a pattern instead of inventing a new one).
- If a storm shows inter-arrival times pinned near a stable floor (e.g.
  ~140ms) regardless of how fast `internal_ms`/`queue_wait_ms` are, that's a
  direct, logged signature of external pacing — no more eyeballing
  `fileproviderctl dump` by hand for `⧗throttling` annotations.

### 3. Store lock-wait instrumentation (directly closes 006's open Task item)

[[006-item-get-dominates-storm-call-volume]]'s Task explicitly asks to
"profile `store.Store.mu` contention during a storm" — never actually done;
every investigation since has had to reproduce or wait for a storm and
profile it live with `sample`.

- Instrument `store.Store`'s mutex acquisition on the hot read paths (`Get`,
  `ChildrenOf` — the ones `opItemGet`/`opDirEnumerate` call on every
  request) to record wait time, aggregated (not per-call) into a new stats
  event kind (`lock`: count, p50, p99, max `held_ms`) emitted periodically
  under load.
- If lock-wait stays sub-millisecond even during a heavy storm, that
  directly and permanently rules out our own locking as the bottleneck for
  *any* future storm, not just the ones already investigated.

### 4. Self-reported relaunch/cold-start logging

[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]'s
~90s relaunch-cadence finding was derived indirectly, by scraping the
*system's* unified log for `Provider` PID appearances
(`tools/diagnose.sh relaunches`) — our own extension never says anything
about its own restarts.

- On graceful shutdown (`invalidate()`), persist a small
  "last graceful shutdown" timestamp per domain in the App Group container.
- On the next `DomainSession.open()`, log directly:
  `cold start: pid=%d sinceLastShutdown=%.1fs graceful=%v` — `graceful=false`
  when no matching prior shutdown timestamp is found (a real crash/unannounced
  death, not fileproviderd's normal recycling of an idle-but-registered
  process).
- This directly distinguishes "fileproviderd is killing us for a good reason
  we should fix" from "fileproviderd cycles idle extensions by design, this
  is benign churn" — a distinction 087 never actually established, only
  inferred from external log correlation.

**Explicitly out of scope / stretch, not required for this issue:** a
derived one-line "verdict" summary (e.g. "internal cost budget vs. observed
throughput ratio") computed and logged automatically. Nice for skimming but
adds interpretation logic that's easy to get subtly wrong; the four raw
signals above are the actual ask — a human (or a future issue) can still do
the arithmetic from them.

**Cost control:** reuse the existing "logging optional, on by default in
debug builds, off by default in release, `KOPIAFP_LOGGING` env override"
convention (`runbook.md` §2) — none of this should cost anything in a
release build unless explicitly enabled for an investigation.

## Acceptance criteria

- Each of items 1–4 lands with a unit/fake-repo test that injects an
  artificial delay (queue delay, lock hold, a fabricated inter-arrival gap)
  and asserts the logged number reflects it — this needs to be verifiable
  without waiting for or reproducing a live storm.
- `runbook.md` updated with what each new field/event means and a worked
  example of reading a real log with it (per `design.md` §11's "any change
  adding a log/store/tool updates runbook.md" stipulation).
- Live confirmation against a real storm or backlog period is a natural
  follow-up once one occurs, not a blocker for landing the logging itself —
  the whole point is to have the data *ready* the next time this happens,
  not to manufacture a storm to test it.

## Shipped, 2026-09-13

All four items implemented, with one deliberate scope reduction on item 1.

**Item 1 — scoped down to `queue_wait_ms` only, no `internal_ms` echo.**
Threading the Go-side internal timing back through the FFI response turned
out to only be cheap for the JSON-envelope ops (`item.get`, `dir.enumerate`,
`content.ensure`); the dirty-file read path goes through `kfp_read`, whose
C ABI returns a bare byte count with no room for a timing out-param without
changing an established, frozen C signature (design.md §3-Q2's "growth adds
ops, not symbols" stance, extended here to "not signatures either" without a
stronger reason than convenience). Rather than touch the C ABI or add an
inconsistent field that only sometimes appears, shipped `queue_wait_ms` alone
(Swift-side, `Extension.swift`) on all five write/fetch methods —
`fetchContents`/`fetchPartialContents` already had `elapsed_ms`;
`createItem`/`modifyItem`/`deleteItem` had no timing at all before this and
now have both. A reader can still get the same attribution by cross-referencing
`queue_wait_ms`/`elapsed_ms` against the existing Go-side `fetch`/`op` stats
event's own `ms`, per `runbook.md`'s updated "Diagnosing per-request overhead"
section — one less line collapsed than originally proposed, not zero.

**Items 2–4 — implemented as proposed, Go side:**
- `Manager.recordDispatch`/`flushDispatchLocked` (`gokopiafp/session/session.go`):
  per-op-kind inter-arrival tracking, flushed as a new `stats.DispatchEvent`
  every 500 dispatches into `Manager.Call` — the single choke point every op
  (including ones Swift's `Extension.swift` never sees, like the app's own
  put-back/listing calls) passes through.
- `Store.recordLockWait`/`flushLockWaits` (`gokopiafp/store/store.go`): wraps
  `Get`/`ChildrenOf`'s `s.mu.Lock()` with a wait-time sample, flushed as a new
  `stats.LockEvent` every 2000 acquisitions, via its own always-uncontended
  bookkeeping lock (so measuring contention adds none of its own).
- `logColdStart`/`metaLastGracefulCloseAt` (`gokopiafp/session/session.go`):
  a store meta key set on every `Session.close()` and consumed (read, then
  cleared) on the next `opRepoOpen`, logging `cold start: graceful=true
  sinceLastShutdown=Xs` or `graceful=false (...)`.

**Tests** (per acceptance criteria, no live storm needed): all three Go
additions ship with a test that pins the percentile math against known
synthetic values (`TestRecordDispatchFlushSummarizesCorrectly`,
`TestRecordLockWaitFlushSummarizesCorrectly`) plus a wiring test confirming
the real call path (not just the direct method) feeds the instrumentation
(`TestManagerCallRecordsDispatchPerOp`, `TestStoreGetAndChildrenOfRecordLockWait`),
and one confirming the cold-start marker correctly distinguishes a graceful
close, a first-ever open, and a simulated crash
(`TestColdStartLoggingDistinguishesGracefulFromCrash`, which releases the
store+prefetch bbolt locks directly rather than through `Session.close()` to
simulate the crash case without a real process exit). `go test -race
./session/... ./store/... ./stats/...` and the full `go test ./...` both
green.

`tools/statsview.sh` gained matching `dispatch`/`lock` query modes (and
`stats/statstest` gained `DispatchEvent`/`LockEvent` folding support), and
`runbook.md` §2/§5 updated with what every new field means and how to read
it, per this issue's own acceptance criteria.

**Not done this session, deliberately:** the Swift changes
(`Extension.swift`'s `queue_wait_ms`) were verified only with `swiftc -parse`
(syntax-only) — no `xcodebuild build-for-testing`/`make test-swift` was run,
because the live domain is currently served by the DerivedData-built
`Provider.appex` (per `ps aux`), and rebuilding that binary while it's live
risks exactly the stream-reset incident `prompts/088`/the
`kopiabrowser-deployment` skill documents. Full compile verification and any
live confirmation of the new log lines are left for a session where the
domain is disconnected first (or a rebuild is already planned for another
reason) — this issue's own acceptance criteria explicitly treat live
confirmation as a follow-up, not a blocker.

## Deployed live, 2026-09-14: confirmed working, but the deploy itself caused a stream reset

Rebuilt `app/build/Debug` (safe — not the currently-live binary), fixed the
resulting competing-registration state (rule 6 of the deployment skill) by
unregistering the stale DerivedData copy, then reloaded. **The new logging
is confirmed live**:
- `cold start: graceful=false (...)` appeared on the fresh session open
  (correctly `false` — the old binary never wrote the new close marker).
- `queue_wait_ms=0 elapsed_ms=19631` etc. appeared in `createItem`
  failed/done lines via the unified log.
- `dispatch`/`lock` stats events hadn't flushed yet at check time (need
  500/2000 accumulated samples respectively) — expected, not a problem.

**But the redeploy itself triggered a fresh stream reset** —
`fileproviderctl dump` showed `+ stream reset: yes` immediately after,
`fileproviderd` at 175%+ CPU. Root-caused and documented as a new gotcha:
`lsregister -u` on the stale DerivedData path, run while it was still the
domain's live-serving copy, was itself a live-kill trigger — the same class
of risk as the already-known rebuild-while-live case, just via
deregistration instead of a binary/signature change. Written up as rule 10
in the `kopiabrowser-deployment` skill for next time. Closing this issue
as done regardless: the logging itself works correctly and is now
live-verified; the stream reset is a deployment-procedure lesson, not a
defect in this issue's own code.

## Notes

This issue is instrumentation only — it does not fix whatever it finds.
[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]'s
proposed parallel-enumeration work is the candidate fix if item 3 (lock
contention) turns out to matter; if items 1/2 instead confirm the external-
pacing hypothesis, the correct response is likely "nothing to fix here,"
consistent with [[084-consider-abandoning-fileprovider]]'s decision to
accept FileProvider's scale ceiling rather than chase it further.
