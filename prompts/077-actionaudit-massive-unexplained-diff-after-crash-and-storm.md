---
id: 077
title: "actionaudit found ~95,000 unexplained/missing diff entries after today's crash+reconciliation-storm — matches the 046/047 resurrection shape but live spot-checks show no actual data loss"
status: superseded
priority: high
type: bug
created: 2026-09-03
updated: 2026-11-03
tags: [actionaudit, resurrection, 046, 047, crash, reconciliation, audit-trail]
---

## Goal

Determine why `gokopiafp/cmd/actionaudit` found a massive number of
snapshot-diff entries with no corresponding logged write-path action on
domain "a" today, and close the gap — either in the audit tool's own
detection logic (if these are false positives from conditions it doesn't
account for) or in the write path itself (if content is genuinely being
lost/resurrected without being logged).

## Context

Cross-reference: `runbook.md` §9 (`actionaudit` — "mandatory before
considering any change to the write path... verified"; its `MISSING` /
`UNEXPLAINED` / `MISMATCH` categories, and the note that some baseline of
findings is expected pre-047, not literally zero);
[[project_046_second_writer_resurrection]] and
[[project_047_single_writer_actor]] (the bug class this matches: a
tombstone-purge-on-write race that resurrects committed deletes, believed
closed 2026-08-16/live-verified 2026-08-31); `prompts/073` and
`prompts/074` (today's two live crashes and their fixes,
both deployed today via the `fileproviderd` restart this finding surfaced
during).

**What happened, 2026-09-03**: while investigating why `fileproviderd` was
taking hours to settle after a full daemon restart (triggered by deploying
073/074's fixes — the restart forced a from-scratch reconciliation of every
domain on the machine, not just ours), the user confirmed they had been
genuinely reorganizing domain "a"'s `making/` tree throughout the day,
entirely via Finder and shell commands against the mounted volume — **not**
via another machine or the `kopia` CLI directly (ruling out an external
writer as the explanation).

Running `actionaudit` against the live domain found:

```
actionaudit: 53474 missing, 42221 unexplained, 1 mismatch, 461 info
```

Sample `UNEXPLAINED` entries (manifest `5c64aa1e0c08ca2591d7e663125f8417`
against parent `d8f9e57b6197be17e24327d856721a11`):
- `making/liqui-blog` **removed** (d) — no logged delete action
- Dozens of files under `making/_preserved/vtk2.2/vtk/ugview2/...` **added**
  (f) — no logged create action
- Dozens of files under `making/_drafts/{stats,tpaste}/...` **added** (f) —
  no logged create action, including full `.git/` internals (`HEAD`,
  `config`, `hooks/*.sample`, `logs/refs/...`) for both

The tool's own message for each names the exact concern: *"the 046/047
resurrection shape if this path was previously deleted."*

**Live spot-check (this session + the user, independently): no actual data
loss found.** `making/liqui-blog` is not gone — it was renamed to
`making/_blog/liqui`, confirmed both by `ls` (real 2007-dated content,
intact) and by the user directly ("finder state aligns with my
expectation"). `making/_preserved/vtk2.2/vtk/ugview2/` has its real
1998-vintage files present. `making/_drafts/stats` and `.../tpaste` both
exist with real, recent content. **Nothing checked is actually missing or
corrupted on the live mount** — the gap is in the *audit trail*
(`actionaudit`'s diff-vs-log correlation), not (as far as spot-checked)
in the actual data.

**Leading hypothesis, not yet confirmed**: today is the first time this
session exercised this write path at this scale and under these specific
conditions simultaneously — two live crashes (`prompts/073`'s pagination
bug, at 06:05:54 and again at 08:41:53, the second because the fix hadn't
been deployed yet at that point), a full `fileproviderd` daemon restart
forcing a from-scratch reconciliation of a domain with an 833 MB metadata
store, and genuine heavy concurrent user reorganization throughout. Per
`design.md` §5.1's crash-safety design, dirty *content* is always durable
before its log line / queue entry — so a crash mid-write shouldn't lose
data, but it's plausible the specific **log line** for an in-flight
operation was lost with the killed process while the underlying store
mutation survived and was later swept into a snapshot — which would produce
exactly this shape (real, correct final state; no matching log entry) without
being an actual instance of the 046/047 race. This is a hypothesis, not
verified — `047-single-writer-actor-and-poll-confirmed-tombstone-purge.md`'s
own fix and regression tests should be re-read against this specific
crash-during-write scenario before assuming it's covered.

## Task

- Re-run `actionaudit` for a clean baseline once the current reconciliation
  storm fully settles (this session's numbers were captured mid-storm;
  confirm whether the finding count keeps growing, holds steady, or
  shrinks — `runbook.md` §9's `fileproviderctl dump | grep -A2
  "delete-item:\|create-item:"` pattern is the model to follow).
- Narrow down *when* the unexplained entries were introduced: correlate
  manifest `5c64aa1e0c08ca2591d7e663125f8417`'s timestamp against the two
  crash timestamps (06:05:54, 08:41:53) and the 11:11 daemon restart — if
  every unexplained entry clusters around one of those three events, that's
  strong evidence for the crash-during-write hypothesis over a live 046/047
  recurrence.
- Decide whether `actionaudit`'s heuristics need to account for a
  legitimate "content correct, log line lost to a crash" case as a distinct,
  lower-severity category from a genuine resurrection race — conflating them
  today makes every crash-adjacent write look like data corruption even when
  it isn't.
- If the crash-during-write hypothesis doesn't hold up (entries don't
  cluster around the crash/restart events), escalate: this would mean 047's
  fix has a gap under high-concurrency/large-scale conditions it wasn't
  tested against, and needs its own dedicated investigation against
  [[project_047_single_writer_actor]]'s original test coverage.

## Acceptance criteria

- A settled (non-mid-storm) `actionaudit` run's finding count is understood
  and either explained (crash-during-write, or another identified cause) or
  confirmed as a live bug with a fix in progress — not left as an
  unexplained 95,000-entry finding.
- If the crash-during-write log-loss theory is confirmed, either accept it
  as a known, harmless (content-safe) audit-trail gap and document it in
  `runbook.md` §9 next to `actionaudit`'s existing caveats, or fix the
  logging to be crash-safe too (e.g. logged before the operation completes,
  not after) if that's judged worth the cost.
- If it's a genuine resurrection-class bug, a regression test reproducing
  it (crash/kill mid-write, then check post-restart state against expected)
  is added, following the existing async-mutation conflict framework
  (`TestConcurrentWriterConflict`, `runbook.md` §9) as the pattern.

## Notes

- **Won't do, 2026-11-03**: closed by decision, not fixed. Replaced by
  [[120-sanity-check-extension-fileproviderd-communication]], which audits
  every fileproviderd↔extension interaction for consistency instead of
  chasing this one actionaudit diff.

- This is a **backlog** item, not started this session — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
  The next session picking this up should re-run `actionaudit` fresh rather
  than trusting this write-up's numbers, since the domain was still mid
  from-scratch-reconciliation when they were captured.
- Do not treat this as confirmed data loss without further investigation —
  every path spot-checked this session (by both the assistant and the user)
  was present and correct on the live mount. The concern is the *audit
  trail's* explanatory gap, which is still worth closing (it's exactly the
  kind of signal that caught the real 046 bug originally), not a report that
  data has actually gone missing.
