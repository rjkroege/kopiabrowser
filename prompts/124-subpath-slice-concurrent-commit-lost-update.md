---
id: 124
title: "Two subpath slices of one source that commit at overlapping times can lose one slice's edits: the read-latest → splice → save sequence is not atomic across Provider processes"
status: backlog
priority: high
type: bug
created: 2026-11-05
updated: 2026-11-05
tags: [subpath, lineage, snapshot, concurrency, data-loss]
---

## Goal

When several disjoint subpath domains of one source are mounted (the live
setup today), a snapshot committed by one slice must never drop another
slice's committed edits from the source's latest tree, however their
commits overlap in time.

## Context

- Subpath slices share one snapshot lineage per source
  ([[091-subpath-domain-mounts-disjoint-slices-shallow-placeholder]],
  memory `project_091_subpath_mounts_shared_lineage`); 091's "Why
  disjointness matters more sharply now" and its Task 4 writeup describe
  the carry-forward splice. 092 added the refresh before the splice and
  the `CheckSliceRootNotWholeSource` guard
  ([[092-improve-subpath-mounting-ui]]).
- design.md §7 (write path, asynchronous upload), §8 (two repository
  handles per domain), Q8 (LWW), and the 047 single-writer actor
  ([[047-single-writer-actor-and-poll-confirmed-tombstone-purge]]).
- **How a slice commits today** (`gokopiafp/createsnapshot.go`,
  `CreateSnapshot`, the `subpath != ""` branch):
  1. refresh both handles, `current := LatestSnapshot(source)` → X;
  2. `buildSpliceRoot` (`overlay.go:827`) rebuilds only the chain of
     directories from X's root down to the subpath and inserts this
     slice's overlay there; every sibling subtree is X's, untouched;
  3. upload, `SaveSnapshot` of the whole source tree, lineage-parent tag =
     this store's `baseManifest`.
- Sequential commits are correct (`TestSubpathSlicesShareOneLineage`,
  `subpath_splice_test.go`): the second slice's step 1 sees the first
  slice's snapshot.
- **The gap (found by reading the code, 2026-11-05; not reproduced).**
  Each mounted domain runs in its own `Provider.appex` process. The 047
  actor orders commits only within one session, so nothing orders slice
  A's commit against slice B's. The step 1 → step 3 window includes the
  whole upload, which can take minutes.
  - A and B both read X; A saves X+A; B saves X+B.
  - The latest is X+B, whose copy of A's subpath is X's old version. A's
    edit survives only in snapshot X+A, until retention expires it.
  - Probably worse: A's store base is now X+A. On A's next working-set
    rebase (`session.rebaseToLatest` → `gokopiafp.Rebase`), X+B is newer
    by StartTime, so it looks like an external change; A's clean records
    under the slice would move to X's old content. A's own mount would
    then show the edit undone. (Inferred from `rebase.go`; to be
    confirmed by the test in Task 1.)
  - Nothing detects it: the 047 lineage check covers deleted names, and
    nothing after `SaveSnapshot` compares the new latest against X.
- The same race applies across Macs: two Macs mounting different slices of
  one source each run their own commits, and an in-container lock can't
  reach the other Mac.

## Task

1. **Reproduce first, before any fix.** A fake-repo test (fake-repo
   harness in `session/fakerepo_test.go`, or the real fixture as in
   `subpath_splice_test.go`) with two slice sessions of one source, each
   with a dirty edit, where both read the same latest X before either
   saves (a hook between the splice and `SaveSnapshot`, like the existing
   `afterOverlayHook`). Assert: (a) the latest manifest contains both
   edits; (b) after A rebases onto the latest, A's mount still shows A's
   edit. Expect both to fail today; record the actual result here.
2. **Per-source lock on one Mac.** A lock file per source in the App Group
   container (every Provider process shares it), held from "read latest"
   through `SaveSnapshot`. Decide: blocking with a timeout vs. try-lock and
   re-arm the debounce; behaviour when a holder dies (flock releases on
   process exit); the interaction with `snapshotCloseGrace` and the
   close-time flush. Cost: slices of one source commit one at a time.
3. **Check and re-splice before saving.** After the upload, re-read the
   latest; if it is no longer X, splice onto the new latest and repeat
   (bounded). Re-uploading is cheap: the slice's tree is already in the
   repository and only the ancestor chain is rebuilt. kopia has no
   compare-and-swap on manifests, so this narrows the window but cannot
   close it alone.
4. **Repair after saving (multi-Mac).** After `SaveSnapshot`, list the
   source's snapshots; if one landed after X that ours didn't include,
   write a follow-up snapshot splicing our slice onto it. Converges
   rather than prevents. Decide with the user whether multi-Mac slices of
   one source are in scope; if not, document that they aren't supported.
5. Check whether a full-source domain's commit path needs the same
   treatment against an external writer (another Mac's slice). 091 forbids
   full-source + subpath coexistence on one Mac only.
6. Update design.md (§7 or Q8: the shared-lineage commit protocol) and the
   runbook (any new log line, lock file location).

Recommendation (2026-11-05): 2 + 3 together for one Mac; add 4 if
multi-Mac slices are in scope.

## Acceptance criteria

- The Task 1 test exists, failed before the fix, and passes after it,
  under `go test -race`.
- Two slices committing with overlapping windows produce a latest manifest
  containing both slices' edits, and neither mount reverts its own edit on
  the next rebase.
- No regression in `TestSubpathSlicesShareOneLineage` or the 047/092
  tests; `cmd/actionaudit` clean on a live two-slice run (runbook §9 makes
  it mandatory for write-path / snapshot changes).
- design.md and runbook updated.

## Notes

- Live state, 2026-11-05: several subpath slices are mounted on the host.
  Until this is fixed, overlapping commits in two slices of one source
  (e.g. a build touching both within one debounce window) can lose edits
  from the current tree. They stay recoverable from the earlier snapshot
  until retention removes it.
- Before trusting that a live loss already happened, check with
  `cmd/actionaudit` and `kopia snapshot list` (read-only); never touch the
  production repo to reproduce this. The live check belongs in the VM
  ([[123-vm-test-tooling]]).
- Related but separate: [[075-ui-mount-state-stale-when-backing-snapshot-removed]]
  item 3 (a slice whose subpath was deleted in the latest snapshot).
