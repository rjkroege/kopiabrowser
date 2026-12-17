---
id: 144
title: "syncAnchorExpired from the working set makes fileproviderd loop with no backoff (240 calls/s)"
status: done
priority: low
type: bug
created: 2026-11-09
updated: 2026-11-15
tags: [fileprovider, enumeration, working-set, anchor]
related: [080, 044, 054]
---

## Problem

When the working set's `enumerateChanges` answers
`NSFileProviderError(.syncAnchorExpired)`, fileproviderd re-enumerates
the working set and calls `enumerateChanges` again at once, with no
backoff. In 080 E14(e) (guest, macOS 27.2, Debug fault injection via
`faults.json` `anchorExpiredUntil`) that was **21,178 calls in 89 s**. While
it lasted our commit's FP-side ingest was stuck; it went through as soon
as the fault window ended.

In fileproviderd's database it shows only as `FP_item_jobs` type 5 on
root and trash with condition `2097152` (bit 21), reason `32768`, and a
flapping `FP_throttle` row (root, job type 27). The two job rows stayed
after the window.

## Today

Our code never returns `syncAnchorExpired`: `Extension.mapError` has no
path to it, and the only `syncAnchorExpired` in `app/KopiaExtension` is
the Debug-only fault (`Enumerator.swift`, `Faults.anchorExpired`). So
this is a hazard, not a live bug. The 2026-09-04 host reading of
"stream reset pending, FP anchor 179" fits this shape, so it may have
been fileproviderd's own anchor reset rather than ours.

## What to do

1. Pin the current behaviour: a comment at `WorkingSetEnumerator.enumerateChanges`
   (and at `mapError`) saying never to answer `syncAnchorExpired` without
   a backoff, citing 080 E14(e).
2. If we ever need it (an anchor Go can't serve, e.g. after a store
   reset), answer it at most once per N seconds per domain and otherwise
   return a full change set from the baseline instead.
3. Add a detector to the `fpstate` tool (080 W7): `FP_item_jobs` type 5
   with condition bit 21 on root/trash, and an `enumerateChanges` rate
   from the extension log above some threshold.

## Verify

- With `anchorExpiredUntil` set on the guest, after the change in (2):
  `enumerateChanges` calls stay at the backoff rate, and a commit made
  during the window still lands. Remove `faults.json` and
  `make vm-fixture` after.
- The full runbook §10 list before merging.

## Update 2026-11-12

- Task 3 half done: fpstate flags the FP_item_jobs type 5 / bit 21 rows (44c072e4, `fpdb/backlog.go` `anchorExpiredCondition`, `AnchorExpired`); no enumerateChanges-rate detector yet.
- Task 1 partly done: the "don't answer .syncAnchorExpired without a backoff" comment is at `DirectoryEnumerator.enumerateChanges` (315fda3f), not yet at `WorkingSetEnumerator.enumerateChanges` or `Extension.mapError`. 147/150/160/162 all say never to answer it.
- Guest re-run 2026-11-11 (runbook.md, 164 decision 18): ~2,700 empty `workingSet.enumerateItems` answers in 50 s under `anchorExpiredUntil`; all 24 items survived and fpstate was clean. The loop is still there but caused no damage. Task 2 is still open.

## Done 2026-11-15

- Task 1 done. The "never answer `.syncAnchorExpired` without a backoff" comment is now in all three places: `DirectoryEnumerator.enumerateChanges` (315fda3f), `WorkingSetEnumerator.enumerateChanges` (next to the Debug fault, the only `syncAnchorExpired` in our code), and `Extension.mapError`. Comments only, so this merged without the VM gate (same rule as 134).
- Task 2 declined: the rate-limited answer. No code path returns `syncAnchorExpired`, and the 2026-11-11 guest re-run showed the loop does no damage. If a future path needs an anchor Go can't serve, take up task 2 then. It needs the Verify section above on the guest, plus the full runbook §10 gate.
- Task 3b declined: the `enumerateChanges`-rate detector. fpstate already flags the FP_item_jobs type 5 / bit 21 signature (44c072e4), which is enough to spot the loop.
