---
id: 014
title: "Shell ops (tar xzf etc.) against a not-reified file make progress extremely slowly"
status: done
priority: high
type: bug
created: 2026-07-31
updated: 2026-08-12
tags: [performance, fetchpartialcontents, diagnosis]
---

## Goal

Diagnose why shell operations against de-reified files were extremely slow,
and fix the root cause.

## Context

**Diagnosed (2026-07-31):** measured live via `Extension.swift`'s
`fetchContents`/`fetchPartialContents` start/done/`elapsed_ms` logging plus
the Go-side `fetch` stats event, against a real `tar xzf` of a de-reified
28.4 MB fixture (`pi-game-boy.tgz`) end to end: **19.7 minutes, 24.7 KB/s
effective throughput, 1,793 aligned-block fetches.**

**Root cause: not our code.** The kopia repo read (~8 ms median, Go side)
and the full Swift round trip (~27 ms median) together account for only ~5%
of the ~659 ms average per-block cycle. The remaining ~95% (~640 ms median,
stable across the entire run) is dead time between our `fetchPartialContents`
completion and the *next* request even arriving — i.e. it's in
`fileproviderd`/the kernel's per-block round-trip scheduling for a
sequential lazily-materializing reader, outside `Extension.swift`/
`gokopiafp` entirely.

## Task

The fix for this is [[018-prefetch-cache]] (originally sketched as
`perf-improvement.md` #4): background-download the whole item to a growing
scratch file and answer every request with a cheap APFS clone of it,
reporting back however much is ready — collapsing the *number* of round
trips subject to the ~640 ms external gate, per Apple DTS guidance
(`fetchPartialContents`'s requested range is a floor, not a contract).

## Acceptance criteria

- See [[018-prefetch-cache]]'s acceptance criteria — that issue is this
  one's actual fix.

## Notes

Live confirmation (2026-08-05), after [[018-prefetch-cache]] shipped: the
exact same `tar xzf pi-game-boy.tgz` fixture collapsed from 1,793 calls /
19.7 minutes to **1 call / 158 ms**. This issue is closed as fully resolved
by that work — kept as its own record since it's the original diagnosis
that motivated it.
