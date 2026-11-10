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

Branch `worktree-agent-af37a0376a047bf3c` (base d250c64f).

- **B step 1 (I1, I2): property test added, passes after the B3 fix.**
  `TestDirEnumerateProperty` (`session/enumerate_property_test.go`, 915ffa0b):
  12 seeds × 80 random create/rename/reparent/delete steps plus rebases onto
  a second client's commits, on fakeRepo. Every directory is re-listed after
  every step: names unique, parent correct, exactly the model's children with
  stable IDs, no tombstone, no package descendant, the `.git` sentinel once
  iff the directory is named `.git`, and agreement with `item.get` on
  ID/name/parent/type (field by field is 146's). It found the package leak
  (fixed, below) and a rebase bug (New bugs 1). To keep it green until that
  is fixed, `propCommitMovesBeforeRebase = true` makes A commit pending
  moves before a rebase; set it false to reproduce.
- **B step 3: confirmed and fixed** (d7f06648). The header
  (`NSFileProviderReplicatedExtension.h`, `enumeratorForContainerItemIdentifier`)
  says: a container that "does not exist in the provider" → `NoSuchItem`;
  "This is also used to subscribe to live updates for a single document";
  `NotAuthenticated`/`ServerUnreachable` → "back off until the next time it is
  signalled"; "Any other error … will be considered to be transient and will
  cause the enumeration to be retried." There is no error code for a
  non-directory, so a document container now lists nothing. Before:
  - a file or symlink returned `invalid-request`, which mapError turned into
    `.serverUnreachable`, so fileproviderd showed an error and backed off;
  - a package root, or a directory inside a package, listed the package's
    descendants, which breaks I2 (fileproviderd knows a package as one item).

  Unknown and tombstoned containers stay `not-found` → `noSuchItem`.
  Not done: an up-front check in `enumerator(for:)`. The header says that call
  must "complete quickly", and `session()` can wait about 30 s for the writer.
  Tests: `TestOpDirEnumerateErrors` (changed), `TestPackageEnumerateListsNothing`,
  and Swift `testDirectoryEnumeratorUnknownContainerFinishesWithError` (now
  asserts `noSuchItem`) and `testDirectoryEnumeratorNonDirectoryContainerListsNothing`.
- **B step 2: guarantee decided and pinned** (d7f06648, Swift,
  `EnumeratorTests`; design.md §6). Within one `DirectoryEnumerator`
  instance, every child is listed exactly once, as of the first page. That
  includes children deleted between pages, which are still listed. A
  recreated instance resumed from a saved offset page resumes exactly if
  nothing changed. A delete that sorts before the offset makes it skip one
  child, and a create makes it repeat one. Four tests pin this. The live
  log shows no multi-page enumeration (every `dir.enumerateItems done` has
  count == total), so whether fileproviderd ever resumes a page on a new
  instance is unknown. **Decision proposal:** make the page the last name
  sent, not an offset (the list is name-sorted, and it fits in 500 bytes),
  so a resumed page never skips. A skipped child may be read as deleted.
- **C step 1 (I5): no hit, weak evidence.** I searched the host's persisted
  log with `/usr/bin/log show --last 90d --info`, subsystem
  `org.liqui.kopiabrowser`. It holds 138 lines in all, from 2026-11-05 02:47
  to 11-09 17:59. `.info` lines survive only from 11-09 05:09, and only
  faults are older. In that window there are 0 `dir.enumerateChanges`,
  15 `dir.enumerateItems`, 51 `enumerator(for:)` and 2
  `workingSet.enumerateChanges` lines. fileproviderd persisted 8 lines in
  5 days. The Go log (`extension-stderr.log`) has no per-call record of
  either path (Release builds log nothing). Side observation: 9
  `enumerator(for: root)` and 32 `enumerator(for: trash)` lines have no
  following `enumerateItems`/`enumerateChanges` line.
- **C step 3: done** (a72eb3b1). `DirectoryEnumerator.enumerateChanges` now
  logs `dir.enumerateChanges called …` at `.error`, and runbook §2 has the
  grep. The answer is unchanged. **Decision proposal:** keep "no changes,
  same anchor" until a hit shows up. Don't answer `.syncAnchorExpired` there
  without 144's backoff.
- **D step 1 (I1, I9): no `workingSet.enumerateItems` line** in the same
  window. That line logs at `.info`, so its absence says little. The Go op
  `workingset.baseline` never reached the 500-call `stats dispatch` threshold
  in any run of the Go log (the log goes back to 2026-07-29).
- **D: decision proposal, keep the baseline empty, for now.** Reasons:
  (1) The header (`NSFileProviderItem.h`, `…WorkingSetContainerItemIdentifier`)
  defines the working set as the items to keep indexed regardless of browsing,
  plus the cache of "files and directories previously enumerated", which
  fileproviderd maintains itself. Directories enumerate lazily through
  `enumerator(for:)`, so nothing we know is missing from fileproviderd's view
  when this is empty.
  (2) Seeding it with `ModifiedRecords` adds only local edits fileproviderd
  already holds (it made them). On a large delta it's a large first answer,
  O(delta), at exactly the moment (after a `syncAnchorExpired` or stream reset)
  when the header warns of "a very expensive scan".
  (3) The risk would be fileproviderd treating an empty answer as "delete
  everything in the working set". Nothing seen supports it: Finder state
  survived re-adds and resets (087, 141), and the header says only that the
  scan is expensive.
  To settle it, D step 2 (VM `fileproviderctl dump` counts before and after a
  forced re-enumeration of `KopiaTest`) remains, with the `workingSet.enumerateItems`
  line raised to `.error`/`.notice` so the call is seen. That's one line,
  left for the user to approve. If counts drop after re-enumeration, seed
  with `ModifiedRecords`.
- **K (I5, I9): store side confirmed for all four actions** (bb66baba,
  `session/actions_test.go`, all pass). For each action, every item the
  working-set feed reports is reported once and equals `item.get` and its
  parent's `dir.enumerate` entry (`reflect.DeepEqual`).
  - `TestActionSnapshotNowReportsCommittedItemsClean`: committed items are
    reported clean, and the feed drains.
  - `TestActionFetchNowReportsExternalChanges`: after `repo.poll`, another
    client's add, edit and delete are reported; the deleted ID is
    `not-found`.
  - `TestActionEvictHierarchyLeavesStoreUnchanged`: only clean candidates;
    prefetch emptied; listing, dirty count and feed unchanged.
  - `TestActionPutBackReportsGraftToWorkingSet`: the graft is reported once
    at the pinned version.

  The fileproviderd half is Z's. Side note: a PutBack with no r/w sibling
  completes with `noSuchItem` (`Extension.swift` performAction). It's a
  completion error, not an item answer, so there's no disk effect; not
  checked against a header.
- **Swift tests, VM run 2026-11-09** (guest 27.2, build a72eb3b1-dirty =
  6d409b0d; `make vm-test-swift ARGS=--fixture`): ext 177 tests, 0 failures,
  1 skipped (an existing SharedConstants test). App 91 tests, 0 failures.
  The six new or changed `EnumeratorTests` passed. `make vm-health` was
  healthy, and `make vm-fixture` restored the fixture afterwards.
- **Not done, needs Z:** B step 4 and D step 2 (live).

### New bugs

1. **Rebase forgets or corrupts uncommitted moves (data loss, high).**
   `gokopiafp/rebase.go` `rebaseDir` matches each `ChildrenOf(dir)` record by
   its *current* name against the new snapshot's listing. It checks
   `rec.Dirty`, but a moved or renamed record has `Dirty=false`
   (design §5.2), so it is treated as clean:
   - *Vanish.* An item moved into directory D, followed (before its commit)
     by an external snapshot that changes D's ObjectID, is not in D's new
     listing, so `forgetSubtree` runs and it's reported removed. Its old
     placement holds a tombstone, so the item is gone everywhere. The next
     commit deletes it from the repository.
   - *Swap.* After deleting X, renaming Y to X, and then an external
     snapshot where X still exists, `AdvanceBase(Y, X's entry)` runs. Y now
     lists X's children (property test: renamed `d1` → `.git` listed the old
     `.git/HEAD`), and Y's own content is lost at the next commit.

   This triggers when another Mac or the kopia CLI commits the same kTLD
   within the debounce window. Reproduce it by setting
   `propCommitMovesBeforeRebase = false` in `enumerate_property_test.go`:
   about 11/12 seeds fail with "missing" or "lists unexpected". Likely fix:
   in `rebaseDir`, treat a record whose placement differs from its base
   placement as a local edit (LWW keep, conflict if the base changed), the
   same as `rec.Dirty`.
2. **`Store.Rename` has no cycle guard (low).** Moving a directory into its
   own descendant isn't rejected. fileproviderd shouldn't send that
   (rename(2) gives EINVAL), but one would make `packageRootOf` and the
   `underGit` ancestor walk loop forever.
3. **Trash enumerator vs header (decision, low).** The header says that if
   the extension doesn't support trash, `enumerator(for: trashContainer)`
   "should fail the call with the NSFeatureUnsupportedError error code from
   the NSCocoaErrorDomain domain". We return `EmptyEnumerator`. fileproviderd
   asks for it often (32 logged calls on 11-09). Changing it needs a live
   check first.
