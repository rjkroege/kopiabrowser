---
id: 149
title: "120 sub-prompts F and G: prove fetchContents and fetchPartialContents return bytes, item and range that agree with each other"
status: in-progress
priority: high
type: research
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, fetchContents, partial-fetch, item-version, 120]
---

## Goal

Prove fetchContents and fetchPartialContents return bytes, item and range that agree with each other. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompts F,
  G; invariants I4, I8; its drift check (050 fixed version churn, 136 fixed
  size-0 partial, fetch goes through the writer: packages 139, prefetch
  clones 132).
- [[050-seed-prefetch-cache-from-delta-file]], [[136-empty-file-partial-fetch-no-such-file]],
  [[139-package-materialize-through-writer-sandbox]].
- `design.md` §6, §5.2, Q6; `runbook.md` §2 (per-request overhead), §3
  (prefetch).
- SDK: `fetchContents`, `NSFileProviderPartialContentFetching`,
  `NSFileProviderMaterializationFlags`, `NSFileProviderFetchContentsOptions`.
- Code: `Extension.swift` :443-592, `DomainSession.swift` :460-512,
  `gokopiafp/session` read/content.ensure/package.materialize ops.
  Tests: `commit_refetch_test.go`, `content_ensure_test.go`, `package_test.go`.
- 145 finding: `FP_snapshot` keeps directories' old version/size/mtime
  (`dir-version`, info-only in fpstate). Decide: contract problem or not.

## Task

1. F step 1: the item-before-bytes race (edit or commit between `item.get`
   and the read). Go test first; **fix it if confirmed** (re-read the item
   after the bytes, or a generation check).
2. F step 2: does the package tree match `pkg:<gen>`?
3. F step 4 is largely settled by 050. Record what residual churn is left
   (Base ObjectID changed, other-writer bytes).
4. G step 1: a property test over (size, location, length, alignment).
5. **Decision proposals:** `.versionNoLongerAvailable`, `.strictVersioning`,
   `.knownSparseRanges` (G 2-3), and the `dir-version` question.

## Acceptance criteria

- Race test (and fix if confirmed); partial-range property test in
  `make test`.
- Decision proposals in Findings.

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
