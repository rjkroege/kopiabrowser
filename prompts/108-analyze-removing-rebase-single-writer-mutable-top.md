---
id: 108
title: "Analyze what simplifies if rebase goes away because no one else writes the mutable top"
status: backlog
priority: medium
type: research
created: 2026-10-12
updated: 2026-10-12
tags: [rebase, simplification, write-path, lineage, subpath, analysis]
---

## Goal

A written analysis, not code: if KopiaBrowser assumes **the mutable top of a
mounted source is never modified by anyone else**, how much code, test
surface and failure history can be removed, and what has to replace rebase
to keep the assumption true or detected?

## Context

- Rebase today: design.md Q3 "Fast-forward on refresh"; `gokopiafp/rebase.go`
  (398 lines: `Rebase`, `rebaseDir`, `lineageChecker`, `forgetSubtree`) and
  `session/snapshots.go` `rebaseToLatest` (poll-driven, actor-serialized).
  Tests: `rebase_test.go`, `rebase_fake_test.go` and seven
  `session/rebase_*_test.go` files (livelock, stale read, second-writer
  resurrection, delete-ordering fuzz, dirty sibling, continuous write/poll
  race, wiring).
- Bugs that exist only because of rebase or the concurrent-writer model it
  serves: 034 (rebase resurrects deleted item after upload commit), 043
  (rebaseToLatest livelock), 044 (rebase signal enumerator), 046/047
  (second-writer delete resurrection → lineage tombstones + single-writer
  actor), 092 (subpath slice re-rooted onto the whole source). Also
  `conflict.detected` / LWW (design.md Q8, P7, P8's
  `TestConcurrentWriterConflict`), `baseManifestTime`, the `rebase` stats
  event, and `cmd/actionaudit`'s `UNEXPLAINED`/`MISMATCH` classes
  (runbook §9).
- **Who else can write the mutable top today** (each must be ruled out,
  handled, or detected if the assumption is adopted):
  1. **Sibling subpath slices of the same source on this Mac.** One source has
     one shared lineage across all its slices (prompts/091; memory "091
     subpath mounts need shared lineage"). Slice A's commit makes a new
     whole-source manifest. Slice B's subtree is unchanged, but its
     `baseManifest` goes stale. Rebase currently advances B (a no-op diff
     inside B, pruned by ObjectID). Without rebase, B's next commit still
     splices onto the *current latest* (`createsnapshot.go`
     `buildSpliceRoot`), so B's content is safe. What still needs B's base
     to advance (conflict check, `baseManifestTime`, actionaudit pairing)?
  2. **The same source mounted on another Mac.** Since 095 the repository
     syncs via iCloud Keychain to every Mac (013: two-Mac sync verified
     2026-09-22/23), so two Macs can mount one source r/w.
  3. **External kopia clients**: the CLI, the production snapshotter (043:
     "an automated snapshotter commits every few minutes" to a source),
     `declutter` (105).
  4. **A pinned or read-only domain**: never rebases already
     (`pinnedManifest` short-circuit); unaffected.
- design.md §8: two repo handles per domain (read vs upload) and the
  read-handle refresh exist partly for polling/conflict detection, so check
  whether they survive too.

## Task

1. Inventory: every function, field, store meta key, stats event, FFI/Swift
   path (`Enumerator.swift`, `DomainSession.swift` rebase references) and test
   that exists *only* for rebase or concurrent-writer handling. Give line
   counts. Separate "deletable" from "simplifiable" (for example
   `lineageChecker`, tombstone purge timing, the actor serialization of
   poll vs. upload).
2. For each writer in 1–4 above, say what happens under the assumption if it
   writes anyway (silent overwrite? lost edits? a forked lineage?), and the
   cheapest **enforcement or detection** option. Candidates: one r/w mount
   per source across all Macs (a lease or marker in the repo); r/w only for
   sources whose host/user is this Mac; refuse r/w when the source's latest
   manifest lacks our lineage Parent tag; demote to read-only + notice on
   detection.
3. Decide what replaces rebase for writer 1 (sibling slices): a cheap
   "advance base to latest without diffing" step, or nothing at all.
4. Note what users lose: external changes to a mounted r/w source no longer
   appear live. Compare with prompts/054's "Restore from…" pinned mounts as
   the read path for other clients' snapshots.
5. Recommend: adopt, adopt partially (for example drop external-change
   fast-forward but keep the conflict *detection*), or keep rebase. Size
   the follow-up implementation issues.

## Acceptance criteria

- This file's Notes hold the inventory (with line counts), the per-writer
  table and a recommendation Robert can approve or reject.
- Every claim about current behaviour cites file:line or a prompts/ issue,
  verified against the code on `main`, not this summary.
- No code changes in this issue.

## Notes
