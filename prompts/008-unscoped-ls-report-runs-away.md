---
id: 008
title: "Unscoped kopia-paths ls/report runs away on a large real domain"
status: backlog
priority: high
type: bug
created: 2026-08-10
updated: 2026-08-12
tags: [kopia-paths, performance, scaling]
---

## Goal

`kopia-paths ls` (and by extension `report`) must not run unbounded in time
and memory against a large real domain — it must either complete, produce
incremental output, or error, but never run for 20+ minutes producing
nothing while consuming multiple gigabytes.

## Context

Found 2026-08-10 while verifying the `kopia-paths ls` mount-inference fix
(part of [[028-kopia-paths-cli]] §7/§8/§10) against the real, already-indexed
`KopiaBrowser-verify` domain. Reproduction: `cd` into the live mount root
(so `--source`/`--prefix` infer to the whole source, no `--prefix`) and run
bare `kopia-paths ls` against the real cache.

**Observed:** the process ran 20+ minutes, RSS climbed past **9 GB** and was
still climbing, printed **zero lines of output** the entire time — force-
killed rather than completing or erroring. The cache's own sqlite file grew
to **4.2 GB** during/because of the run. The same binary from a small
subdirectory (`music/`) with the same inferred cache returned correctly in
well under a second, so this isn't just "the mount is generally slow."

**How this relates to [[029-kopia-paths-summary-tables]]:** that item
already flags an unscoped `report duplicates`/`report coverage` as an
acknowledged "minutes, not seconds" cost at real scale — this looks worse:
minutes-not-seconds would still produce output; this produced none in 20+
minutes and grew memory without bound. Plausibly a distinct bug on top of
that known scaling gap, not just the gap being felt for the first time
against real data.

## Task

**Unconfirmed hypothesis, not yet diagnosed:**

- `pathsindex.Ls` (`pathsindex/ls.go`) calls `resolvePath` and
  `membersOfObject` once per matched row, and `membersOfObject` is invoked
  unscoped (`sourceID: nil, subtreeRoot: nil`) even when the outer `ls` call
  itself is scoped to one source — an N+1 pattern of extra round-trip
  queries per file that could multiply badly across millions of rows.
- Separately, `cmdLs` (`cmd/kopia-paths/cmd_ls.go`) collects the entire
  `[]LsEntry` result in memory before printing anything — explains zero
  incremental output but not by itself the multi-gigabyte-and-climbing RSS
  for what should be a bounded row set.

Neither has been profiled or confirmed — this is a report of the symptom,
not a diagnosis. Next steps for whoever picks this up:

- Reproduce with `pprof`/a memory profile attached rather than `kill -9`.
- Check whether `entries_object_id` is actually being used by the
  `membersOfObject` query plan (`EXPLAIN QUERY PLAN`) at this row count.
- Check whether the cache sqlite file's growth is a real data increase or
  bloat from an unbounded in-DB temp structure (e.g. SQLite spilling a big
  sort/group-by onto the main db file rather than a separate temp file).

## Acceptance criteria

- Root cause (N+1 `membersOfObject` calls, unbounded in-memory result
  collection, SQLite temp-file spill, or something else) confirmed via
  profiling.
- Fix lands and the exact repro (`cd` into `KopiaBrowser-verify`'s mount
  root, bare `kopia-paths ls`) completes in bounded time/memory, or streams
  output incrementally instead of buffering the whole result.

## Notes

Not yet diagnosed as of 2026-08-12. Do not reproduce destructively against
`KopiaBrowser-verify` without care — this bug already forced one kill-9 on
the live domain's tooling process (not the domain itself, which was
unaffected).
