---
id: 006
title: "item.get dominates reconciliation-storm call volume — root cause unknown"
status: done
priority: high
type: research
created: 2026-08-11
updated: 2026-09-14
tags: [performance, reconciliation, investigation]
---

## Goal

Explain why `item.get` — already a pure `s.st.Get` local store lookup, zero
repo round trips — is the dominant throttled call volume during a real
reconciliation storm, and fix whatever's actually gating it.

## Context

[[005-dir-enumerate-cache]]'s Step 0 decision gate was written to check
"does `dir.enumerate` or `item.get` dominate storm call volume" before
claiming that plan addresses the reconciliation-storm cost. Answered live
2026-08-11 against a real storm on `KopiaBrowser-verify`: the extension log
showed **`item.get` 23,947 calls vs `dir.enumerate` 3,314 calls (repo
source) — roughly 7:1**. `item.get` has no batching lever even in
principle: `NSFileProviderReplicatedExtension`'s `item(for:request:completionHandler:)`
is a strictly single-item call, unlike `enumerateItems(for:startingAt:)`'s
page/cursor interface. So [[005-dir-enumerate-cache]]'s cache helps any
`dir.enumerate` calls that do happen, but does not touch this storm's
dominant cost.

## Task

Distinguish between the two live candidates, not yet separated:

- **Lock contention on the store** under concurrent reconciliation load —
  profile `store.Store.mu` contention during a storm.
- **`fileproviderd`'s own per-item pacing**, independent of extension-side
  latency — the `⧗throttling` markers are present in `fileproviderctl dump`
  regardless of how fast `item.get` itself answers. If this is the whole
  explanation, the fix isn't in our code at all.

Reproduce deliberately if possible (a throwaway domain under storm
conditions, per `runbook.md` §8's guidance to never use `KopiaBrowser-verify`
for destructive experiments) rather than waiting for the next incident.

## Acceptance criteria

- Root cause distinguished between store-side lock contention and
  `fileproviderd`-side pacing (or another cause not yet hypothesized).
- If store-side: a fix lands and the same log-count method
  (`tools/statsview.sh <log> opcalls`) shows `item.get` no longer dominating
  a comparable storm.
- If `fileproviderd`-side: documented as an external constraint outside this
  project's control, with the finding recorded in `runbook.md`.

## Notes

This is a live open question, not "wait for a storm to happen" — the next
storm should be profiled with this question specifically in mind, not just
re-observed the same way. Cross-reference: [[019-fileproviderd-runs-forever]]
covers the broader "why does reconciliation not converge" investigation this
finding is a data point for.

**Reproduced live, 2026-08-25** (routine "why is fileproviderd busy" check,
not a deliberate reproduction): `org.liqui.kopiabrowser.provider`
(~75-80k total items per the domain's Spotlight indexable count),
`fileproviderctl dump` showed `stream reset: no` (not a full storm) but
`reconciliation (N entries)` climbing steadily — 74,993 → 79,910 across a
~6-minute window — while `fileproviderd`'s per-domain `…: database` serial
dispatch-queue thread sampled at ~100% duty cycle doing genuine `sqlite3_step`
work (real `pread`s, not a spin loop; `sample 1081 5` confirms the "real work"
shape from `prompts/skills-reconciliation-monitoring.md`). A 20 s window of
`extension-stderr.log` during this: **498 `item.get` vs 14 `dir.enumerate`
(all `source:"repo"`, zero `source:"cache"`)** — same ~35:1-and-up skew as
the original 23,947:3,314 finding, still with zero cache hits, confirming
[[005-dir-enumerate-cache]]'s cache is structurally irrelevant to this
storm shape (its hit path never even engages) and this issue's root cause is
still unfixed three commits after 005/047 landed. Not yet re-run with the
store-lock-contention-vs-`fileproviderd`-pacing split this issue's Task asks
for — that profiling step is still open.

## Resolution, 2026-09-14: `fileproviderd`-side, confirmed and closed

The store-lock-contention-vs-`fileproviderd`-pacing split this issue always
asked for now has direct instrumentation, added by
[[090-attribution-logging-fileproviderd-vs-kopiabrowser-latency]] and
plotted live by `gokopiafp/cmd/backlogserver`: `store.Store.mu` wait
percentiles (closing the store-lock half of this question) and per-op
dispatch inter-arrival cadence (surfacing `fileproviderd`'s own pacing
directly, rather than inferring it from `⧗throttling` markers).

**Store-side lock contention: negligible.** Live `stats lock` samples from
today's session, taken under real sustained reconciliation load on domain
"a" (the same 9.1TB/~6.2M-item production domain, mid the multi-day replay
from the redeploy incident during [[088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots]]'s work):
```
{"count":2000,"min_us":0,"p50_us":0,"p99_us":77,"max_us":1428}
{"count":2000,"min_us":0,"p50_us":0,"p99_us":147,"max_us":1578}
{"count":2000,"min_us":0,"p50_us":0,"p99_us":2676,"max_us":44716}
```
p50 is consistently `0µs`, p99 is almost always under ~350µs (one outlier
window hit 2.7ms), and even the worst-case `max_us` across these samples
tops out in the tens of milliseconds. This rules out `store.Store.mu` as a
storm bottleneck outright — sub-millisecond typical wait, nowhere close to
gating anything at request-volume scale.

**`fileproviderd`-side pacing: dominant, by orders of magnitude.** The same
session's `stats dispatch` samples for `item.get` and `item.modify` (the
inter-arrival gap between successive dispatches of the *same op* into
`Manager.Call` — i.e. exactly "how long does `fileproviderd` wait before
asking us for the next one," independent of how fast we answer):
```
{"op":"item.get","count":500,"min_ms":0,"p50_ms":6,"p99_ms":27081,"max_ms":1039643}
{"op":"item.modify","count":500,"min_ms":0,"p50_ms":881,"p99_ms":59444,"max_ms":264655}
```
`max_ms:1039643` is **~17.3 minutes** between two consecutive `item.get`
dispatches within the same 500-call window; `item.modify`'s p99 alone is
**~59 seconds**. Nothing in a sub-millisecond-latency store lookup can
explain a 17-minute gap — this is `fileproviderd` itself choosing when to
ask, exactly the "fix isn't in our code at all" branch this issue's Task
flagged as a live possibility from the start.

**Verdict, per the Acceptance criteria's `fileproviderd`-side branch**: root
cause is `fileproviderd`'s own pacing, not store-side lock contention.
Documented here and in `runbook.md`'s dispatch/lock sections. No code
change lands from this issue — there is nothing on our side to fix.
Broader context: [[087-enumerator-serialized-on-single-session-lock-consider-parallelism]]'s
2026-09-14 close-out reaches the same conclusion from the request-dispatch
side (enumeration parallelism wouldn't help either, for the same reason).
