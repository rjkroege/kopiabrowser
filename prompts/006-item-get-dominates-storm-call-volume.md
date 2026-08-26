---
id: 006
title: "item.get dominates reconciliation-storm call volume — root cause unknown"
status: backlog
priority: high
type: research
created: 2026-08-11
updated: 2026-08-25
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
