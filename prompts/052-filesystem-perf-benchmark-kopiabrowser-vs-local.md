---
id: 052
title: "Filesystem perf benchmark: KopiaBrowser-mounted existing files vs local-only filesystem"
status: done
priority: medium
type: research
created: 2026-08-17
updated: 2026-11-08
tags: [performance, benchmark, fileprovider]
---

## Closed (2026-11-08)

Was `moot`; closed at the user's request, nothing left to do (see the moot resolution below).

## Goal

Quantify the perf gap between filesystem operations against an *already-
resident* (previously fetched/clean, not freshly created) file inside a
KopiaBrowser domain versus the same operation against an equivalent file on
a local-only (non-FileProvider) filesystem — a baseline benchmark, not tied
to a specific bug.

## Context

Filed 2026-08-17 alongside [[050-seed-prefetch-cache-from-delta-file]] and
[[051-kopiaignored-files-skip-indexing-and-prefetch]], during live
investigation of redundant re-download costs. Those issues are about
specific *avoidable* costs (re-downloading just-uploaded content, indexing
ignored files); this one is about establishing what the *irreducible*
per-operation overhead looks like once content is already resident and none
of those specific inefficiencies apply — the baseline everything else
should be measured against.

Related prior work: [[014-shell-ops-slow-against-nonreified-files]] measured
shell-op latency against *non-reified* files specifically (the
`fetchPartialContents` round-trip cost that 018's prefetch cache was built
to collapse). This issue is the complementary *steady-state* measurement:
once a file is fully resident/cached (post-018, post-050 if that lands),
how much overhead remains versus a plain local file, for ordinary
operations (stat, open+read, sequential read throughput, directory
enumeration of an already-warm directory).

## Task

Design and run a benchmark comparing, for a representative set of file
sizes/types (small text, medium image, large video — matching the shapes
already seen live, e.g. the ~1.3-1.7GB video files from 050's
investigation):

- `stat`/metadata lookup latency.
- Cold-vs-warm `open`+full-sequential-read throughput (warm meaning: already
  resident via 018's prefetch cache or a completed local write, no pending
  network fetch).
- Directory enumeration latency for a directory whose contents are already
  known/cached (`dir.enumerate` cache, [[005-dir-enumerate-cache.md]]) vs
  APFS `readdir` on an equivalent local directory.

Run each pair (KopiaBrowser-mounted vs local-only filesystem, same
underlying disk) under comparable conditions — same machine, same content,
back-to-back — and record absolute numbers, not just relative ratios, so
future regressions have a concrete number to compare against.

## Acceptance criteria

- A reproducible benchmark script (shell or Go, per project convention —
  see `tools/` for existing patterns) checked in, not just one-off numbers
  in this file.
- Results recorded in this file's Notes (or a linked results doc): per-
  operation latency/throughput for both KopiaBrowser and local-only, for
  each file-size/type category tested.
- Findings interpreted against known overhead sources already documented
  elsewhere (018's `fetchPartialContents` round-trip cost, 005's
  enumeration cache) — call out whether measured overhead is explained by
  known mechanisms or something new worth its own issue.

## Notes

No investigation done yet — this issue exists to capture the request and
establish scope. Benchmark methodology (tool choice, exact op set, sample
sizes) still to be decided when this is picked up.

## Resolution, 2026-09-14: deprioritized (moot), not measured

**Honest scope note**: unlike [[006-item-get-dominates-storm-call-volume]],
[[087-enumerator-serialized-on-single-session-lock-consider-parallelism]],
and [[079-survey-bulk-materialization-performance-levers]] (closed the
same day with direct profiling evidence), this issue's specific question —
steady-state per-op latency for an already-warm file, vs. local disk — was
never actually measured this session. No benchmark was run; this closure
is a priority call, not a technical finding.

The rationale: today's `prompts/090` dispatch/lock data (see 006/087/079)
showed `fileproviderd`'s own external pacing dominates observed
performance by orders of magnitude over anything in KopiaBrowser's own
request-handling path, under real sustained production load. That's
strong enough evidence that *no* KopiaBrowser-side performance work is
currently justified — including this baseline benchmark, whose only
purpose was to establish a number to prioritize *future* KopiaBrowser-side
optimization against. Marked `moot` rather than `done`: if steady-state
per-op overhead becomes suspect again for a different reason (e.g. a user-
reported stall on already-resident content, not backlog/reconciliation
load), this issue's Task/Acceptance criteria are still a valid starting
point and should be reopened rather than re-filed.
