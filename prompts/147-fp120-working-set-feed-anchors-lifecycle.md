---
id: 147
title: "120 sub-prompts E and L: prove every working-set change reaches fileproviderd exactly once and anchors never go backwards, now that the feed lives in KopiaWriter"
status: done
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

Worked 2026-11-09 on branch `worktree-agent-afb47c05d47e4e9d5` (from
`120-fp-consistency` 32e5df17). Commit hashes are on that branch.

Header text this rests on (macOS 27.2 SDK):
- `NSFileProviderReplicatedExtension.h`, working set enumerator: "the system
  will only ask for changes from the last requested sync anchor or the last
  returned sync anchor and the extension should be prepared for it." And:
  "The expiration of the sync anchor of the working set will cause a very
  expensive scan of all the items known by the system."
- `NSFileProviderManager.h`, `signalEnumerator`: "When using
  NSFileProviderReplicatedExtension, only call this method with
  NSFileProviderWorkingSetContainerItemIdentifier. Other container
  identifiers are ignored. The system will automatically propagate working
  set changes to the UI, without explicitly signaling the containers
  currently being viewed in the UI."
- `NSFileProviderEnumerating.h`: `finishEnumeratingChanges` "is used to
  complete a batch of changes"; `suggestedBatchSize`: "it is suggested it
  split the list of changes into several batches … The system enforces a
  maximum of 100 times the suggested size." `finishEnumeratingWithError`:
  "If the enumeration fails with NSFileProviderErrorSyncAnchorExpired, we
  will drop all cached data and start the enumeration over starting with
  sync anchor nil."

**1. Loss windows: confirmed, one Go test each** (`session/feed_loss_test.go`,
0e4a0a79). Each asserts the gap as it is today (marked ≠ delivered) and logs
the lost IDs. A fix flips the assertion.

| Window | Test | What is lost |
|---|---|---|
| W1 `repo.close`: writer SIGTERM/redeploy (`main.swift` closes every session) **and `Extension.invalidate()`** | `TestFeedLossRepoCloseDropsMarkedCleanTransition` | a commit's clean transition marked before the close |
| W1b the close-time flush (`Session.close` → `flushAndClose` commits, marks, then the session is gone) | `TestFeedLossCloseFlushCommitIsNeverReported` | every edit still pending at a graceful close |
| W2 drain before finish (`workingSetChangesBatch` clears the sets while building the reply) | `TestFeedLossDrainBeforeFinish` | the whole reply, if it doesn't reach fileproviderd; a re-ask from the old `from` resends nothing |
| W3 r/o appex session, killed after a rebase | `TestFeedLossReadOnlyAppexRebaseDeletionAcrossCrash` | an external deletion: rebase already persisted `AdvanceBase`, so the next rebase is a no-op |
| W4 writer drops the event for a gone Provider; adopt doesn't signal | `TestFeedLossAdoptGivesNoSignalForPendingChanges` | nothing is lost, but the adopt reply gives the Provider no reason to signal, so delivery waits for fileproviderd |

Notes on the windows:
- **W1 is wider than the drift check says.** `Extension.invalidate()` calls
  `DomainSession.close()`, which sends `repo.close` through the writer
  transport. So a graceful Provider exit (runbook §0.1: fileproviderd
  invalidates an idle Provider about 5 s after its last request) closes the
  writer's session too. Adoption only helps when the Provider dies without
  `invalidate`. See New bugs.
- **W1b: how common it is depends on when fileproviderd invalidates.** If
  the idle invalidate came before the 30 s debounce, every edit followed by
  idleness would be committed by the close-time flush and never reported (a
  stuck "waiting to upload" badge). Guest check, 2026-11-09 (macOS 27.2,
  this build): a file written into KopiaTest at 16:48:31 (`createItem done
  item=i8`). The Provider (pid 40228) stayed up. The debounce committed at
  16:49:01 (`snapshot.started`/`completed`), and `workingSet.changes: +1 -0
  batch 200` reported it 40 ms later. No `invalidate` within 75 s. So in
  this run there was no idle invalidate inside the debounce window, and the
  normal path delivered the clean transition. W1b stays a real code path
  (domain reload, writer SIGTERM, a later invalidate with edits still
  pending), but the runbook's "about 5 s" idle invalidate didn't happen here.
  The observed `suggestedBatchSize` was 200.
- **W3 narrows "r/o appex sessions".** A r/o feed carries only rebase
  changes, and those are marked and drained inside one `workingset.changes`
  call. So the r/o window is W2 across a process death. It is permanent
  because the rebase is already in bbolt.
- The capability re-report (`capsresync.go` `capsResyncNext`) has the W2
  shape too: the cursor advances before the reply is delivered, so a lost
  reply skips that batch. Not tested separately.
