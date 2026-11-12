---
id: 121
title: "Fix the fileproviderd contract violations found while writing 120: unknown-item delete retries forever, lost change feed, ignored container signals, unstored fields answered as accepted, and more"
status: done
priority: high
type: bug
created: 2026-11-03
updated: 2026-11-12
tags: [fileprovider, contract, error-mapping, working-set, sync-anchor, item-version, modifyItem, deleteItem]
---

## Goal

Confirm or refute each candidate bug that issue 120's code reading turned up,
and fix the confirmed ones. Each is a place where the extension answers
fileproviderd in a way the SDK headers say is wrong, or in a way that
disagrees with another answer we give.

## Context

- Source: [[120-sanity-check-extension-fileproviderd-communication]]. Read its
  "Payload inventory" and "Global invariants" (I1–I9). Each item below names
  the 120 sub-prompt that holds the full analysis and the proposed test.
  Where 120's sub-prompt and this issue overlap, this issue owns the fix and
  120 owns the general proof.
- `design.md` §4 (item IDs, `itemVersion`, sync anchor), §5.2 (record
  states), §7 (write path), Q5 "Limits", Q8 (LWW).
- `runbook.md` §2: "Diagnosing lost moves/renames" (the error-mapping
  history: `op-failed` → `.serverUnreachable` drove the 2026-08-11 storm;
  `not-empty`, `already-exists`, `not-found` were split out), and
  "Diagnosing Provider.appex process-relaunch churn" (recycle every
  ~60–120 s under load).
- SDK headers, macOS 27 SDK:
  `$(xcrun --sdk macosx --show-sdk-path)/System/Library/Frameworks/FileProvider.framework/Headers/`.
  Quote them, not memory.
- Related: prompts/119 (the `modifyItem` mtime loop: the shape of bug 4),
  prompts/044 (container signals: bug 3), prompts/050 (re-download after
  commit: bug 5), prompts/065 (missing `symlinkTargetPath`: bug 7).
- Status of every item: **read from code on 2026-11-03, not observed live**,
  except where marked "confirmed in code".

## Task

Work the list in order. For each item: write the failing test first (Go in
`gokopiafp/session`, or Swift in `app/KopiaExtensionTests`), then fix, then
record the result under Notes → "Results". Items that turn out to be
non-bugs get a one-line refutation with the evidence.

1. **Deleting an unknown item retries forever** (120 sub-prompt J).
   Confirmed in code: `opItemDelete` (`gokopiafp/session/ops.go:1350`) maps
   every `Store.Delete` error except `ErrHasChildren` to `CodeOpFailed`,
   and Swift `mapError` turns that into `.serverUnreachable`. That includes
   "unknown item" (already gone). `NSFileProviderReplicatedExtension.h`,
   `deleteItem`: "If the deletion targets an item that is unknown from the
   extension … the extension should report a success." Fix: give
   `Store.Delete` a sentinel `ErrUnknownItem` and return success for it
   (outcome `duplicate`). This is the same retry-forever shape as the
   2026-08-11 storm.
2. **The working-set change feed is lost on a process recycle** (120
   sub-prompt E). The pending updated, deleted and touched sets live only in
   memory (`gokopiafp/session/session.go`, `markItems*` / `drain*`), and are
   cleared when read, before `finishEnumeratingChanges` runs. The `from`
   anchor is ignored. A recycle between `snapshot.completed` and
   fileproviderd's next `enumerateChanges` loses the clean transition and
   any rebase deletions. Expected symptom: a stuck "waiting to upload"
   badge, or an externally deleted file still shown. Proposed fix (design
   in 120 E): a persisted change journal in `store.bbolt`, replayed from
   `from`, answering `.syncAnchorExpired` below the trim point.
3. **`currentSyncAnchor` can go backwards** (120 sub-prompt E).
   `app/KopiaExtension/Enumerator.swift:227` falls back to `"0"` when the
   session won't open. Fix: return nil, or fail; never an anchor older than
   one already handed out.
4. **Container signals are ignored by the SDK** (120 sub-prompt E).
   `NSFileProviderManager.h`, `signalEnumerator`: "When using
   NSFileProviderReplicatedExtension, only call this method with
   NSFileProviderWorkingSetContainerItemIdentifier. Other container
   identifiers are ignored." `Enumerator.swift:212` signals each touched
   container after the working-set feed (044). Find out what actually made
   044's live check pass, then delete the dead signalling or document why it
   stays.
5. **Unstored fields answered as accepted** (120 sub-prompt I and H).
   `modifyItem` forwards `contentModificationDate` only together with
   `.contents` (`Extension.swift:530`). `creationDate`, `lastUsedDate` and
   `favoriteRank` are never stored. Yet both `createItem` and `modifyItem`
   return `stillPendingFields = []`, which per the header means our returned
   value "will be propagated to the disk". So `touch -m` on its own may be
   reverted by fileproviderd, and could loop like 119. Fix: store the mtime
   on its own, and list fields we really don't store in
   `stillPendingFields`.
6. **`contentVersion` changes on every commit when the bytes don't** (120
   sub-prompt F; also 050). A dirty file's version `local:<gen>` becomes the
   kopia ObjectID when it goes clean (`session/ops.go` ~129–138). The header
   says a contentVersion change makes fileproviderd assume new content. This
   may cause the re-downloads in 050, and was the trigger of 116's hard-link
   split. Measure first (log `fetchContents` per item around a commit), then
   decide: keep the pre-commit version when bytes are equal, or use a
   content hash for dirty files.
