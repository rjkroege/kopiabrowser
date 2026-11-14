---
id: 144
title: "syncAnchorExpired from the working set makes fileproviderd loop with no backoff (240 calls/s)"
status: open
priority: low
type: bug
created: 2026-11-09
updated: 2026-11-14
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

- Task 3 half done: fpstate flags the FP_item_jobs type 5 / bit 21 rows (65fc5145, `fpdb/backlog.go` `anchorExpiredCondition`, `AnchorExpired`); no enumerateChanges-rate detector yet.
- Task 1 partly done: the "don't answer .syncAnchorExpired without a backoff" comment is at `DirectoryEnumerator.enumerateChanges` (7baaac4e), not yet at `WorkingSetEnumerator.enumerateChanges` or `Extension.mapError`. 147/150/160/162 all say never to answer it.
- Guest re-run 2026-11-11 (runbook.md, 164 decision 18): ~2,700 empty `workingSet.enumerateItems` answers in 50 s under `anchorExpiredUntil`; all 24 items survived and fpstate was clean. The loop is still there but caused no damage. Task 2 is still open.

## Restart here (2026-11-14)

State at the hand-off. Main is at fd3358c9, nothing is pushed, and the host runs Release 887b5a25.

Recommendation given in the walk-through, still waiting on the user's decision:

- **Finish task 1 only.** It is comments only, so it can merge without the VM gate (same rule as 134). Add a "never answer `.syncAnchorExpired` without a backoff (prompts/144, 080 E14(e): 21,178 calls in 89 s)" comment in two places:
  - `WorkingSetEnumerator.enumerateChanges` (`app/KopiaExtension/Enumerator.swift:223`): put it next to the Debug fault at :227, which is the only `syncAnchorExpired` in our code;
  - `Extension.mapError` (`app/KopiaExtension/Extension.swift:1371`): no error may map to it.

  Use the comment at `DirectoryEnumerator.enumerateChanges` (`Enumerator.swift:179`, 7baaac4e) as the model.
- **Skip task 2,** the rate-limited answer: no code path needs it.
- **Skip the rest of task 3,** the `enumerateChanges`-rate detector: fpstate already flags the FP_item_jobs signature (65fc5145).
- Then set `status: done` with a dated update that says tasks 2 and 3b were declined, and why.

To resume:

1. `git status`: it should be clean, on main.
2. Open this file for the user: `timeout 10 editinacme -nw prompts/144-sync-anchor-expired-tight-loop.md`.
3. Get the user's decision on the recommendation above, and apply it on a branch (`fix-144`).
4. Commit with the Co-Authored-By trailer, then merge to main. Don't push.

If task 2 is ever taken up, it needs:

- the Verify section above, run on the guest (`faults.json` `anchorExpiredUntil`, then remove it and run `make vm-fixture`);
- the full runbook §10 gate.

Next in the walk-through after 144: 152, 154, 162 (raising the `workingSet.`/`FEED` log level needs a go-ahead), 167, 168, 170–174 (173 needs the expected and actual Put Back path from the user), and 176 (backlog). 129 is deferred.