- `uploading` is memory-only. A writer death mid-upload leaves fileproviderd
  showing the spinner, but the reopen re-arms the debounce on the dirty
  records, and the next push re-reports them. Self-healing; no test.

**2. 121 item 3 (anchor goes backwards): confirmed and fixed.**
- Go half (be8f44c9): `bumpChangeAnchor` queued `changeGen` for the async
  drain and returned it, so a crash before the drain reopened at an older
  anchor. It now flushes first. `TestWorkingSetAnchorIsDurableBeforeItIsReturned`
  failed on every run before ("anchor 1 handed out, 0 after a crash") and
  passes after.
- Swift half (fe00e728): `currentSyncAnchor` no longer falls back to `"0"`.
  It answers the highest anchor this process handed out for the domain
  (`WorkingSetAnchorWatermark`, recorded on every `currentSyncAnchor` and
  `finishEnumeratingChanges`), else nil, and runs off the caller's thread
  (the up-to-30 s `session()` wait). Tests in `EnumeratorTests.swift`:
  `…IsNilWhenSessionUnavailableAndNothingHandedOut`,
  `…FallsBackToHighestHandedOut`, `…RecordsTheFinishedAnchor` (replace
  `…FallsBackToZeroWhenSessionUnavailable`). Swift results: see "VM run".
- What fileproviderd does with a nil current anchor is not documented and
  not observed. Nil is only answered when no session can open and this
  process never handed out an anchor (a fresh process on a broken domain).

**3. 121 item 4 (container signals): resolved, signalling deleted**
(2c248dfc).
- What made 044's live check pass: the working-set feed itself. 044's live
  log shows `workingSet.changes: +3 -0` before `signaling 3 touched
  container(s)`: the new file plus its two changed ancestors, each a
  `didUpdate` carrying its parent. Per the header, fileproviderd propagates
  those to the UI; the container signals were ignored.
- In code, `Rebase` appended `dirID` to `TouchedContainers` only next to
  appending a child of `dirID` to `Updated`/`Added`/`Removed`, and every
  non-root directory with a changed child is itself `Updated` (content
  addressing). So the list carried nothing the feed didn't.
- `TestRebaseFeedCarriesAChangedChildOfEveryChangedContainer` (the old
  `touched_containers_test.go`, renamed `rebase_feed_test.go`) asserts a
  changed child in the feed for every container 044 used to signal, and none
  for `code/build`. It passed with the list still present and after removal.
  `TestExternalAdditionSurvivesLocalDirtySiblingInSameDirectory` now checks
  the feed instead of the container list.
- Deleted: the Swift `signalEnumerator(<container>)` loop, the
  `touchedContainers` reply field (Go and Swift), the session's
  `containersTouched` set, and `RebaseResult.TouchedContainers`. Nothing
  else used them. Live check: `make vm-e2e` accept phase on this build (see
  "VM run").

**4. Batching: decision proposal.**
- The header defines a batch as what one `finishEnumeratingChanges`
  completes, so "a maximum of 100 times the suggested size" most likely
  applies per finish. prompts/078 proved it per `didUpdate` call (a crash
  at 20,000 = 100 × 200), and Swift already chunks `didUpdate` by
  `suggestedBatchSize`. But each `workingset.changes` reply is one finish,
  and only the capability re-report (prompts/135) bounds a reply and sets
  `moreComing`. `TestFeedReplyIsNotBoundedByBatchSize` pins it: 151 items
  for batch size 1 in one reply, `more=false`.
- Exposure: a commit or rebase of more than 100 × `suggestedBatchSize`
  items (20,000 at 200), e.g. a large `git clone` into a mount, then one
  commit.
- Proposal: page the ordinary feed the way the re-report does: drain at
  most `suggestedBatchSize` IDs per reply (sorted, the rest stay pending),
  set `more`, and Swift finishes with `moreComing: true`. Header: "Telling
  the system about the latest sync anchor more frequently will reduce the
  number of re-enumerations on system reboot." It's small without a
  journal, and comes for free with one. To settle per-call vs per-finish
  first: on the guest, create 20,100 files in KopiaTest, let one commit
  cover them, and watch the Provider log for an assertion or crash at the
  finish.

yes. do that.

**5. Persisted change journal: decision proposal (not implemented).**

The header's guarantee makes the journal small: fileproviderd only asks from
the last anchor it requested or the last one we returned. So the extension
only needs the changes after the last *requested* anchor.

- *Shape.* A `changes` bucket in `store.bbolt`, key = generation
  (big-endian uint64), value = `{updated: [ids], removed: [ids]}`. The
  anchor stays the generation. IDs only: the reply resolves each ID's
  current record, so a replay is idempotent, and removed beats updated (as
  now).
