---
id: 147
title: "120 sub-prompts E and L: prove every working-set change reaches fileproviderd exactly once and anchors never go backwards, now that the feed lives in KopiaWriter"
status: in-progress
priority: high
type: research
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, working-set, sync-anchor, writer, 120]
---

## Goal

Prove every working-set change reaches fileproviderd exactly once and anchors never go backwards, now that the feed lives in KopiaWriter. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompts E
  and L, invariant I5, and its drift check (the feed moved to KopiaWriter).
- [[121-fileproviderd-contract-violations-found-reading-120]] items 2, 3, 4.
- [[144-sync-anchor-expired-tight-loop]]: `.syncAnchorExpired` makes
  fileproviderd loop at about 240 calls/s.
- [[044-rebase-does-not-signal-live-enumerator]] (container signals).
- `design.md` Q3, §5.2; `runbook.md` §0, §2 (087 relaunch cadence).
- SDK `NSFileProviderEnumerating.h` (`finishEnumeratingChanges`,
  `suggestedBatchSize`, `currentSyncAnchor`), `NSFileProviderManager.h`
  (`signalEnumerator`).
- Code: `gokopiafp/session/session.go` :196-314 (`markItems*`/`drain*`),
  :796-813 (adopt), :1118 (close); `snapshots.go` :410-468;
  `capsresync.go` :122; `app/KopiaExtension/Enumerator.swift` :178-232;
  `Extension.swift` :220, :241, :301, :324, :334-343;
  `app/Writer/main.swift` :68-79, :212-221. Tests: `workingset_test.go`,
  `touched_containers_test.go`, `capsresync_test.go`, `adopt_test.go`,
  `coldstart_test.go`, `EnumeratorTests.swift`.

## Task

Do 120 sub-prompts E and L, re-framed by the writer move:
1. Enumerate the loss windows that are left: writer restart or redeploy,
   `invalidate` → `repo.close`, drain-before-finish, r/o appex sessions,
   and writer events dropped for a Provider that has gone away (no
   working-set signal on reopen unless `capsResync` is set). One Go test per
   window shows marked ≠ delivered.
2. **Fix item 3**: `currentSyncAnchor` must never return an anchor behind
   one already handed out. Remove the `"0"` fallback, and keep the up-to-30 s
   `session()` wait in mind.
3. **Item 4**: find out what made 044's live check pass. Then delete the dead
   `signalEnumerator(<container>)` loop (and the Go list, if nothing else
   uses it), or write down why it stays.
4. Batching: per-call vs per-finish cap (header text plus the existing
   `moreComing` path).
5. **Decision proposal, not implemented:** the persisted change journal
   (120 E). Cover replay from `from`, trimming, the 144 loop risk of
   `.syncAnchorExpired`, and whether "signal the working set on every
   reopen" is enough instead. Write it in Findings for the user.
6. L: a close/reopen Go test diffs `item.get` and `workingset.anchor`
   across a cold start (writer and in-appex sessions).

## Acceptance criteria

- Go tests for each loss window (red where a gap exists, documented).
- Item 3 fixed with a test; item 4 resolved (deleted or documented).
- Journal decision proposal in Findings.
- L cold-start test in `make test`.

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