7. **Dirty symlink with a Base has no target** (120 sub-prompt A).
   `itemFromRecordLive` sets no `symlinkTargetPath` when
   `rec.Dirty && rec.Base != nil`. That is the 065 failure shape.
8. **`contentType` differs between enumerate and `item(for:)`** (120
   sub-prompt A). `itemFromDirEntry` never sets `UnderGit`
   (`session/ops.go` ~153–160 only sets it on the record path), so a file
   under `.git` can get a rich UTType from `dir.enumerate` and `.data` from
   `item(for:)`. Violates I1.
9. **Read-only mutations answered with `noSuchItem`** (120 sub-prompts I and
   J). Confirmed in code: `Extension.swift:909-910` maps `read-only` to
   `.noSuchItem`. Per the header, `noSuchItem` makes fileproviderd delete
   the item's disk copy. For `deleteItem` the header's answer is
   `.deletionRejected`; pick the right code for create and modify.
10. **Recursive deletes don't report descendants** (120 sub-prompt J). The
    header asks that a recursive delete report every deleted item through
    the working set. `Store.Delete(recursive)` purges descendants without
    `markItemsRemoved`. Decide whether fileproviderd needs it (it started
    the delete) and test.
11. **`.mayAlreadyExist` and `baseVersion` ignored** (120 sub-prompts H and
    I). Reimports create a second record or collide into `already-exists` →
    `.filenameCollision` → fileproviderd renames (the "(restored)" copies
    shape). `baseVersion` is never compared, so a local modify or delete
    silently wins over a rebase change. Q8 says LWW, so this may be by
    design; record the decision and test it.
12. **`makeItem` can flip capabilities to read-only** (120 sub-prompt A).
    `(try? session().isReadOnly) ?? true`: a transient session-open failure
    gives a r/w item read-only capabilities. Pass the session in.

## Acceptance criteria

- Every item 1–12 has a result under Notes → "Results": confirmed and fixed
  (commit), confirmed and deferred (linked issue), or refuted (evidence).
- Items 1, 3, 9 (error codes and anchor) are fixed, each with a test, in
  `make test` / `make test-swift`.
- Item 2 has a decision on the change journal; if adopted, a Go test that
  kills the session between mark and delivery shows nothing is lost.
- Any fix that changes what fileproviderd sees gets a live check with the
  user before it is called done (memory: verify against the live mount, not
  the store alone).
- `design.md` §4 and `runbook.md` §2 are updated in the same change as any
  code that lands.

## Notes

- Filed 2026-11-03 from 120's list of candidates, at the user's request.
- Ranking by expected impact (from 120 Notes): 1, 2, 5, 6, 4, 8, 9. 3 is
  cheap and goes with 2.
- Live work follows the `kopiabrowser-deployment` skill. Check
  `ps aux | grep kopiabrowser` before any build. Never `kill` the Provider.
  Never `find` under `~/Library/CloudStorage`.

### Results

- 9: fixed in [[135-rw-capabilities-cached-after-domain-turns-ro]]
  (branch `135-rw-capabilities-after-ro`, VM-verified 2026-11-07 for create/modify): r/o
  create/modify → `.cannotSynchronize`, delete → `.deletionRejected`.
- 6: fixed by 050 (`76ad85de`, `commit_refetch_test.go`), found by 120's
  drift check 2026-11-09.
- 7: refuted, the state can't be reached. Pinned by
  `TestDirtySymlinkWithBaseIsUnreachable` (146, b2083d92).
- 8: fixed in [[146-fp120-item-builders-item-for]] (b2083d92): `itemFromDirEntry`
  sets `UnderGit`.
- 12: fixed in 146 (fca0588b): `makeItem(_:from:)` takes the answering
  session; VM test red then green.
- 1: fixed in [[148-fp120-mutation-answers-create-modify-delete]] (4998f974):
  `store.ErrUnknownItem` → success.
- 10: fixed in 148 (4998f974): the header requires it; purged descendants go
  to `markItemsRemoved`.
- 5, 11: decision proposals in 148, waiting on the user (5's mtime half is
  143).
- 3: fixed in [[147-fp120-working-set-feed-anchors-lifecycle]] (9e2391c5,
  44d03433).
- 4: dead signalling removed in 147 (70489009); 044 worked through the feed.
- 2: mostly fixed by the writer move; residual windows W1-W4 in 147, the
  graceful-exit case filed as [[156-invalidate-closes-writer-session]];
  stage 1 is [[160-persist-pending-working-set-changes-on-close]], batching is [[161-page-working-set-feed-by-suggested-batch-size]], W2/W3 measurement (journal decision after it) is [[162-measure-working-set-loss-windows-w2-w3]].

## Update 2026-11-12

- Status → done. Every item has a result; the remaining work is tracked
  in named issues.
- 1: 148 (4998f974). 2: writer move + 156/160 (stage 1, group A a2e8704d)
  + 161 (paging, 3142e79f); journal (stage 2) decided from 162's numbers
  (162 review). 3: 147 (9e2391c5, 44d03433). 4: 147 (70489009). 5: 143 +
  164 decision 5 (group F 31803d01): mtime stored alone,
  `stillPendingFields` always empty; unstored fields documented in
  design.md §5.2. 6: 050 (76ad85de). 7: refuted (146). 8: 146 (b2083d92).
  9: 135. 10: 148 (4998f974). 11: 164 decisions 6 (`.mayAlreadyExist`
  matching) and 8 (stale delete → `.deletionRejected`), group F
  31803d01; modify stays LWW (Q8); live reimport check pending in 154
  (review). 12: 146 (fca0588b).
- Unfixed and untracked: none.