- *Atomic with the change.* A journal entry must be written in the same
  drain batch as the store change it reports (`CommitSnapshot`'s clean
  transition, `Rebase`'s `AdvanceBase`/`Forget`/`Register`, `Graft`).
  Otherwise W3 stays open: the state is persisted, the report isn't. This is
  the real cost: the store's mutating calls take the IDs to report.
- *Replay from `from`.* `enumerateChanges(from: g)` returns the union of
  entries with gen > g, paged by `suggestedBatchSize` with `moreComing`
  (item 4), and finishes at the last gen included.
- *Trimming.* On each request from `g`, delete entries ≤ g: by the header
  fileproviderd never asks from below its last request again. The journal
  then holds at most one unacknowledged reply plus new marks.
- *`from` we can't serve* (ahead of our gen after a store reset, or below
  the trim point). **Don't answer `.syncAnchorExpired`**: 144 measured
  fileproviderd re-asking at about 240 calls/s with no backoff (21,178
  calls in 89 s), and the header calls the expiry "a very expensive scan of
  all the items known by the system". Instead answer a full re-report
  (the `capsResyncNext` walk, paged with `moreComing`) and finish at our
  current gen. If `.syncAnchorExpired` is ever needed, at most once per N
  seconds per domain (144 item 2).
- *Fixes:* W1, W1b, W2, W3 by construction (nothing in memory), and makes I5
  provable: delivered = ⋃ journal entries > the acknowledged anchor.
- *Is "signal the working set on every reopen" enough instead?* No. It only
  fixes W4. After W1, W1b, W2 or W3 there is nothing left in memory to
  deliver, so a signal finds an empty feed.
- *Cheaper staged alternative.*
  1. Stage 1 (small): `Session.close` writes the pending sets to a meta key
     before `st.Close`, and open reloads them. The adopt and open replies
     carry `pendingChanges: true` when the sets aren't empty, and the
     Provider signals the working set on it. This fixes W1, W1b and W4: the
     graceful paths, which W1b suggests are the common ones.
  2. Stage 2: the journal above, for W2 and W3 (crash and lost reply), once a
     live count shows how often those happen.
- Recommendation: stage 1 now, the journal after measuring. The user decides.

stage 1 is good.

**6. L (cold start): confirmed consistent for quiescent state**
(`session/lifecycle_coldstart_test.go`, b29c333f; the batching test is in the same commit). `item.get` for root,
its children and a committed file, plus `workingset.anchor`, are identical
across a Provider restart that adopts the writer session, a writer restart
(fresh Manager), a r/o in-appex `invalidate` (repo.close) and a r/o in-appex
crash. Anchor not behind in all four. The one exception is by design of the
test: items dirty at the close are committed by the close-time flush (W1b).

**VM run** (2026-11-09, guest macOS 27.2, build b29c333f plus this doc
edit, `make vm-health` healthy):
- `make vm-test-swift ARGS=--fixture`: KopiaExtensionTests 174 tests, 0
  failures, 1 skipped (`SharedConstantsTests`, no source tree on the guest).
  KopiaBrowserTests 91 tests, 0 failures. The four new or changed
  `currentSyncAnchor`/finished-anchor tests passed.
- `make vm-e2e ARGS=accept`: PASS. Another client's snapshot (add, edit,
  delete) reached the live KopiaTest mount with no container signals, so
  item 4 holds live.
- The W1b log check is above. `make vm-fixture` ran afterwards.

### Open

- Filed 2026-11-10: stage 1 → [[160-persist-pending-working-set-changes-on-close]] (W1, W1b, W4); batching experiment → [[161-page-working-set-feed-by-suggested-batch-size]]; W2/W3 measurement first (stage 2 decided from it) → [[162-measure-working-set-loss-windows-w2-w3]].

- When does fileproviderd invalidate an idle Provider on macOS 27? This
  decides how often W1/W1b happen. Count `invalidate for` lines in the
  extension log against write times over a longer guest run.
- Batching per call vs per finish (item 4): the 20,100-file guest experiment.

### New bugs

- **`Extension.invalidate()` closes the KopiaWriter session.**
  `DomainSession.close()` sends `repo.close` through the writer, so every
  graceful Provider exit (idle invalidate, about 5 s) ends the writer's
  session: the working-set feed is dropped (W1), pending edits are committed
  by the close-time flush with no report (W1b), and `invalidate` holds
  `sessionLock` while the flush waits for an upload (up to
  `snapshotCloseGrace`). Sessions were meant to outlive their Provider
  (`main.swift` header, runbook §0.1). Candidate fix: for a writer session,
  `invalidate` drops the handle without `repo.close` (the writer keeps it
  for adoption); only domain removal or reconfiguration closes it. Needs a
  decision on when the writer then closes idle sessions.
