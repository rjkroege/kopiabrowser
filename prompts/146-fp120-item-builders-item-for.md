---
id: 146
title: "120 sub-prompt A: prove item(for:) returns the same item as every other path (three Go item builders, Item mapping), fix the UnderGit and makeItem read-only fallback divergences"
status: in-progress
priority: high
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, consistency, item, item-for, 120]
---

## Goal

Prove item(for:) returns the same item as every other path (three Go item builders, Item mapping), fix the UnderGit and makeItem read-only fallback divergences. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompt A
  (the task text), invariants I1, I3, I7, the shared `NSFileProviderItem`
  table and its 2026-11-09 drift check.
- [[121-fileproviderd-contract-violations-found-reading-120]] items 7, 8, 12.
- `design.md` §4, §5.2; `runbook.md` §2, §4.
- SDK `NSFileProviderReplicatedExtension.h` (`itemForIdentifier`: noSuchItem
  semantics), `NSFileProviderItem.h`.
- Code: `gokopiafp/session/ops.go` (`itemFromRecord`, `itemFromRecordLive`
  ~:148-191, `itemFromDirEntry` :232-255, `opDirEnumerate` ~:755-760,
  `opItemGet`), `snapshots.go` (`neverIndexSentinelItemFor`),
  `app/KopiaExtension/Extension.swift` `makeItem` :605-607,
  `capsresync.go` :58-72, `Item.swift`. Existing tests:
  `ItemMappingTests.swift`, `ops_test.go`, `never_index_test.go`.

## Task

Do 120 sub-prompt A steps 1-5 as written, with these updates:
- Item 7 is believed unreachable (only files go dirty with a Base,
  `store.go`:1452). Pin that with a test instead of fixing.
- **Fix item 8** (failing test first): `itemFromDirEntry` sets `UnderGit`
  the same way the record path does.
- **Fix item 12**: `makeItem` must not fall back to read-only capabilities
  on a transient `session()` failure. Since 135, `session()` can block about
  30 s, and capsMode doesn't record the fallback. Pass the session (or its
  r/o state) in. Check `mapDeleteError`'s call (:1143) too.
- Step 4 (not-found audit) result goes to Findings as a list of cases.

## Acceptance criteria

- `session/consistency_test.go` compares `dir.enumerate` with `item.get`
  field by field on a fresh store and after reopen, and passes.
- A Swift test compares both through `Item` (via `make vm-test-swift`).
- Items 8 and 12 are fixed with tests. Item 7 is pinned or refuted.
- Not-found audit recorded.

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
