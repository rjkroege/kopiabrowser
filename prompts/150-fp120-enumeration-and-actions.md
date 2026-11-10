---
id: 150
title: "120 sub-prompts B, C, D, K: prove directory enumeration lists exactly the live children, settle dir.enumerateChanges and the empty working-set baseline, and check custom actions"
status: in-progress
priority: high
type: research
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, enumeration, working-set, actions, 120]
---

## Goal

Prove directory enumeration lists exactly the live children, settle dir.enumerateChanges and the empty working-set baseline, and check custom actions. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompts B,
  C, D, K; invariants I1, I2, I5, I9.
- `design.md` §6, Q3/P6; `runbook.md` §2 "Believed benign but unverified",
  §3 (EvictHierarchy), §4 (`enumeratedAt`).
- [[144-sync-anchor-expired-tight-loop]] (affects C's `.syncAnchorExpired`
  option).
- SDK `NSFileProviderEnumerating.h` (`enumerateChanges`,
  `currentSyncAnchor`, working set, `materializedItemsDidChange`).
- Code: `Enumerator.swift` :72-176, `Extension.swift` `enumerator(for:)`
  :1121-1133, `performAction` :828-1013; `ops.go` `opDirEnumerate`;
  `snapshots.go` :372-374. Tests: `EnumeratorTests.swift`,
  `enumerate_cache_test.go`, `hierarchy_evict_test.go`, `putback_test.go`.

## Task

1. B step 1: a Go property test (random create/rename/reparent/delete/
   rebase plus `dir.enumerate`, I2 checks). B step 2: Swift paging test,
   including instance recreation.
2. B step 3: **fix** the unknown or non-directory container error code per
   the header (test first).
3. C step 1 and D step 1: grep the host's persisted unified log
   (`/usr/bin/log show`, read-only) for `dir.enumerateChanges` and
   `workingSet.enumerateItems` over the longest window available. Record the
   evidence. If none, add the `.error` log line (C step 3).
4. D: **decision proposal** (keep empty with the reason, or seed it with
   `ModifiedRecords`).
5. K: one store-side test per action (FetchNow, SnapshotNow,
   EvictHierarchy, PutBack).
B step 4 (live) and D step 2 (KopiaTest dump counts) wait for Z or the VM
token.

## Acceptance criteria

- Property and paging tests; container error code fixed.
- Log evidence for C and D recorded.
- K tests in `make test`.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### Findings

_(confirmed: test + commit; refuted: evidence; decision: proposal awaiting the user)_

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_
