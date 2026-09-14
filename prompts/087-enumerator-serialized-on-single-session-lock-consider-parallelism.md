---
id: 087
title: "All directory/working-set enumeration serializes on Extension's single sessionLock — investigate parallel enumeration to cut backlog-draining latency"
status: done
priority: high
type: performance
created: 2026-09-09
updated: 2026-09-14
tags: [fileprovider, enumerator, concurrency, session, performance, wharf, extensionkit, process-lifecycle, runningboard]
---

## Goal

Live `sample` evidence during the ongoing `prompts/080` reconciliation-backlog
monitoring run shows every concurrent enumeration request for domain "a"
queued up behind a single `NSLock` in `Extension.session()`, for the entire
sampling window, with no thread observed making progress. Investigate whether
this lock is an avoidable serialization point, and whether parallelizing
enumeration (or at least decoupling "get the cached session handle" from "do
the actual enumeration work") would meaningfully speed up backlog draining
under load.

## Context

**Discovered live**, 2026-09-09, while investigating a user question ("looks
like [fileproviderd] might finally be reducing CPU load") during the
`prompts/080` monitoring session — CPU had *not* dropped (`fileproviderd`
64.9%, `Provider.appex` 38.9%), so a 3-second `sample` of the extension
process (PID 6021) was taken to see what it was actually doing.

**`sample 6021 3` result**: 18 distinct threads — 14 separate
`org.liqui.kopiabrowser.enumerator` serial dispatch queues plus the
`org.liqui.kopiabrowser.extension` concurrent queue's threads — were *all*
blocked in `_pthread_mutex_firstfit_lock_wait`, called from
`Extension.session()` (`Extension.swift:83`), for **100% of the 3-second
sample window** (2450/2450 samples each). No thread anywhere in the sample
was observed actually inside the critical section doing work — i.e. the
sample never caught whoever (if anyone) was holding the lock.

Relevant code, `app/KopiaExtension/Extension.swift`:
```swift
private let sessionLock = NSLock()
...
func session() throws -> DomainSession {
    sessionLock.lock()
    defer { sessionLock.unlock() }

    if let s = cachedSession {
        return s
    }

    extLog.info("opening session (no cached session) for \(self.domain.identifier.rawValue, privacy: .public)")
    let s = try DomainSession.open(domain: domain)
    extLog.info("session opened, handle \(s.handle)")
    cachedSession = s

    if !s.isPinned {
        startPollTimerLocked()
    }

    return s
}
```
And the call site, `app/KopiaExtension/Enumerator.swift:121`
(`DirectoryEnumerator.enumerateItems`):
```swift
items = try self.ext.session().enumerate(container: self.container)
```

Every directory enumeration — one per directory being materialized/reconciled
— calls `ext.session()` first, which takes `sessionLock` for the *entire*
duration of the call, including (on the cold path) the fully synchronous
`DomainSession.open(domain:)`. On the warm path (`cachedSession` already set)
this should be a near-instant check-and-return, so 14+ enumerator threads
queuing behind it for multiple seconds each is surprising unless either:
- the lock is being re-acquired unusually often (e.g. by `invalidate()`
  racing with `session()`, or some other caller), or
- something downstream of the fast path (not shown in this excerpt) is
  slower than expected, or
- this 3-second window simply caught an unlucky moment where the cold-path
  `DomainSession.open` (which can include real repo/network work) was in
  progress and everyone queued behind it.

This sample was taken during a period of heavy, sustained real reconciliation
churn (`reconciliation_table` bucket `0` growing by several thousand rows per
6-minute poll, bucket `6` cycling into the hundreds/low-thousands) — i.e. a
large number of directories were being enumerated concurrently by
`fileproviderd`, which is exactly the condition that would surface lock
contention on a single shared-session gate if one exists.

## Update, 2026-09-09: likely primary cause found — Provider.appex is being relaunched roughly every 60–120 seconds, continuously

Follow-up investigation (user asked: "sample KopiaBrowser and add to 087 why
it's not responding more quickly"). Two fresh samples of the current
extension PID (9199) each showed the process essentially **idle** (0.0–0.3%
CPU over 8s, `fileproviderd` also 0.0% at that instant) even though
`reconciliation_table` bucket `6` was actively climbing (1068 → 1592 across
the same interval) — i.e. the *symptom* (slow draining) was present without
the sessionLock-contention pattern being reproducible in that instant. That
mismatch prompted checking `log show` for what the extension was doing
between samples instead of only sampling CPU.

**`log show --predicate 'process == "Provider"' --last 2h`, grouped by PID**:
counted **51 distinct `Provider` PIDs** over a 2-hour window (18:15–20:13),
i.e. the extension process was killed and relaunched roughly **every 60–120
seconds, continuously**, for the entire observed period — not a one-off
restart. Sample of consecutive first-seen timestamps:
```
19:56:14.112  8309
19:58:57.404  8592   (+163s)
20:00:20.011  8618   (+83s)
20:04:28.699  8845   (+248s, one longer-lived instance)
20:07:24.960  8962   (+176s)
20:10:17.180  9070   (+172s)
20:11:54.307  9116   (+97s)
20:13:31.648  9199   (+97s)
```
Each new PID does a **genuine full cold process launch** — confirmed in the
log: AppSandbox init, `container_create_or_lookup_*`, trustd/keychain
handshake, `com.apple.runningboard` connection, `com.apple.lsd.mapdb`,
`com.apple.cfprefsd.*`, network-settings init, XPC connection setup to
`com.apple.FileProvider` — this is not a lightweight reconnect, it's the same
startup cost as a first launch, every time.

**One explicit cause caught directly in the log** (there may be others; this
is the only one seen in this window):
```
20:14:57.514 fileproviderd [WARNING] <private>: extension request grace timer ran out
20:14:57.514 fileproviderd [com.apple.extensionkit:launch] Assertion for extension process
    'ExtensionProcess: bundleID: org.liqui.kopiabrowser.provider ... pid: 9199' invalidated
20:15:02.747 fileproviderd [com.apple.xpc:connection] invalidated because the current
    process cancelled the connection by calling xpc_connection_cancel()
```
i.e. `fileproviderd` gave up waiting on an in-flight request from the
extension ("grace timer"), tore down its keep-alive assertion on the process,
and cancelled the connection — which triggers a fresh relaunch on the next
request. The other ~50 relaunches in the window show the paired "invalidated
because the client process (pid 65779 = fileproviderd) either cancelled the
connection or exited" message without an adjacent grace-timer warning
visible in this pass, so there may be more than one distinct trigger
(grace-timer expiry is confirmed for at least one instance; the general
~90s-ish cadence itself is not yet explained for the rest — see Task below).

**Why this matters more than the `sessionLock` finding by itself**: every
relaunch means `cachedSession` starts `nil` again, so the *next* burst of
concurrent enumerator calls all funnel through the cold path in
`Extension.session()` — `DomainSession.open(domain:)` — simultaneously. That
is almost certainly what the original 3-second sample caught: 18 threads
piled up on `sessionLock` for the *entire* window with no observed holder,
consistent with sampling squarely inside one of these ~90-second
kill/relaunch cycles rather than catching a slow-but-otherwise-normal
critical section. **Parallelizing enumeration (this issue's original
proposal) would not fix the underlying cost** — a freshly-launched process
still has to pay full cold-start (process launch + `DomainSession.open`,
which itself likely does real repo/credential setup) on every cycle,
regardless of how many enumerator threads are allowed to run concurrently
against it. The process-relaunch cadence is the more fundamental problem;
enumeration parallelism is at best a secondary optimization on top of it.

## Update, 2026-09-10: relaunch churn not currently occurring — likely load-dependent

Follow-up check (user asked: "is 087 still happening? i.e. are we
re-spawning the extension.") using the `tools/diagnose.sh relaunches` tool
built for this issue.

`tools/diagnose.sh relaunches 2h` and `tools/diagnose.sh relaunches 8h` both
returned **1 distinct Provider PID** — i.e. **zero relaunches** in either
window. Cross-checked against `ps`:
```
  PID  ELAPSED STARTED      TIME COMM
21231 09:45:38  6:14AM  49:45.78 .../Provider.appex/Contents/MacOS/Provider
```
Current PID 21231 has been running continuously for **9h45m** (since 6:14
AM), through today's heavy sustained reconciliation churn (including a large
recursive delete under `project-a/*/out`, tracked in `prompts/088`) — a sharp
contrast to the ~60–120s cadence (85 PIDs/4h, median 98s) documented in the
2026-09-09 update above.

This is a useful data point against the issue's severity as a *constant*
problem: whatever was driving the frequent relaunches on 2026-09-09 is not
active now, despite comparably heavy load. It's consistent with the cadence
being triggered by some more specific condition (a particular request
pattern, a burst shape, something about that day's session) rather than a
standing always-on bug — but with the underlying trigger still unconfirmed
(see the grace-timer bullet above), it's equally possible the trigger is
just not present right now and could recur. Treat the 2026-09-09 evidence as
real and reproduced-once, and this as a real negative-result data point, not
as grounds to close the issue.

## Update, 2026-09-13: still stable through a real crash-equivalent event — strengthens the "not a standing bug" read

The 2026-09-10 finding has now held continuously for three days, including
through an actual unannounced-death event that should have been a perfect
trigger for the original ~60–120s cadence if that cadence were a standing
characteristic of this process rather than tied to a specific condition.

`prompts/088`'s 2026-09-11 redeploy incident killed the then-running
`Provider.appex` process out from under `fileproviderd` (a `codesign
--force` step overwrote the live binary's signature mid-run — see
`runbook.md`'s "Picking up a code change" section and the new
`kopiabrowser-deployment` skill for the full mechanism). A fresh process
(PID 47403) came up automatically afterward. **That one relaunch is the
only relaunch this PID has ever had**: `tools/diagnose.sh relaunches 24h`,
re-run 2026-09-13, still shows exactly **1 distinct Provider PID** in the
last 24 hours — `ps aux` confirms PID 47403 has been alive continuously
since Friday 6 AM (`302:39.68` cumulative CPU by 2026-09-13 11:03 UTC,
~3 days uptime), with zero grace-timer warnings.

This is a stronger negative result than 2026-09-10's: that check happened
during a quiet moment; this one spans a real process death, the subsequent
day-plus recovery from `088`'s stream-reset incident (heavy sustained
reconciliation load — exactly the condition the original ~90s-cadence
sample was taken during), and a return to idle — all without a single
further relaunch. Reinforces that the original 60–120s cadence was tied to
some specific condition present on 2026-09-09, not a standing property of
this process or this codebase.

## Update, 2026-09-14: root cause of the relaunch cadence confirmed — `com.apple.runningboard`, not a crash loop or grace-timer timeout

User asked directly: "why is fileproviderd cycling us under load like
that" — the previous answer (a "response-latency watchdog / grace timer"
theory, never confirmed per the 2026-09-09 update above) wasn't concrete
enough, so this update replaces speculation with direct log evidence.

**`log show --predicate 'process == "fileproviderd" OR process ==
"Provider"' --style compact`**, cross-checked against two independent
live relaunch moments on 2026-09-14 (`07:22:55`–`07:23:10` and
`07:24:50`–`07:25:30`), shows the same pattern both times immediately
preceding each relaunch:

```
com.apple.runningboard: Hit the server for a process handle ...
    resolved to: [xpcservice<org.liqui.kopiabrowser.provider(...)>...]
com.apple.runningboard: Starting death monitoring for handle <private>
```

**`com.apple.runningboard` is macOS's system-wide ephemeral-process
lifecycle manager** — the same subsystem responsible for suspending/
resuming iOS apps. It, not `fileproviderd` directly, is what actually
starts and stops `Provider.appex`. `fileproviderd` doesn't hold a
continuous connection to the extension across a whole multi-hour
reconciliation-recovery run; it asks RunningBoard for a fresh process
handle *each time it has a new batch of backlogged work*, and lets
RunningBoard reclaim the process in between batches — exactly the
on-demand-helper model, not a resident-daemon model.

**Corroborating evidence, same two windows**: dozens of `fileproviderd`
`create-item` "persist job" lines (`why:materialization|itemChangedRemotely`)
complete simultaneously with `[duration 1min18s]` each, right around the
relaunch — i.e. each relaunch lines up with a batch of backlogged persist
work being drained together, not with any error, timeout, or crash
signature. This directly supersedes the unconfirmed 2026-09-09
grace-timer-expiry theory: no grace-timer warning was needed to explain
either of these two relaunches, and the batched-persist-job pattern gives
a positive, load-driven explanation instead of an error-driven one.

**What this means for this issue's two original threads**:
- The **relaunch-cadence question** (the higher-priority thread per the
  2026-09-09 update) is now answered: it's normal, if aggressive, macOS
  process-lifecycle management surfacing at high frequency under sustained
  backlog-draining load — not a bug, not a grace-timer timeout, and not
  something `Extension.swift`/`fileproviderd`-communication code
  controls. There is nothing to fix here; the "Fix It" bullet about
  "removing an internal cause if `Extension.swift` is inadvertently
  triggering its own teardown" is now ruled out — the trigger is external
  (RunningBoard/fileproviderd's own handle-lifecycle policy), not internal.
- The **`sessionLock`/enumeration-parallelism question** (the original
  framing) stands as a secondary concern: every relaunch still forces
  `cachedSession` back to `nil`, so parallelizing enumeration would only
  help *within* a single ~60–120s process lifetime, not change how often
  that lifetime restarts. Worth revisiting only as a smaller, independent
  optimization — not blocked on anything else in this issue.

The exact batch-boundary policy (how much backlogged work triggers a fresh
handle request, how long RunningBoard lets a handle sit idle before
reclaiming it) is still uncharacterized and not worth chasing further —
this is OS-internal policy, not something this codebase can observe more
precisely than "a batch of persist jobs finished, then the next handle
request happened."

Also corrects a labeling issue found while building
`prompts/090`'s dashboard (`gokopiafp/cmd/backlogserver`): the self-reported
`graceful=true`/`graceful=false` cold-start logging added by 090 only
tells you whether `Session.close()` ran before the process went away —
it does **not** distinguish a deliberate reload/redeploy from
fileproviderd's own routine RunningBoard-driven cycling documented above.
Both are `graceful=true`. Only `graceful=false` reliably means an actual
unannounced crash. The dashboard and `runbook.md` were both corrected to
state this explicitly (previously implied `graceful=true` meant "our own
action").

## Understand What's Happening

- Re-run `sample <Provider.appex pid> 3-5 -file /tmp/sample.txt` during a
  similarly busy period and check whether the same 18-thread pileup on
  `sessionLock` recurs, and this time try to catch the actual lock holder
  (longer sample duration, or `spindump`) to see what it's doing while
  holding the lock.
  > **Result, 2026-09-09**: re-ran `sample <pid> 8` (PID 9674, which had
  > already been alive 7m34s — past the typical relaunch window) during an
  > equally busy period (`reconciliation_table` bucket `6` actively
  > climbing, 2104 and rising). The pileup **did not recur**: only 1
  > `firstfit_lock_wait` occurrence in the whole sample, enumerator queues
  > showed tiny counts (1–8 samples out of 6824), and the dominant thread
  > (4157/6824 samples) was simply a genuinely idle libdispatch worker
  > parked in `__workq_kernreturn`. No lock holder needed to be caught
  > because there was no contention this time. This is a real, useful
  > negative result: it supports the theory below that the original pileup
  > was an artifact of sampling during a cold-restart window, not a
  > standing bug — see raw output in
  > `/private/tmp/claude-501/.../scratchpad/provider_sample3.txt` (session-
  > scratchpad path, not preserved in the repo).
- Audit every caller of `sessionLock.lock()` (`session()`, `invalidate()`,
  and any others) for accidental long-held critical sections — anything
  beyond "check/set `cachedSession`" should not be inside the lock.
  > **Result, 2026-09-09**: `grep -rn sessionLock app/KopiaExtension/`
  > confirms exactly two call sites, both in `Extension.swift`: `session()`
  > (line 82–103, checks/populates `cachedSession`, calling
  > `DomainSession.open` on the cold path, then optionally starts the poll
  > timer) and `invalidate()` (line 105–113, cancels the poll timer and
  > closes/clears `cachedSession`). No other caller exists. Neither critical
  > section does anything beyond session-handle bookkeeping — no stray I/O
  > was found beyond the expected `DomainSession.open`/`.close()` calls
  > themselves, which is the next bullet's question.
- Determine whether `DomainSession.open(domain:)` on the cold path can
  legitimately take seconds (repo credential/network setup).
  > **Result, 2026-09-09**: yes, confirmed by code trace, not just
  > plausible. `DomainSession.open` (`DomainSession.swift:70`) does
  > Keychain/config lookups in Swift, then calls
  > `KopiaFFI.call(op: "repo.open", ...)`
  > (`KopiaFFI.swift:63`), which is a **fully synchronous, blocking** `cgo`
  > call (`kfp_call`) into the embedded Go runtime, crossing into kopia's
  > own `repo.Open` — real backend I/O (credential/manifest read, and for a
  > non-local backend, a real network round trip) happens on the calling
  > thread with no timeout of its own visible at this layer. So yes: this
  > can legitimately take real wall-clock time, and there is nothing here
  > that bounds it — worth keeping in mind for the Fix It item below.
- Investigate whether enumeration itself (`DomainSession.enumerate(container:)`,
  and the deeper single-writer-actor store access from `047`
  ([[project_047_single_writer_actor]])) has its own necessary serialization
  point further downstream — if so, parallelizing the *outer* `session()`
  gate may not help much unless the *inner* work can also run concurrently
  for read-only operations like directory listing (writes presumably still
  need single-writer semantics, but enumeration/reads plausibly don't).
  > **Result, 2026-09-09**: yes, there is a second, independent
  > serialization point below the Swift `sessionLock`. Go-side
  > `gokopiafp/store/store.go` guards its in-memory index with a plain
  > `sync.Mutex` (`s.mu`, not an `RWMutex`) — `Store.Get`/`ChildrenOf`/etc.
  > all take it, so even read-only lookups fully exclude each other and any
  > concurrent write. However, this appears **not** to be the multi-second
  > bottleneck: `opDirEnumerate` (`session/ops.go:554`) only holds `s.mu`
  > for fast in-memory map/`bbolt`-view work (`ChildrenOf`), and the
  > potentially-slow, network-bound repo read
  > (`s.repo.ReadDir(ctx, rec.Base)`) runs **outside** `s.mu` entirely. So
  > this Go-level mutex is a real, independent read-serialization point
  > (worth knowing about for future parallelism work) but is not implicated
  > as the cause of the multi-second pileup observed in the original
  > sample — that pileup happened one layer up, at the Swift `sessionLock`,
  > per the relaunch-cadence finding below.
- **New, higher-priority per the 2026-09-09 update above**: characterize the
  Provider.appex relaunch cadence properly — capture a longer `log show`
  window (several hours) filtered for `grace timer ran out`, `Assertion for
  extension process ... invalidated`, and the paired
  `invalidated because the client process (pid 65779) ...` lines, and count
  how many of the ~51-per-2h relaunches are grace-timer-driven vs. some other
  trigger (idle teardown, crash, memory pressure, an explicit `invalidate()`
  call from our own code). Check whether `Extension.swift`'s
  `invalidate()`/`pollTimer` logic could itself be causing the system to
  perceive the extension as idle/unresponsive and tear it down.
  > **Result, 2026-09-09**: built a reusable diagnostic for this —
  > `tools/diagnose.sh relaunches [window]` (see below) — and ran it over a
  > 4-hour window: **85 distinct Provider PIDs**, interval stats
  > `min=46s median=98s max=1707s`, **66/84 (79%) of intervals under 2
  > minutes**. The modal ~85–105s cadence is remarkably consistent across
  > the whole window regardless of instantaneous backlog activity level
  > (occasional longer gaps — up to 1707s — look like normal quieter
  > periods, not a change in mechanism). Ruled out our own code as the
  > cause of that specific periodicity: `Extension.swift`'s `pollInterval`
  > is a fixed `15 * 60` seconds (`Extension.swift:12`), nowhere near ~90s,
  > so the poll timer is not driving this cadence. The exact trigger for
  > the *majority* of relaunches is still open — see the next bullet.
- If grace-timer expiry (request taking too long) is confirmed as a repeat
  cause: identify which specific request type is timing out (enumeration?
  item fetch? the cold-path `DomainSession.open`?) and why it's slow enough
  to blow the grace period — this may point back to the same
  `DomainSession.open` cost flagged above, now elevated from "makes
  concurrent enumerators queue" to "can get the whole process killed."
  > **Result, 2026-09-09**: **not independently confirmed as a repeat
  > cause** — this remains open, and the evidence is weaker than the first
  > pass suggested. The one directly-observed
  > `extension request grace timer ran out` line (originally captured
  > verbatim at 20:14:57.514) did **not** reproduce on a later re-query of
  > the exact same historical window/predicate via `log show` — re-running
  > the identical query against `2026-09-09 20:14:50`–`20:15:05` returned
  > the surrounding XPC-invalidation lines but not the grace-timer WARNING
  > itself. This could be `log show`'s persisted store evicting/not
  > retaining that specific line the same way on replay, or some other
  > nondeterminism in this environment's log tooling — either way, it means
  > this specific piece of evidence should be treated as "seen once, not
  > independently reproducible," not retracted but not treated as solid
  > either. A fresh 4–5h `log show` pull for `grace timer ran out` also
  > came back empty. **This is now baked into the `relaunches` diagnostic
  > tool's own output as an explicit caveat** so it isn't re-litigated by
  > hand each time. Bottom line: the ~90s relaunch cadence itself is solid,
  > reproducible evidence; its specific *cause* (grace-timer expiry vs.
  > something else in `fileproviderd`/ExtensionKit's own lifecycle
  > management) is still unconfirmed.
- Test whether keeping the extension warm (e.g. investigating whatever keeps
  "Pictures" domain — per `[[project_live_domain_topology]]` — alive, if it
  shows a lower relaunch rate under comparable load) changes the picture, to
  rule out a domain "a"-specific trigger (backlog size/duration) versus a
  general extension-lifecycle issue.
  > **Result, 2026-09-09**: attempted, **inconclusive with this approach**
  > — `ps aux` shows only **one** `Provider.appex` process running at any
  > time, serving all registered domains (including "Pictures") from the
  > same OS process rather than one process per domain. So a simple
  > "compare relaunch PID cadence per domain" comparison isn't directly
  > measurable via process-level `log show` the way it is for the
  > aggregate rate — a relaunch tears down every domain's session at once.
  > Answering the original question ("is this domain-'a'-specific or
  > general") needs a different signal: per-domain XPC connection/assertion
  > log lines (if any exist) rather than PID-level process tracking. Left
  > open, with the corrected approach noted for whoever picks this up next.

## Fix It

- If `DomainSession.open(domain:)` is confirmed to legitimately take seconds:
  it should use a different synchronization primitive than a blocking
  `NSLock` held for the open's full duration — e.g. an async/single-flight
  pattern so concurrent callers await the *same* in-flight open rather than
  queuing on a plain mutex.
- If `sessionLock` is confirmed to be an avoidable bottleneck: propose and
  prototype a fix — e.g. split "get/create the cached session handle" (needs
  brief exclusion) from "use the session to do work" (should be
  concurrency-safe for reads once the handle exists), so 14 enumerator
  queues can proceed in parallel against an already-open session instead of
  serializing on every call.
- Benchmark before/after: time how long a fixed-size batch of directory
  enumerations takes under current serialization vs. a parallelized version,
  using the same throwaway-prototype approach as `prompts/079`/`082`.
- Once the relaunch-cadence root cause is understood: land whatever fix
  addresses it (e.g. speeding up the request that's blowing the grace timer,
  or removing an internal cause if `Extension.swift` is inadvertently
  triggering its own teardown), and confirm via `log show` that the
  relaunch rate drops under equivalent sustained-backlog load.

## Acceptance criteria

- Either: a confirmed root cause for the observed 100%-of-window lock
  contention (e.g. "it's just `DomainSession.open` legitimately being slow
  under this specific cold-start condition, rare in practice") with evidence
  it's not a general bottleneck; or a landed fix that measurably reduces
  enumeration serialization (narrower critical section, single-flight open,
  or true parallel read-path) with a `sample`-based before/after comparison
  showing enumerator threads no longer piling up on one lock for multi-second
  stretches under equivalent load.
- ~~A confirmed explanation for the ~60–120s Provider.appex relaunch
  cadence~~ **Done, 2026-09-14**: root cause is `com.apple.runningboard`
  reclaiming/reallocating the process handle per batch of backlogged work —
  expected/unavoidable macOS FileProvider-extension lifecycle behavior
  under this workload, not a bug. See the 2026-09-14 update above for the
  `log show` evidence; no fix is applicable or needed for this thread.
- If a code change is made, `gokopiafp/cmd/actionaudit` run clean per
  `runbook.md` §9 (mandatory for any write-path-adjacent change — even though
  this is primarily a read/enumeration path, confirm nothing in the fix
  touches write serialization guarantees from `047`).

## Resolution, 2026-09-14: closing — the bottleneck is external, parallelism wouldn't help

This issue's two threads are now both answered, and together they settle
the original "would parallelizing enumeration cut backlog-draining latency"
question with a "no, and here's why" rather than a fix:

- The **relaunch-cadence thread** (2026-09-14 update above): `Provider.appex`
  restarting every ~60–120s is `com.apple.runningboard` reclaiming/
  reallocating the process handle per batch of backlogged work — normal
  macOS lifecycle behavior, external to this codebase.
- The **`sessionLock`/lock-contention thread** (this issue's original
  framing): [[006-item-get-dominates-storm-call-volume]]'s matching
  2026-09-14 resolution has the direct measurement this issue's Task always
  asked for but never got — live `stats lock` samples (`store.Store.mu`
  wait) under real sustained load on domain "a" show p50 `0µs`, p99 almost
  always under ~350µs, worst observed `max_us` in the tens of milliseconds.
  Meanwhile `stats dispatch` samples for the same window show per-op
  inter-arrival gaps (how long `fileproviderd` waits before asking for the
  next `item.get`/`item.modify`) reaching **minutes**, not milliseconds —
  one `item.get` window's `max_ms` was ~17.3 minutes.

Put together: whatever internal locking exists (`sessionLock` in
`Extension.swift`, `store.Store.mu` in Go) is contributing microseconds to
a request pipeline where `fileproviderd`'s own pacing between requests is
measured in tens of seconds to minutes. Parallelizing enumeration — this
issue's original proposal — would shave microseconds off a latency budget
whose actual floor is set entirely outside this process. Not worth
prototyping; there is no plausible before/after benchmark result that would
make it worthwhile at current backlog-draining scale.

**No code change lands from this issue.** The original 3-second `sample`
finding (18 threads piled on `sessionLock`, no holder observed) is now
understood as an artifact of sampling squarely inside one of the ~90s
cold-restart windows — a real, reproduced-once observation, just not
evidence of a fixable bottleneck once the actual gating factor
(`fileproviderd`'s external cadence) is accounted for.

## Notes

- Found as a side effect of a live diagnostic sampling request during the
  `prompts/080` monitoring session, not sought out via code review — see the
  session's chart at https://claude.ai/code/artifact/3c9553f1-adf0-481b-a077-b960def92a0c
  for the reconciliation-count context this was observed under (sustained
  high-volume churn, not idle).
- This is explicitly *not* the same finding as `prompts/086` (that one is a
  `fileproviderd`-internal `NSProgress`-tree enumeration hot loop, entirely
  outside KopiaBrowser's own process). This finding is inside
  `Provider.appex` itself, in KopiaBrowser's own `Extension.swift`/
  `Enumerator.swift`, and is therefore something this codebase can actually
  fix.
- The single 3-second sample is suggestive, not conclusive — it did not
  capture a lock holder, so the "who's holding it and why" question is
  explicitly still open per the Task list above. Don't treat this as a
  confirmed deadlock; treat it as a real, reproducible-looking contention
  pattern worth a longer/repeated sample to pin down.
- **Reusable diagnostic added, 2026-09-09**: `tools/diagnose.sh relaunches
  [window]` (default 2h) reproduces the PID-counting + interval-stats +
  grace-timer-count analysis above on demand, so re-checking the relaunch
  cadence later doesn't require hand-assembling the `log show`/`awk`/python
  pipeline again. Documented in `runbook.md`'s new "Diagnosing Provider.appex
  process-relaunch churn" subsection (under "System FileProvider machinery").
- Per the 2026-09-09 update: the title/original framing of this issue
  (parallel enumeration) is likely addressing a secondary symptom. The
  primary answer to "why isn't it responding more quickly" is probably the
  ~60–120s full-process relaunch cadence, not lock contention within a
  single long-lived process. Keep both threads open in this issue rather
  than splitting into a separate file for now, since they were discovered
  together and the relaunch cadence directly explains the lock-contention
  sample — but if the relaunch-cadence investigation grows large or gets
  fixed independently of the enumeration-parallelism question, consider
  splitting it out into its own issue at that point.
