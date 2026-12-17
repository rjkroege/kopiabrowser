---
id: 120
title: "Sanity-check every fileproviderd↔extension interaction: inventory each payload, then prove we never hand fileproviderd inconsistent answers"
status: done
priority: high
type: research
created: 2026-11-03
updated: 2026-11-12
tags: [fileprovider, consistency, invariants, enumeration, working-set, sync-anchor, item-version, testing, debugexercise, audit]
---

## Restart notes (2026-11-09)

**Branch:** `120-fp-consistency`, cut from main at 75edaeea (145 merged,
not pushed). Nothing on it yet but these notes.

**State:** not started. Nothing of the Task below has been done. "Findings"
is empty, and neither `tools/fp120-scenario.sh` nor `gokopiafp/cmd/fpaudit`
exists. Between 11-03 and now the issue only had doc edits.

**What changed since this was written (read before trusting the text below):**
- **The live store is readable.** [[122-kvdump-against-live-store-empirical-check]]:
  `cp -c` clone, then a bolt read-only open with `Options.Timeout`. Z step 2
  is unblocked without the "Audit Subtree" action, though the action is still
  the preferred source because it uses the extension's own `makeItem`.
- **Z step 3(d) is solved, and more.** [[145-fpstate-reconciliation-backlog-tool]]
  built `gokopiafp/fpdb`. `fpdb.Locate` finds the domain's database by the
  xattr `com.apple.file-provider-domain-id`, so the "which `<uuid>`" problem
  is gone. `fpdb.Clone` copies wal then db, so we never open fileproviderd's
  own files. `cmd/fpstate <domain>` already runs a four-way comparison:
  store ↔ `FP_snapshot` (versions parsed field by field) ↔ `FS_snapshot` ↔
  the disk walk (`gokopiafp/fswalk`, dataless-safe). It exits 4 on a
  mismatch. **Build `fpaudit` on fpdb/fpstate's `consistency.go`**, adding
  the expected-state table and the kopia snapshot leg. Don't write a
  parallel joiner.
- **Known fpstate findings that Z will hit:**
  - `FP_snapshot` keeps directories' old version, size and mtime after every
    commit and every external poll. fpstate reports this as info-only
    `dir-version`. Decide under F/E whether it's a contract problem: we
    don't signal parents, or fileproviderd doesn't refetch them.
  - `.DS_Store` has no `FS_snapshot` row.
- **Candidates already fixed or filed:**
  - 121 item 9 (r/o mutations → `noSuchItem`) was fixed by 135.
  - [[143-touch-t-mtime-reverted-on-mount]] is the confirmed form of
    candidate 3 (`touch -m` not stored but answered as accepted, I).
  - [[144-sync-anchor-expired-tight-loop]] is relevant to C/E: what
    `.syncAnchorExpired` does to fileproviderd.
  - Record all three under Findings.
- **The inventory has drifted.** 130–145 merged since 11-03. In particular,
  KopiaWriter now holds the store (sessions run there whenever the writer
  is reachable), 135 changed the r/o capability handling, and 137/139
  changed caching and package materialization. Re-check the inventory
  against the code first; the acceptance criteria require it.
- **The host and guest are both macOS 27** (guest 27.2). The Notes below
  say guest 26.6.2, which is stale. Re-verify older fileproviderd claims.

**Where to start:**
1. Re-check the payload inventory against the current `Item.swift`,
   `Extension.swift`, enumerators and `gokopiafp/session`.
2. A, then E: Go tests in `gokopiafp/session`, which already has
   `ops_test.go`, `coldstart_test.go`, `metadata_test.go` and so on to
   extend. One issue per confirmed bug, linked from 121 if it's one of
   121's items.
3. Z only with the user's go-ahead. Guest-first, with faults and
   destructive work on a `KopiaTest` domain or the VM (`runbook.md` §10,
   `tools/vm/README.md`). Never `--add-test-domain` on the host.

**Rules:** the full runbook §10 gate on this branch's build before merging.
Commit or push only when asked. Never `find`/`ls` on a mount. Never open
fileproviderd's database files directly; use `fpdb.Clone`.

## Drift check (2026-11-09, HEAD 4ef2220b)

The inventory below was re-checked against the code. Rows that changed are
marked **(drift 11-09)** in place. Summary:

- **The change feed moved to KopiaWriter.** r/w domains run their Go session
  in KopiaWriter (`app/Writer/main.swift`, reached through
  `WriterClient.swift`). `itemUpd`/`itemDel`/`containersTouched`
  (`session.go`:196-314) are still memory-only, but now in the writer, and a
  reopening appex adopts the existing session (`session.go`:796-813). So an
  appex recycle no longer loses the feed for r/w domains. It is still lost on:
  - a writer crash, SIGTERM or redeploy (`main.swift`:212-221 closes every
    session);
  - `invalidate()` → `repo.close` (`Extension.swift`:334-343);
  - the appex dying between the drain in `workingset.changes`
    (`snapshots.go`:422-443) and `finishEnumeratingChanges`;
  - any r/o or forced-r/o domain, whose session still lives in the appex.

  **New gap:** the writer drops events for a Provider that has gone away
  (`main.swift`:68-79). On reopen the appex only signals the working set
  when `capsResync` is set (`Extension.swift`:301), so the clean transition
  can wait until fileproviderd asks on its own.
- **Fixed since 11-03:** 121 item 6 (version churn, fixed by 050 `d3c8685c`:
  `rec.CommittedContentVersion()`, `ops.go`:148-153); item 9 (r/o mutations,
  fixed by 135); size-0 partial fetch (fixed by 136).
- **Can't happen:** 121 item 7. A record only goes dirty through reconcile,
  `createEntry` (no Base) or `UpdateContent` (files only, `store.go`:1452).
  So no symlink is ever dirty with a Base.
- **Worse since 135:** 121 item 12. `session()` can now wait about 30 s for the
  writer, and the read-only fallback item is not recorded in capsMode
  (`capsresync.go`:58-72), so the 135 re-report never corrects it.
- **Caution:** [[144-sync-anchor-expired-tight-loop]]: `.syncAnchorExpired`
  from the working set makes fileproviderd loop at about 240 calls/s. Any
  design that answers it (E, C) must deal with that.
- **Work split** (2026-11-09) into stream sub-issues, each worked in its own
  worktree: [[146-fp120-item-builders-item-for]] (A),
  [[147-fp120-working-set-feed-anchors-lifecycle]] (E, L),
  [[148-fp120-mutation-answers-create-modify-delete]] (H, I, J),
  [[149-fp120-fetch-fidelity]] (F, G),
  [[150-fp120-enumeration-and-actions]] (B, C, D, K),
  [[151-fp120-z-audit-tooling]] (Z tooling, guest dry run only). M comes
  after these.

## Goal

Make sure fileproviderd only ever gets consistent answers from the extension.
Two deliverables:

1. **A payload inventory.** For every call fileproviderd makes into the
   extension, and every observer/manager call we make back: what fileproviderd
   gives us, what we return, and what we could return but don't.
2. **A way to prove consistency for each interaction.** One self-contained
   sub-prompt per interaction (below). Each names the invariants that must
   hold and the test, model or live cross-check that would prove them.

This is research and test design. Fixes found along the way get their own
issue files, one per bug, unless the fix is trivial.

## Context

**Replaces [[077-actionaudit-massive-unexplained-diff-after-crash-and-storm]]**
(`prompts/077-actionaudit-massive-unexplained-diff-after-crash-and-storm.md`,
closed 2026-11-03 as won't-do). 077 chased one `actionaudit` diff, ~95,000
unexplained/missing entries after a crash plus a reconciliation storm, with no
data loss found. Instead of explaining that one diff, this issue checks the
contract underneath it: if every answer we give fileproviderd is consistent,
the audit trail's gaps can only come from known places (crashes, the
in-memory change feed, below).

Specific cross-references:

- **Related issues updated 2026-11-03.**
  [[045-audit-harness-fileprovider-cross-check]]: its going-forward proposal
  makes the store-vs-fileproviderd per-directory comparison one named check
  inside this issue (sub-prompt Z). Read it read-only from fileproviderd's
  sqlite db. [[080-measure-fileproviderd-backlog-size-proposal]]: has the
  `backlogserver`/`reconciliation_table` method, and also the gotcha that a
  db must be proven to belong to our domain before it is trusted.
  [[050-seed-prefetch-cache-from-delta-file]]: the same `contentVersion`
  `local:N` → ObjectID churn this issue lists as a candidate finding.

- **The contract.** `design.md` §2, first two bullets
  (`NSFileProviderReplicatedExtension`; fileproviderd owns the on-disk tree,
  the extension only answers). `design.md` §3-Q2 op table: each Swift entry
  point maps to one `kfp_call` op.
- **Identity, versions, anchors.** `design.md` §4: synthetic stable item IDs,
  `itemVersion` (contentVersion = ObjectID, metadataVersion = metadata hash),
  sync anchor. In the code today the anchor is a per-store counter, not the
  manifest ID (`gokopiafp/session/snapshots.go`, `metaChangeGen`).
- **Working-set change feed and rebase.** `design.md` Q3, "Fast-forward on
  refresh"; P6 ("reported set"); P7 (signal on `snapshot.completed`).
- **Record states and packages.** `design.md` §5.2 (Clean / Created /
  Content-modified / Moved / Tombstone / Uploading; packages, prompts/074).
- **Metadata round-trip limits.** `design.md` §5 Q5 "Limits": owner bits
  only, xattrs fileproviderd does and does not report, hard links (116),
  chmod (117), flags and birth time (113).
- **Write path.** `design.md` §7 (deltas, debounce, commit skips stragglers),
  Q8 (LWW), Q9 (no trash).
- **Operational history.** `runbook.md` §2:
  - "Diagnosing lost moves/renames": the error-mapping history. `op-failed` →
    `.serverUnreachable` drove storms; `not-empty`, `already-exists` and
    `not-found` were split out.
  - "Believed benign but unverified": `DirectoryEnumerator.enumerateChanges` is
    a no-op and has no `currentSyncAnchor`.
  - "System FileProvider machinery": `fileproviderctl dump` / `enumerate` /
    `materialize` / `evaluate`.
  - "Hard links inside the mount" (116).
  - "Diagnosing Provider.appex process-relaunch churn": RunningBoard recycles
    the appex every ~60–120 s under load. This matters for the in-memory
    change feed (sub-prompt E).
- **Tools.** `runbook.md` §3 (`tools/testsnap.sh`, eviction safety), §4
  (store, `kvdump`), §5 (stats, `backlogserver`), §9 (`actionaudit`, `e2e.sh`).
  Also `gokopiafp/cmd/childaudit` and `gokopiafp/cmd/linkaudit`.
- **Past bugs of exactly this class** (inconsistent or ill-typed answers to
  fileproviderd): prompts/065 (missing `symlinkTargetPath`), 073/078 (page and
  batch caps), 074 (package kind mismatch), 085 (symlink create), 119
  (sentinel mtime year 0001 → `modifyItem` loop every 200 ms), 044 (rebase
  not visible live).

**Source of truth for the API**: the SDK headers, read for this issue from
`$(xcrun --sdk macosx --show-sdk-path)/System/Library/Frameworks/FileProvider.framework/Headers/`
(MacOSX27.0.sdk): `NSFileProviderReplicatedExtension.h`,
`NSFileProviderEnumerating.h`, `NSFileProviderItem.h`,
`NSFileProviderManager.h`, `NSFileProviderTesting.h`,
`NSFileProviderDomain.h`, `NSFileProviderModifyItemOptions.h`. Quote the
header, not memory, when a sub-prompt depends on a contract detail.

**Code surveyed** (2026-11-03, `main` at 045389ce):
`app/KopiaExtension/Extension.swift`, `Enumerator.swift`, `Item.swift`,
`DomainSession.swift`, `KopiaFFI.swift` (`FFIItem`), `app/Provider/Info.plist`,
`gokopiafp/session/ops.go` (`opItemGet`, `opDirEnumerate`, `itemFromRecord`,
`itemFromRecordLive`, `itemFromDirEntry`, `opItemDelete`),
`gokopiafp/session/snapshots.go` (`workingSetAnchor`/`Baseline`/`Changes`),
`gokopiafp/session/session.go` (`markItemsChanged` / `drainItemUpdates` and
friends, dispatch).

### What `debugexercise` is

`debugexercise` is a live, read-write domain the user mounts for live
checks: `~/Library/CloudStorage/KopiaBrowser-debugexercise`, a subpath slice
of the production source `rjkroege@adaskin:/a` (prompts/091 slices). It was
the scratch domain for 113 ("Live, 2026-11-03 … `debugexercise` r/w"), 116
("Live results (2026-11-01, `debugexercise` …)", user: "Use
~/Library/CloudStorage/KopiaBrowser-debugexercise") and 117 ("just continue
to use debugexercise"). Everything written there is snapshotted into **the
production repository's `/a` lineage** (117: "`r117` is left in `/a`'s
snapshots with the `hl116` files, for the user's cleanup"). Using it is the
user's established practice, but it is not a throwaway repo. See the
constraints in Notes.

## Payload inventory

Legend, for each call below: **Given** is what fileproviderd passes in.
**Returned** is what we pass back (completion handler / observer). **Could
return, don't** is API surface we leave unused or ignore. "Ignored" means the
parameter is received and never read.

### Shared: the `NSFileProviderItem` we return (`Item.swift`)

Every response that carries an item builds it with `Extension.makeItem(_:)` →
`Item(ffi, readOnlyDomain:)`. The `FFIItem` comes from one of three Go
builders, which can disagree (sub-prompt A): `itemFromRecord` (+
`itemFromRecordLive`) for stored records, `itemFromDirEntry` for children
registered during `dir.enumerate`, and `neverIndexSentinelItemFor` for the
synthetic `.metadata_never_index`.

| Property | What we return | Gap / note |
|---|---|---|
| `itemIdentifier` | store ID (`root` ↔ `.rootContainer`) | IDs never reused? Unproven (invariant I3). |
| `parentItemIdentifier` | `ffi.parent`; root → `.rootContainer` | |
| `filename` | `ffi.name` | |
| `contentType` | package UTType; `.folder`; `.symbolicLink`; `.data` if `underGit`; else from the extension | `itemFromDirEntry` never sets `UnderGit`, so a file under `.git` can get a rich UTType from `dir.enumerate` and `.data` from `item(for:)` (candidate, unverified). |
| `documentSize` | files only | nil for packages. |
| `symlinkTargetPath` | `ffi.symlinkTarget` for `s` | `itemFromRecordLive` sets no target for a **dirty symlink with a Base** (`rec.Dirty && rec.Base != nil`): the prompts/065 failure shape (candidate, unverified). |
| `contentModificationDate` | `ffi.modTime` | |
| `creationDate` | **not returned** | The store holds `BirthTime` for package files (113), and a Base `DirEntry` may carry birth time in `Attributes`. |
| `lastUsedDate`, `favoriteRank` | not returned | Declined (design Q9). |
| `tagData` | the `_kMDItemUserTags` xattr | |
| `extendedAttributes` | xattrs that pass `fileProviderSyncs` | |
| `fileSystemFlags` | owner rwx from the mode; dirs always rwx | `.hidden` / `.pathExtensionHidden` never set, though `UF_HIDDEN` is stored for package files (113). |
| `itemVersion.contentVersion` **(drift 11-09)** | clean: ObjectID, or the kept `local:<gen>` after our own commit (050, `CommittedContentVersion`); Debug `fault-stale` injection; dirty: `local:<gen>`; package: `pkg:<gen>`; sentinel: `neverindex-2` | Changes from `local:N` to the ObjectID on every commit with **unchanged bytes**. The header says a contentVersion change makes fileproviderd assume new content and re-download if needed. 116 saw this transition trigger the hard-link split. |
| `itemVersion.metadataVersion` | name, size, modTime (float), mode, xattr digest, joined by a bar | No parent ID; float formatting of the mtime. Fine per the header (fileproviderd only stores it), but unprincipled. |
| `isUploaded` / `isUploading` | `!dirty` / `uploading` | Eviction safety depends on this (runbook §3). |
| `uploadingError` | **not returned** | Could surface a failed snapshot, a conflict (Q8), or a permanently skipped commit straggler (§7). |
| `downloadingError` | not returned | |
| `capabilities` **(drift 11-09)** | read-only or read-write sets (`Item.capabilities`); `readOnlyDomain` = configured r/o, pinned, or forced r/o (writer down); a mode change re-reports every item (135, `capsresync.go`) | `makeItem` uses `(try? session().isReadOnly) ?? true`: if the session can't open, items flip to read-only capabilities (candidate inconsistency). |
| `contentPolicy` | `.downloadLazily` for files and packages, else `.inherited` | |
| `childItemCount` | not returned | Cheap for a fully registered dir (`enumeratedAt` == Base ObjectID). |
| `typeAndCreator` | not returned | Carried as FinderInfo (`Item.xattrsCarriedElsewhere`). |
| `userInfo` | not returned | Could expose dirty/package/slice state to action activation predicates. |
| `namespacePolicy`, decorations, `isShared`, owner names | not returned | n/a. |

### `item(for:request:completionHandler:)`

- **Given:** `identifier`; `request` (ignored: `isSystemRequest`, `isFileViewerRequest`, `requestingExecutable`, `domainVersion`)
- **Returned:** `Item` from `item.get`; `.trashContainer` → `noSuchItem`; errors via `mapError`
- **Could return, don't:** Request attribution (`requestingExecutable`) for the logs. No `Progress` cancellation handler (the header asks for `NSUserCancelledError` on cancel). The header says `noSuchItem` makes fileproviderd **delete the item from disk**: every path that returns `not-found` must mean "really gone".

### `enumerator(for:request:)` → `DirectoryEnumerator` / `WorkingSetEnumerator` / `EmptyEnumerator`

- **Given:** container ID; `request` (ignored)
- **Returned:** working set → `WorkingSetEnumerator`; trash → `EmptyEnumerator`; anything else → `DirectoryEnumerator` (no check that it's a directory)
- **Could return, don't:** Throw `noSuchItem` up front for an unknown or non-directory container. Today the error only surfaces later, from `enumerateItems`, as `invalid-request` → default → `.serverUnreachable`.

### `DirectoryEnumerator.enumerateItems(for:startingAt:)`

- **Given:** observer (`suggestedPageSize` used, clamped to 2000 default, 19,999 cap); `page` (8-byte offset; sort-order sentinels → 0)
- **Returned:** `didEnumerate` with ≤ pageSize items per call, `finishEnumerating(upTo:)` with an offset page; the list is cached per enumerator instance
- **Could return, don't:** Honour `initialPageSortedByDate`/`ByName` (we always sort by name). Pages are offsets into a cached list: safe within one instance, undefined if the instance is recreated mid-enumeration.

### `DirectoryEnumerator.enumerateChanges(for:from:)` / `currentSyncAnchor`

- **Given:** observer, anchor
- **Returned:** `finishEnumeratingChanges(upTo: sameAnchor, moreComing: false)`, always. **No `currentSyncAnchor`.**
- **Could return, don't:** `finishEnumeratingWithError(.syncAnchorExpired)` when we can't answer. The header calls change enumeration "really required … performance will be severely degraded" otherwise. Unknown whether fileproviderd calls this on a replicated domain (runbook §2 "Believed benign but unverified").

### `WorkingSetEnumerator.enumerateItems` (baseline)

- **Given:** observer, page
- **Returned:** nothing (`workingset.baseline` is empty since prompts/054), `finishEnumerating(upTo: nil)`
- **Could return, don't:** Per the header, the working set is "the entire dataset" when the extension doesn't track materialized dirs. An empty baseline is consistent only if fileproviderd never needs it to rebuild state (e.g. after `syncAnchorExpired` or a stream reset). Unproven.

### `WorkingSetEnumerator.enumerateChanges(for:from:)`

- **Given:** observer (`suggestedBatchSize` used); `from` anchor **ignored**
- **(drift 11-09)** `moreComing` now passes `changes.more` (135 re-report); Swift sends `batchSize` to Go. Session lives in KopiaWriter for r/w.
- **Returned:** Runs `rebaseToLatest`, then **drains** the in-memory sets: `didUpdate` (chunks), `didDeleteItems` (chunks), one `finishEnumeratingChanges(upTo: changeGen, moreComing: false)`. Then `signalEnumerator` for each touched container.
- **Could return, don't:** **The SDK says** (`NSFileProviderManager.h`, `signalEnumerator`): "When using NSFileProviderReplicatedExtension, only call this method with NSFileProviderWorkingSetContainerItemIdentifier. Other container identifiers are ignored." So the touched-container signals from 044 should be no-ops (check what made 044's live check pass). `.syncAnchorExpired` when `from` is unknown. `moreComing: true` between batches. A persisted change journal keyed by anchor (see E).

### `WorkingSetEnumerator.currentSyncAnchor`

- **Given:** —
- **Returned:** `changeGen` from store meta, or **`"0"` if the session can't open**
- **Could return, don't:** Never a fallback that goes backwards. Return nil, or fail.

### `fetchContents(for:version:request:)`

- **Given:** identifier; `requestedVersion` (**ignored**); `request` (ignored)
- **Returned:** URL (package dir from `package.materialize`, empty scratch file, delta read, or prefetch-cache clone); `Item` from an `item.get` taken **before** the read; `Progress` with byte counts
- **Could return, don't:** Fail with `.versionNoLongerAvailable` when the requested version is gone, or return the item that matches the bytes. No cancellation handler. Implement `NSFileProviderIncrementalContentFetching` (reuse existing content).

### `fetchPartialContents(for:version:request:minimalRange:aligningTo:options:)`

- **Given:** identifier; `version` (ignored); `minimalRange`; `alignment`; `options` (**`.strictVersioning` ignored**)
- **(drift 11-09)** size-0 → empty scratch file and `[0,0)` (136).
- **Returned:** URL (clone of the sparse cache or a delta read); `Item`; the **covering region** (may be larger than asked, prompts/018); flags `[]`
- **Could return, don't:** `.knownSparseRanges` when the region is `[0, EOF]`. Honour `.strictVersioning` (the header says fail with `NSFileProviderErrorVersionNoLongerAvailable`). Edge case: size-0 file → `length = 0`.

### `createItem(basedOn:fields:contents:options:request:)`

- **Given:** template: `filename`, `parentItemIdentifier`, `contentType`, `contentModificationDate`, `symlinkTargetPath`, `extendedAttributes`/`tagData`/`fileSystemFlags` (when in `fields`), `itemIdentifier` (system's replay ID, ignored), `itemVersion` (ignored); `fields` (only xattrs/tags/flags consulted); `contents` URL; `options` (**`.mayAlreadyExist` and `.deletionConflicted` ignored**)
- **Returned:** `Item` for the new record; `stillPendingFields = []`; `shouldFetchContent = false`
- **Could return, don't:** Fields we don't store (`creationDate`, `lastUsedDate`, `favoriteRank`, typeAndCreator) should go back in `stillPendingFields`. Otherwise the header says our value "will be propagated to the disk". Reimport matching under `.mayAlreadyExist`: today a reimport creates a second record or hits `already-exists` → `filenameCollision` → fileproviderd renames, the "(restored)" copies shape. `importDidFinish` is not implemented. `NSFileProviderErrorExcludedFromSync` is never used.

### `modifyItem(_:baseVersion:changedFields:contents:options:request:)`

- **Given:** item (filename, parent, contentType, contentModificationDate, xattrs/tags/flags); `baseVersion` (**ignored**); `changedFields` (contents, filename, parent, extendedAttributes, tagData, fileSystemFlags used); `contents` URL; `options` (**`.mayAlreadyExist`, `.failOnConflict` ignored**)
- **Returned:** `Item` after `item.modify`; `stillPendingFields = []`; `shouldFetchContent = false`
- **Could return, don't:** **`contentModificationDate` alone is not applied**: `args.modTime` is only set with `.contents`. `creationDate`, `lastUsedDate`, `favoriteRank` are not applied either, yet we return `[]` pending, so fileproviderd writes our old value back to disk. That is the 119 loop shape: a field we "accept" but answer differently. Returning those fields in `stillPendingFields` tells fileproviderd (macOS 12+) we don't support them. `baseVersion` conflict detection against rebase changes (Q8). `nil` item to delete. Cycle detection. `.mayAlreadyExist` merges.

### `deleteItem(identifier:baseVersion:options:request:)`

- **Given:** identifier; `baseVersion` (**ignored**); `options` (`.recursive` used)
- **Returned:** success, or an error via `mapError`. **(drift 11-09)** r/o → `.deletionRejected` (135); packages forced recursive.
- **Could return, don't:** **The header**: "If the deletion targets an item that is unknown from the extension … the extension should report a success." `opItemDelete` returns `op-failed` for an unknown item → default → `.serverUnreachable` (retry with backoff). Candidate bug. **The header**: on a recursive delete "the provider should take care of reporting the deletion of all the deleted items through the working set". `Store.Delete(recursive)` purges descendants without `markItemsRemoved`. `.deletionRejected` for a stale `baseVersion` or a read-only domain (today read-only → `noSuchItem`).

### `performAction` / `supportedServiceSources` (custom actions, `Info.plist`)

- **Given:** action ID, item IDs
- **Returned:** FetchNow (poll + signal working set), SnapshotNow (snapshot + signal), PutBack (XPC to sibling), EvictHierarchy (`evictItem` loop + prefetch evict); `[putBackService]`
- **Could return, don't:** n/a for consistency, except that each one ends in `signalEnumerator(.workingSet)` or `evictItem`, so it feeds E.

### Optional protocol surface we don't implement

`importDidFinish(completionHandler:)`, `materializedItemsDidChange`
(+ `NSFileProviderManager.enumeratorForMaterializedItems`),
`pendingItemsDidChange` (+ `enumeratorForPendingItems`),
`NSFileProviderIncrementalContentFetching`, `NSFileProviderThumbnailing`
(design Q9 follow-on), `NSFileProviderDomainState`,
`NSFileProviderUserInteractionSuppressing`. Info.plist does not set
`NSExtensionFileProviderAppliesChangesAtomically`, so fileproviderd assumes
our changes are visible mid-call.

The materialized and pending enumerators are the most useful of these here:
they are **fileproviderd's own view, readable from inside the extension**.
They are the in-process oracle the sub-prompts below lean on.

### Extension → fileproviderd calls

**(drift 11-09)** also `signalEnumerator(.workingSet)` from `reopenThroughWriter`, `writerLost`, `noteModeChanged`; `signalErrorResolved(.cannotSynchronize)` (135).
`signalEnumerator(.workingSet)` (Go `snapshot.started`/`completed` events,
15-min poll, FetchNow, SnapshotNow, PutBack receiver);
`signalEnumerator(<container>)` (touched containers, ignored per the SDK);
`evictItem`; `getUserVisibleURL`; app side `add`/`remove`/
`disconnect`/`reconnect`. Never used: `waitForStabilization`,
`waitForChanges(below:)`, `reimportItems(below:)`,
`requestModification(of:)`, `requestDownload`.

## Global invariants

The sub-prompts refer to these by number. "Quiescent" means after
`waitForStabilization` returns and the working-set feed has drained.

- **I1 One item, one answer.** For any ID, `item(for:)`, its entry in its
  parent's `enumerateItems`, the last `didUpdate` carrying it, and the item
  returned by the create/modify/fetch that last touched it agree on every
  property in the shared table above. Includes `contentType`, `itemVersion`,
  `capabilities`, `fileSystemFlags`, xattrs and `symlinkTargetPath`.
- **I2 Tree shape.** Every enumerated child of P has `parent == P`. Names are
  unique within a parent. No cycles. Every item reaches root. Package
  descendants never appear in any response (`design.md` §5.2).
- **I3 Identity.** IDs are never reused. An ID reported in `didDeleteItems`,
  or deleted through `deleteItem`, never comes back from `item(for:)` or an
  enumeration. `not-found` only ever means "really gone", because
  fileproviderd deletes the disk copy on `noSuchItem`.
- **I4 Versions.** `contentVersion` changes **iff** content bytes change. The
  known exception, `local:N` → ObjectID on commit, is either removed or
  justified. One `contentVersion` never maps to two byte sequences.
  `metadataVersion` changes whenever any returned metadata changes. Both are
  ≤ 128 bytes.
- **I5 Anchors.** Working-set anchors are ≤ 500 bytes, persisted and
  monotonic. `currentSyncAnchor` never returns an anchor older than one
  already passed to `finishEnumeratingChanges`. A change set is never lost
  between being marked and being received (drain-before-delivery, process
  recycle).
- **I6 Completion fidelity.** In a create/modify completion, every field in
  `fields` / `changedFields` that is **not** in `stillPendingFields` equals
  the template's value. Anything we can't store is listed as pending.
- **I7 Error semantics.** Each error matches the header's meaning for that
  method: unknown-item delete → success; non-recursive non-empty →
  `.directoryNotEmpty`; collision → `.filenameCollision`; transient →
  `.serverUnreachable`; permanent rejection → a permanent code, never
  `.serverUnreachable`. Errors are only in `NSFileProviderErrorDomain` or
  `NSCocoaErrorDomain`.
- **I8 Fetch fidelity.** The bytes at the returned URL match the returned
  item's `contentVersion` and `documentSize`. A partial range lies within
  `[0, size]`, covers `minimalRange`, and starts on the alignment.
- **I9 Three-way agreement at quiescence.** Store view == fileproviderd's view
  (`fileproviderctl dump`, materialized/pending enumerators, `lstat` on
  materialized dirs) == the next snapshot (`kopia ls`), modulo the documented
  limits in `design.md` Q5.

## Task

Do the sub-prompts in order. A, E and Z first: they cover the highest-risk
interactions and the shared tooling. Each sub-prompt can be handed to a
separate session as written. Each must:

1. Re-read this issue's Context references and the named SDK header section.
2. Turn its candidate findings into confirmed or refuted, with evidence
   (code path plus a failing test, or a live trace).
3. File one issue per confirmed bug. Link it here under Notes → "Findings".
4. Add the tests it proposes. Go-level first (`gokopiafp/session`, fast, no
   fileproviderd). Swift-level next (`app/KopiaExtensionTests`, fake
   observers). Live last (Z), only with the user's go-ahead.

### Sub-prompt A — `item(for:)` and the three item builders (I1, I3, I7)

Repo `/Users/rjkroege/tools/kopiabrowser`. Read `prompts/always.md`,
`design.md` (§4, §5.2), `runbook.md` (§2, §4), and this issue (120).
Goal: prove that `item(for:)` returns the same item that every other path
returns for the same ID.

1. Inventory every Go function that builds an `Item`: `itemFromRecord`,
   `itemFromRecordLive`, `itemFromDirEntry`, `neverIndexSentinelItemFor`,
   any put-back or package variants. Tabulate which fields each sets. Known
   gaps to confirm: `itemFromDirEntry` never sets `UnderGit`, so
   `contentType` diverges for files under `.git`. A dirty symlink with a
   Base gets no `SymlinkTarget`.
2. Write a Go test (`session/consistency_test.go`) that, for every child
   of every directory in the P0 fixture (`tools/mkrepo.sh`) plus a set of
   locally created, renamed, dirty, package and symlink items, compares
   `dir.enumerate`'s entry with `item.get` field by field. Run it on a
   **fresh** store, where children are registered through `itemFromDirEntry`
   on first listing, and again after a reopen, served from records. Both
   must match.
3. Swift side: in `KopiaExtensionTests`, map both through `Item` and
   compare every `NSFileProviderItem` property, including `contentType`,
   `itemVersion`, `capabilities`, `fileSystemFlags` and
   `extendedAttributes`.
4. Audit every `not-found` return in `opItemGet` and its callees. The SDK
   says `noSuchItem` from `item(for:)` makes fileproviderd delete the disk
   copy. List any case where `not-found` can be returned for an item that
   still exists (a tombstone at the old placement after a rename? a
   sentinel whose parent was renamed?).
5. `makeItem` reads `isReadOnly` from `try? session()` and defaults to
   `true`. Show whether a transient session-open failure can produce
   read-only capabilities for a r/w item. If so, propose passing the
   session in.

Acceptance: the field-by-field test passes on both paths, or it fails and
a bug issue is filed for each divergence.

### Sub-prompt B — directory enumeration (I1, I2)

Read always.md, `design.md` §6, `runbook.md` §4 (`enumeratedAt`), and
issue 120. Goal: prove `DirectoryEnumerator.enumerateItems` lists exactly
a directory's live children, once each, consistent with `item(for:)`.

1. Property test at Go level: random sequences of create / rename /
   reparent / delete / rebase applied to a directory, interleaved with
   `dir.enumerate`. After each step: names unique, every child's parent is
   the directory, no tombstone or package descendant listed, the sentinel
   present iff the directory is named `.git`.
2. Swift paging: a fake `NSFileProviderEnumerationObserver` drives
   `enumerateItems` page by page while the directory is mutated between
   pages. Decide and document the guarantee: the cached snapshot per
   enumerator instance means no duplicates or skips within an instance.
   Test it, and test what happens when the instance is recreated mid-way
   (fileproviderd may call `enumerator(for:)` again with a saved page).
3. Unknown or non-directory container: today the error is
   `invalid-request`/`not-found` → `mapError` → `.serverUnreachable` or
   `noSuchItem`. Decide the correct code per the header and test it.
4. Compare one live directory against `fileproviderctl enumerate <id>`
   under Z's rules.

### Sub-prompt C — `DirectoryEnumerator.enumerateChanges` / missing `currentSyncAnchor` (I5)

Read always.md, `runbook.md` §2 "Believed benign but unverified", the
`NSFileProviderEnumerating.h` docs for `enumerateChanges` and
`currentSyncAnchor`, and issue 120. Goal: settle whether fileproviderd ever
calls change enumeration on a non-working-set container of a replicated
domain, and what our no-op answer does when it does.

1. Grep the persisted extension log for `dir.enumerateChanges` (it logs at
   `.info`) across the longest window available. Any hit is direct
   evidence.
2. If there are hits: answering "no changes, same anchor" forever is a lie
   whenever a rebase changed that directory. Pick one: return
   `.syncAnchorExpired` (forces a re-list), or derive a real anchor from
   the directory's Base ObjectID plus a per-directory generation. Write the
   test first.
3. If there are none after a representative live session (Z), record
   "never called on macOS 26/27" here with the evidence, and add a log
   line at `.error` so a future call is noticed.

### Sub-prompt D — working-set baseline (I1, I9)

Read always.md, `design.md` Q3/P6, the header text on the working set and
`materializedItemsDidChange`, and issue 120. Goal: decide whether an empty
`enumerateItems` for the working set is correct.

1. When does fileproviderd call it? Initial domain add, after
   `syncAnchorExpired`, after a stream reset? Find it in the log (the
   `workingSet.enumerateItems` line).
2. If fileproviderd ever relies on it to rebuild its view, an empty answer
   tells it the working set is empty. Determine whether that is harmless
   (directories re-enumerate lazily) or a source of "item vanished" plus
   re-creation churn. Evidence: the `fileproviderctl dump` item counts
   before and after a forced re-enumeration of a `KopiaTest` domain.
3. Recommend: keep it empty (with the reason written in `design.md`), or
   seed it with the dirty and modified records (`ModifiedRecords`, O(delta)).

### Sub-prompt E — working-set change feed, anchors, signalling (I3, I5)

Read always.md, `design.md` Q3 and §5.2, `runbook.md` §2 (087 relaunch
cadence), the header text for `finishEnumeratingChanges`,
`suggestedBatchSize` and `signalEnumerator`, `gokopiafp/session/session.go`
(`markItems*` / `drain*`), `snapshots.go` (`workingSetChanges`), and
issue 120. Goal: prove that every change we mean to report reaches
fileproviderd exactly once, and that anchors behave.

Candidate findings to confirm or refute:

- **Lost on recycle.** `itemUpd` / `itemDel` / `containersTouched` live
  only in memory. RunningBoard recycles the appex every ~60–120 s under
  load (runbook §2). A `snapshot.completed` → `markItemsChanged` followed
  by a recycle before fileproviderd asks means the clean transition
  (badge clears, new contentVersion) and rebase deletions are never
  reported. Expected symptom: a stuck "waiting to upload" badge, or an
  externally deleted file still shown, until something else touches it.
- **Drain before delivery.** The sets are cleared when read, before
  `finishEnumeratingChanges`. If the observer call fails or the process
  dies mid-call, the changes are gone.
- **`from` ignored.** fileproviderd resumes "from the latest known sync
  anchor" after a reboot (header). We can't replay from an older anchor and
  don't say so (`.syncAnchorExpired`).
- **Anchor fallback.** `currentSyncAnchor` returns `"0"` if the session
  won't open. That is backwards.
- **Batching.** Many `didUpdate` calls then one finish with
  `moreComing: false`. The header suggests one finish per batch with
  `moreComing: true`, and says "the system enforces a maximum of 100 times
  the suggested size". Check whether that cap is per call or per
  finish-batch (prompts/078 only proved it per call).
- **Container signals are ignored.** The SDK says "only call this method
  with NSFileProviderWorkingSetContainerItemIdentifier. Other container
  identifiers are ignored." Find out what actually made 044's live check
  pass (the added items' own `didUpdate`?). Delete the dead signalling or
  document why it stays.
- **Recursive delete not reported.** `Store.Delete(recursive)` purges
  descendants without `markItemsRemoved`. The header asks recursive
  deletes to be reported through the working set.

Proposed design to evaluate: a **persisted change journal** in
`store.bbolt` (bucket `changes`: gen → {updated IDs, removed IDs}),
appended in the same drain batch as the store mutation. `enumerateChanges(from: g)`
replays `(g, current]`, trims below the oldest anchor fileproviderd could
still hold, and returns `.syncAnchorExpired` for anything older than the
trim point. This makes I5 provable by construction.

Tests: a Go model test that kills the session at random points between
mark, drain and deliver (close without flush, reopen the store) and
asserts the union of delivered changes equals the union of marked
changes. A Swift test with a fake change observer that fails
mid-delivery.

### Sub-prompt F — `fetchContents` (I8, I4)

Read always.md, `design.md` §6 and §5.2 (packages), `runbook.md` §2
(per-request overhead) and §3 (prefetch), the header for `fetchContents`,
and issue 120. Goal: prove the bytes we hand back match the item and
version we hand back.

1. `requestedVersion` is ignored, and the returned item comes from an
   `item.get` taken before the read. Construct the race: a dirty file
   edited (`UpdateContent`) between `item.get` and `session.read`, or a
   commit that flips `local:N` to the ObjectID mid-fetch. Assert what is
   returned. Fix: re-read the item after the bytes, or read both under one
   generation check.
2. Package path (`package.materialize`): the returned item's version is
   `pkg:<gen>`. Check that the materialized tree is the one at that
   generation.
3. Decide whether to return `.versionNoLongerAvailable` when
   `requestedVersion` names a content version we no longer hold.
4. Version churn: measure (log `fetchContents` per item ID around a
   commit) whether every commit of an edited, materialized file triggers a
   re-fetch because `local:N` → ObjectID changed the contentVersion with
   identical bytes. If it does, propose a content-hash version for dirty
   files, or keep the pre-commit version when the ObjectID's bytes equal
   the delta.

### Sub-prompt G — `fetchPartialContents` (I8)

Read always.md, `design.md` Q6, `prompts/018-prefetch-cache.md` (if
present), the header for `NSFileProviderPartialContentFetching`,
`NSFileProviderMaterializationFlags` and
`NSFileProviderFetchContentsOptions`, and issue 120. Goal: prove every
returned range is legal and truthful.

1. Property test over (size, location, length, alignment), including size
   0, a range at EOF, and a range past EOF. The returned range must cover
   the requested one, lie within `[0, size]`, start aligned, and the file
   at the URL must hold the right bytes over the whole reported range.
   Today a size-0 file gives `length = 0`. Check `content.ensure` accepts
   it (`fetchContents` special-cases this, `fetchPartialContents` does not).
2. `.strictVersioning` is ignored. Write the test for "version changed
   between request and read" and decide the behaviour.
3. Return `.knownSparseRanges` when the region is `[0, EOF]`, so
   fileproviderd stops asking. Verify on macOS ≥ 13.3 with the stats log
   (`tools/statsview.sh … fetches`).

### Sub-prompt H — `createItem` (I6, I7, I3)

Read always.md, `design.md` §5.2, §7 and Q5 "Limits", `runbook.md` §2
(error mapping), the header for `createItemBasedOnTemplate` (the
`stillPendingFields` / `shouldFetchContent` / `.mayAlreadyExist` /
`.deletionConflicted` paragraphs), and issue 120. Goal: prove the created
item we return is either the template, or a deliberate difference that
fileproviderd is told about.

1. Table every template field against what is stored and what is
   returned. For each field in `fields` that we can't store
   (`creationDate`, `lastUsedDate`, `favoriteRank`, typeAndCreator, group
   and other mode bits, `.hidden`), decide between `stillPendingFields`
   (the header: we don't support it) and returning the template value
   untouched. Write a Swift test asserting I6 for each field.
2. `.mayAlreadyExist` (reimport after lost sync state, directory merge):
   today we create a fresh record, or collide with `already-exists` →
   `.filenameCollision` → fileproviderd renames. Design matching: same
   parent and name, and a content hash or size+mtime match against a
   clean record → return that record's ID. Implement `importDidFinish` if
   it helps.
3. `.deletionConflicted`: the template ID is the ID fileproviderd deleted.
   Decide whether to revive that ID or mint a new one, and test it.
4. Packages (074) and symlinks (085): a regression table of
   template → type decision → stored → returned.

### Sub-prompt I — `modifyItem` (I6, I7, I3)

Read always.md, `design.md` §5.2, §7, Q5 "Limits" and Q8, `runbook.md` §2,
prompts/119 (the mtime loop), the header for `modifyItem` (conflict
resolution, `stillPendingFields`, cycles, `.failOnConflict`), and
issue 120. Goal: prove that for every `changedFields` combination the
returned item either matches the request, or lists the difference as
pending.

1. **`contentModificationDate` alone** (`touch -m`, `SetFile -m`): Swift
   only forwards `modTime` with `.contents`. Confirm what is stored and
   returned. If the old mtime is returned with `[]` pending, the header
   says fileproviderd writes the old mtime back to disk. Check for a loop
   like 119's (`modifyItem fields=128` repeating). Same for
   `creationDate`, `lastUsedDate`, `favoriteRank`.
2. `fileSystemFlags` (117): `chmod 755` stores `0700` and returns
   owner-rwx. The returned flags match the request's owner bits, so this
   is consistent. Pin it with a test.
3. `baseVersion` is ignored. Write the conflict test: a rebase changed the
   file's content (C), then a local modify arrives with baseVersion A. LWW
   (Q8) says ours wins. Decide whether to return our content (consistent),
   and whether `.failOnConflict` must be honoured.
4. Rename or reparent into a cycle created by a concurrent rebase move
   (the header says the provider must break it). Write the Go test.
5. `args.packageType = item.contentType?.identifier` is set on **every**
   contents change, files included. Check the Go side ignores it for
   `f`.
6. Read-only domain: `read-only` → `noSuchItem`. Per the header, that
   makes fileproviderd delete the disk copy and possibly re-create it.
   Decide the right code (`.cannotSynchronize`? `.notAuthenticated`? a
   Cocoa write-permission error?) and test it.

### Sub-prompt J — `deleteItem` (I3, I7)

Read always.md, `design.md` §5.2, `runbook.md` §2 (the 2026-08-11
recursive-delete incident), the header for `deleteItem` ("Error cases"),
`gokopiafp/session/ops.go` `opItemDelete`, and issue 120. Goal: prove
every delete answer matches the header.

1. **Unknown item**: the header says report success. `opItemDelete`
   returns `op-failed` → `.serverUnreachable` (back off and retry forever).
   Confirm with a Go test, then fix by mapping an "unknown item" sentinel
   error to success.
2. **Recursive**: purged descendants must be reported through the working
   set (header). Today they aren't. Decide whether fileproviderd needs it
   (it initiated the delete) and test.
3. `baseVersion` is ignored. A delete based on a version older than a
   rebase-introduced change silently drops the remote change. Decide
   between `.deletionRejected` (the header's prescribed answer) and LWW.
4. Read-only domain → `noSuchItem` today. The header's answer is
   `.deletionRejected` (fileproviderd re-creates the item).

### Sub-prompt K — custom actions and extension-initiated calls (I5, I9)

Read always.md, `runbook.md` §3 (EvictHierarchy, eviction safety), and
issue 120. Goal: check that each action leaves fileproviderd and the store
agreeing. SnapshotNow → items go clean → reported (depends on E). FetchNow
→ rebase → reported (E). EvictHierarchy → only clean files evicted,
prefetch evicted too. PutBack → graft → sibling signals its working set.
One Swift or Go test per action asserting the store-side half. The
fileproviderd half is checked in Z.

### Sub-prompt L — lifecycle: `init` / `invalidate` / relaunch (I5)

Read always.md, `runbook.md` §0 (no `kill`, graceful reload), §2 (087,
cold-start lines), and issue 120. Goal: list the state that does not
survive a process recycle or `invalidate()`, and what fileproviderd
believes across it. Known: the change-feed sets (E), the
`DirectoryEnumerator` page caches (B), the poll timer, and `uploading`.
For each, prove the next answer after a cold start agrees with the last
answer before it: same item, same version, anchor not behind. Go test:
close and reopen the session between two `item.get`/`workingset.anchor`
calls and diff.

### Sub-prompt Z — `debugexercise` known-state audit (I9; live)

Read always.md, `design.md` §5 Q5 "Limits", `runbook.md` §0, §2 ("System
FileProvider machinery", "Hard links"), §4 and §9, prompts/113/116/117
(their live checklists are the model), the `kopiabrowser-deployment`
skill, and issue 120. **Only run with the user's go-ahead for that
session.** Everything written lands in the production `/a` lineage.

Idea: create known state deliberately on the `debugexercise` mount, then
check fileproviderd's view and the store against an expected-state table
written **before** acting.

1. **Scenario script** (`tools/fp120-scenario.sh`, plain shell like 116's
   checklist), confined to one fresh subdirectory
   `M=~/Library/CloudStorage/KopiaBrowser-debugexercise; T=$M/fp120-<date>`.
   Steps, each followed by `sleep` / `waitForStabilization`:

   - create: an empty file, a small file, a ~20 MB file, a dir, a nested
     dir, a symlink, a `.nib`-style package (113's `Gap113.nib` recipe);
   - metadata: a Finder tag, a syncable xattr, `chmod 755`, `touch -m`
     only, `SetFile -d` (creation date);
   - structure: rename, reparent across dirs, swap two names via a temp,
     delete a file, `rm -r` a dir;
   - content: overwrite, append, edit while a SnapshotNow upload runs;
   - eviction: Remove Download on a clean file, then a read;
   - known-lossy controls (expected to differ, documented in `design.md`
     Q5): a hard link to a clean file (116), `chgrp` (117).

   Write the expected final state as a table (path, type, size, owner
   bits, xattrs, tag, symlink target, materialized?) into the issue first.

2. **Store view.** The live store is held under bbolt's file lock, by
   KopiaWriter (for r/w, r/o and pinned domains whenever the writer is
   reachable). [[122-kvdump-against-live-store-empirical-check]] measured
   it on 2026-11-09: `kvdump` waits 3 s, exits 1 with `timeout` and
   doesn't disturb the domain. To read it, clone it with `cp -c`
   (clonefile, atomic) and open the clone. `design.md` §5
   and `runbook.md` §4 now say this. A bolt read-only open needs
   `Options.Timeout` or it hangs. Preferred: a new read-only FFI op
   (`debug.subtree`, item JSON for a subtree via `ChildrenOf`) reached
   through a new custom action **"Audit Subtree"** (Info.plist, TRUEPREDICATE).
   It writes `$CONTAINER/logs/audit-<ts>.json` from inside the extension,
   with the same `Item` mapping fileproviderd gets (`makeItem`).
3. **fileproviderd's view**, from three sources:
   - (a) the same "Audit Subtree" action iterates
     `NSFileProviderManager.enumeratorForMaterializedItems` and
     `enumeratorForPendingItems` with its own observer and writes them into
     the report. Pending must be empty at quiescence. Any
     `uploadingError`/`downloadingError` there is a finding;
   - (b) `fileproviderctl dump` filtered to this domain: item rows,
     `errors:`, `stream reset:`, `reconciliation (N entries)`. Names are
     obfuscated, so use `fileproviderctl obfuscate <name>` (116);
   - (c) `lstat` over `$T` **only** (never `find` under
     `~/Library/CloudStorage`). Don't descend dataless dirs: check
     `SF_DATALESS` with `stat -f %Xf` first, the posture of
     `cmd/linkaudit`. Plus `fileproviderctl check -a "$T" -v -P` (FPCK,
     used in 116).
   - (d) optional, read-only: fileproviderd's own db, on a `cp` of
     `~/Library/Application Support/FileProvider/<uuid>/database/db`
     (+ `-wal`, `-shm`). Its `FP_snapshot` table is keyed by our store
     IDs, with real filenames (`id`, `parent_id`, `filename`,
     `metadata_kind`, `metadata_is_dataless`; root is
     `NSFileProviderRootContainerItemIdentifier`). Verified on the VM
     2026-11-08 (045's restart notes). Proving which `<uuid>` is our
     domain is unsolved; compare root children before trusting it.
4. **Repository view**: after a SnapshotNow, `/usr/local/bin/kopia ls -l`
   of the slice path in the newest `/a` manifest (read-only; the Keychain
   connection rules in `runbook.md` §8.1 apply to the CLI's own config).
5. **Diff tool** (`gokopiafp/cmd/fpaudit`): joins expected ↔ store ↔
   fileproviderd ↔ snapshot by path and item ID. Prints per field
   `agree` / `known-limit (Q5 …)` / `MISMATCH`. Every MISMATCH is a
   finding for the relevant sub-prompt.
6. Repeat on a `KopiaTest` domain (`/tmp` fixture repo, `runbook.md` §3)
   for anything destructive, high-volume, or needing a domain reset. Never
   do those on `debugexercise`.

Cleanup: leave `fp120-<date>` for the user to remove from `/a`'s
snapshots, as 116/117 did. List the manifest IDs created.

### Sub-prompt M — model-based harness (optional, after A–L)

Read issue 120 and sub-prompts A–L's tests. Goal: one generator-driven
test that runs random sequences of the operations fileproviderd can issue
(create / modify (each field subset) / delete (±recursive) / fetch /
partial fetch / enumerate / enumerateChanges) plus external events
(rebase from a second writer, snapshot commit, session close/reopen)
against `gokopiafp/session`. A tiny reference model (map ID → expected
item) is the oracle, and I1–I8 are checked after every step. Shrink
failures to minimal traces. Optionally drive it from Swift through the
real `Extension` with fake observers.

Stretch: `NSFileProviderDomain.testingModes = .interactive`
(`NSFileProviderDomain.h`, `NSFileProviderTesting.h`) lets a harness list
and run fileproviderd's own scheduled operations one at a time
(`listAvailableTestingOperations` / `runTestingOperations`). It needs the
`com.apple.developer.fileprovider.testing-mode` entitlement, and "the system
does not support removing this mode from a domain on which it has been
enabled". Throwaway `KopiaTest`-style domains only. Check first that the
entitlement is available to this team (L3UL39T9CD).

## Acceptance criteria

- The payload inventory above is re-checked against the code at the time
  of pickup and corrected where it has drifted.
- Every "candidate" in the inventory and sub-prompts is marked
  **confirmed** (with a linked bug issue) or **refuted** (with the test or
  trace that refutes it), under Notes → "Findings".
- Go tests exist for I1–I4, I6–I8 at the session level (sub-prompts A, B, E,
  F, G, H, I, J, L), and they run in `make test` without fileproviderd.
- Swift tests cover the `Item` mapping half of I1 and the completion
  fidelity of I6 (`make test-swift`).
- A decision is recorded for each of: the persisted change journal (E), the
  `local:N` → ObjectID version transition (F), `stillPendingFields` for
  unsupported fields (H/I), and `.mayAlreadyExist` matching (H).
- If the user approves the live part: one Z run on `debugexercise`, with
  the expected-state table, the fpaudit output, and every MISMATCH
  explained or filed.
- `design.md` (§4 versions/anchors, Q5 limits) and `runbook.md` (new
  tools: Audit Subtree action, `fpaudit`) are updated in the same change as
  any code that lands.

## Notes

- **Constraints for whoever picks this up.**
  - Documentation and Go/Swift unit tests need nothing live.
  - Live work (Z, and the live steps of B, C, D, F, I) follows the
    `kopiabrowser-deployment` skill. Check `ps aux | grep kopiabrowser`
    before any build. Never `kill` the Provider. Never rebuild under a live
    domain without a graceful disconnect (`runbook.md` §0).
  - Never `find` under `~/Library/CloudStorage`.
  - Never write to the production kopia repo except through the mount the
    user approved. Use `/usr/local/bin/kopia` read-only for inspection.
  - Use `/usr/bin/log`, not `log` (shadowed in the shell).
  - The host is macOS 27 (guest VM 26.6.2). Re-verify any older
    fileproviderd finding live before relying on it.
- **The candidates below are tracked for fixing in
  [[121-fileproviderd-contract-violations-found-reading-120]]**, which owns
  the fixes; this issue owns the general proofs.
- **"Candidate" means read from code on 2026-11-03, not observed.** The
  ones worth checking first, by expected impact:

  1. deleteItem of an unknown item → `.serverUnreachable`, where the header
     says success (J). A retry-forever shape like the 2026-08-11 storm.
  2. In-memory change feed lost on RunningBoard recycle (E). A stuck
     badge, or stale external deletes.
  3. `touch -m` alone not stored but answered with `[]` pending (I). A
     possible 119-style loop.
  4. `contentVersion` changes on every commit with identical bytes (F). A
     possible re-download churn, and the 116 split trigger.
  5. `signalEnumerator(<container>)` ignored per the SDK (E). Dead code,
     or 044 working by accident.
  6. `UnderGit` / `contentType` divergence between enumerate and
     `item(for:)` (A).
  7. Read-only mutations mapped to `noSuchItem` (I/J). fileproviderd
     deletes the disk copy.
- **Relation to `actionaudit`** (`runbook.md` §9; 109 makes it unusable on
  release builds). `actionaudit` checks log ↔ repository. This issue checks
  extension ↔ fileproviderd, and fpaudit (Z) adds store ↔ fileproviderd ↔
  repository. Fixing E's change journal also gives `actionaudit` a durable
  record to join on, instead of log lines that a crash can lose (077's
  leading hypothesis).

### Findings

_(one line per confirmed or refuted candidate, with a link to its issue or test)_

- 121 item 6 / candidate 4 (contentVersion churn on commit): **fixed** by
  050 (`d3c8685c`, `commit_refetch_test.go`). Limits: only bytes this
  session uploaded, only while the Base ObjectID is unchanged.
- 121 item 7 (dirty symlink with Base, no target): **refuted**. Unreachable
  state: only `UpdateContent` dirties a Based record and it rejects non-files
  (`store.go`:1452). Code reading 2026-11-09.
- 121 item 9 / candidate 7 (r/o mutations → `noSuchItem`): **fixed** by 135.
- Candidate 3 (`touch -m` not stored, `[]` pending): **confirmed** live as
  [[143-touch-t-mtime-reverted-on-mount]]; fix owned by
  [[148-fp120-mutation-answers-create-modify-delete]].
- [[144-sync-anchor-expired-tight-loop]]: **confirmed**, relevant to C/E.
- `FP_snapshot` dir-version staleness and `.DS_Store` missing `FS_snapshot`
  row (145 fpstate): open, owned by [[149-fp120-fetch-fidelity]] /
  [[147-fp120-working-set-feed-anchors-lifecycle]].
- **146 merged (af4d6d03), sub-prompt A:**
  - 121 item 8 (UnderGit): **confirmed and fixed** (0ac66f0a,
    `TestConsistencyRecordStatesEnumerateMatchesItemGet`).
  - 121 item 12 (`makeItem` r/o fallback): **confirmed and fixed**
    (5bb70a4e, `testMakeItemKeepsTheSessionsModeWhenTheSessionCannotReopen`,
    red then green on the VM).
  - I1 holds for all three builders (`session/consistency_test.go`; Swift
    `testEnumeratedItemsMatchItemForOnFreshAndReopenedStore`).
  - Item 7: refuted and pinned (`TestDirtySymlinkWithBaseIsUnreachable`).
  - Not-found audit: a closing session answers `not-found`, filed as
    [[152-item-get-on-closing-session-answers-not-found]]. The sentinel
    answers for any parent (decision D1, open).
  - Symlink target read failure answers with no target (decision D2, open).
- **148 merged (37ce0af4), sub-prompts H/I/J:**
  - 121 item 1 / candidate 1 (unknown-item delete): **confirmed and fixed**
    (04588f89, `store.ErrUnknownItem` → success "duplicate";
    `TestDeleteUnknownItemReportsSuccess`, Swift
    `testDeleteUnknownItemReportsSuccess`).
  - 121 item 10 (recursive delete): **confirmed and fixed**. The header
    requires it. `Store.DeletePurged` → `markItemsRemoved`
    (`TestRecursiveDeleteReportsPurgedDescendants`).
  - I6 field table in 148. Known I6 breaks: a date-only modify (143);
    no-read-bit files and directories always come back rwx; `chmod 000`
    keeps the old mode; `.hidden` and `.pathExtensionHidden` dropped;
    `creationDate`, `lastUsedDate`, `favoriteRank` and `typeAndCreator`
    unstored. chmod (117) and packageType-on-file pinned.
  - New bugs: [[153-store-rename-accepts-cycle-and-bad-parent]],
    [[154-create-mayalreadyexist-without-contents-retries-forever]].
  - Decisions open: stillPendingFields (store mtime on its own per 143;
    no partial pending set, because the header says it re-calls modify),
    `.mayAlreadyExist` matching, `.deletionConflicted` (new ID),
    baseVersion (LWW for modify; maybe `.deletionRejected` for stale
    deletes).
- **150 merged (0f7b298f), sub-prompts B/C/D/K:**
  - B3: **confirmed and fixed** (10af524a). `dir.enumerate` of a document,
    package or package-inner directory lists nothing; before, a file was
    invalid-request → `.serverUnreachable`, and a package listed its
    descendants (I2).
  - B1 property test `TestDirEnumerateProperty` found a data-loss bug:
    [[155-rebase-forgets-uncommitted-moves]]. Rename has no cycle guard;
    added to [[153-store-rename-accepts-cycle-and-bad-parent]].
  - B2: within one enumerator instance there are no skips or duplicates;
    a recreated instance resuming from an offset can skip or repeat one
    child (pinned; decision: page by last name).
  - C: no `dir.enumerateChanges` call in the persisted host log (weak
    evidence: `.info` survives less than a day), so it now logs at `.error`.
    Decision: keep "no changes".
  - D: no `workingSet.enumerateItems` evidence. Decision: keep the baseline
    empty pending D step 2 on the VM.
  - K: all four actions consistent store-side (`session/actions_test.go`).
  - Decision, low: the trash enumerator vs the header's
    `NSFeatureUnsupportedError`.
- **147 merged (335a6a01), sub-prompts E/L:**
  - 121 item 3 (anchor fallback "0"): **confirmed and fixed**. The anchor is
    flushed before it is returned (`TestWorkingSetAnchorIsDurableBeforeItIsReturned`,
    red 3/3 before); Swift answers the highest anchor handed out, else nil.
  - 121 item 4 / candidate 5 (container signals): **confirmed dead and
    removed**. 044 passed because of the working-set feed (`+3 -0`
    didUpdates). `TestRebaseFeedCarriesAChangedChildOfEveryChangedContainer`.
  - Loss windows confirmed, one test each (`feed_loss_test.go`): W1
    `repo.close` (writer SIGTERM, invalidate), W1b close-time flush not
    reported, W2 drain-before-finish, W3 r/o appex crash, W4 adopted session
    never signalled. The capsresync cursor has the W2 shape.
    → [[156-invalidate-closes-writer-session]].
  - L: `item.get`/anchor identical across adopt, writer restart, r/o
    invalidate and r/o crash (except W1b).
  - Guest: `suggestedBatchSize` = 200; vm-e2e accept passes without
    container signals.
  - Decisions open: batching (≤ suggestedBatchSize per reply with
    `moreComing`, after a 20k-file cap experiment); change journal, staged
    (stage 1 persists pending sets on close and has open/adopt carry
    `pendingChanges`; stage 2 is a gen-keyed journal, with a full paged
    re-report instead of `.syncAnchorExpired`).
- **149 merged, sub-prompts F/G:**
  - F1 (item-before-bytes race): **confirmed and fixed**. Three shapes:
    an edit before the read, an edit between chunks, a rebase before
    `content.ensure`. `Extension.fetchConsistently` re-reads the item after
    the bytes and retries up to 3 times. Swift tests were red (9 failures),
    then green on the VM.
  - F2: a package fetch during a modify returned a partial tree under the
    old generation; **fixed** (`Session.muPackage`). A rebase keeps
    `pkg:<gen>`: [[157-package-rebase-keeps-pkg-generation]].
  - F4: after 050, only local dirs and symlinks change `local:0` → ObjectID
    across a commit (minor, never fetched).
  - G1: **two bugs fixed**. Prefetch growth claimed unread bytes (zeros
    handed to fileproviderd); requests past EOF failed and cached regions
    came back misaligned. `content.ensure` now aligns, clamps and trims
    (`session/partialrange.go`).
  - Live: no `fetchPartialContents` in 14 days of host log, 9
    `fetchContents`.
  - Decisions open: no `.versionNoLongerAvailable` in fetchContents (the
    item now matches); honour `.strictVersioning`; `.knownSparseRanges`
    for `[0, size)`; `dir-version` info-only except for packages.
- **151 merged, Z tooling:** `fpcheck` (the shared join used by fpstate
  and fpaudit), `debug.subtree`, the Audit Subtree action and the
  `--audit-subtree`/`--snapshot-now` hooks, `cmd/fpaudit`,
  `tools/fp120-scenario.sh`, `tools/fp120-expected.tsv`.
  - **Guest KopiaTest dry run** (`fp120-dry1`, macOS 27.2): 316 agree,
    7 known-limit (116, 117, 112, 113, 143, 145 ×2, as documented),
    7 MISMATCH from three causes:
    - name swap through a temp name deadlocks:
      [[158-name-swap-via-temp-deadlocks-renames]];
    - tags stored in the tagData archive encoding:
      [[159-tagdata-stored-in-archive-encoding]];
    - a syncable xattr (`kMDItemWhereFroms`) set after create produced no
      `modifyItem` (proposal: widen the Q5 limit; design.md unchanged,
      awaiting the user).
  - Everything else agreed on every leg. `dump`: no stream reset, 0
    errors.
  - **Host debugexercise run (2026-11-10, user's go-ahead, Release
    2f7df14a):** `fp120-20261110-170923`, output in
    `build/fp120/fp120-20261110-170923/`. fpaudit: **316 agree, 7
    known-limit, 7 MISMATCH**, the same as the guest dry run and with the
    same causes: swapA/swapB size, pending and error (158; i54 throttled
    with `filenameCollision`, -1001), tagged.txt tag (159), xattr.txt
    `kMDItemWhereFroms` (the Q5 proposal). fpstate whole-domain check:
    store/FP/FS/disk all 0, apart from 3 `dir-version` (info). `dump`:
    stream reset no, errors 0. FPCK found only the guest's kinds:
    `different_creation_date` ×14 (across both fp120 folders),
    symlink `different_document_size` ×2, hard link ×2, throttled i54.
    `evict.txt` was not yet dataless right after `evictUbiquitousItem`
    (asynchronous, as on the guest).
    - The first attempt, `fp120-20261110-170810`, stopped after its first
      Snapshot Now: the Release app writes no hook result file, and the
      script's fallback to the app log needed `--info`. That's fixed in
      `tools/fp120-scenario.sh`. The partial folder is left in place.
    - Snapshots this run created in `rjkroege@adaskin:/a`, for the user to
      clean up along with both `debugexercise/fp120-*` folders:
      `faacc5af36b63e17a67064de029bb093`, `1d5f723bc7eb8627f12f9ecd1ac3114d`,
      `bb6a50d72bf85c3f7cce007030cb1edb`, `af746d6b842920f856fa5f460a06733c`
      (a debounced commit), `1dbf85afdba117d1247ded07e2624348`.
- **§10 gate on the merged branch (2e0fa74b build, 2026-11-09):**
  `make test` PASS; vm-deploy and vm-health healthy; `vm-test-swift
  ARGS=--fixture` PASS (ext 190 tests with 1 skipped and 0 failures, app 91
  with 0 failures); `vm-package-roundtrip` PASS; `vm-e2e` PASS (accept,
  write-accept); `vm-fixture` run. `vm-ui-smoke` PASS on 2026-11-10 (rerun
  once the guest screen was unlocked), followed by `vm-fixture`.
  **Pending:** `actionaudit` for the write-path changes.
- Candidate 2 (change feed lost on appex recycle): **mostly fixed for r/w**
  by the writer move; residual cases in the drift check, owned by 147.

## Update 2026-11-12

- Status → done. Acceptance met: inventory drift-checked (11-09); every
  candidate confirmed+filed or refuted (Findings, 121); the four required
  decisions recorded in 164 (journal → 162; `local:N` → decision 13 no;
  `stillPendingFields` → 5; `.mayAlreadyExist` → 6); Z run on
  debugexercise done 2026-11-10 with every MISMATCH filed (158, 159,
  xattr → decision 22), all fixed; final fp120 on the guest 0 MISMATCH;
  the "Pending: actionaudit" above was done in 164 step 0.
- Remaining work, tracked: 152, 154 (review, live check); 162 (review,
  host day, then the journal decision); 144 (open,
  `.syncAnchorExpired` loop); 167, 168 (backlog).
- Not done, not filed: sub-prompt M (optional; property tests in
  `enumerate_property_test.go` cover part of it); a host fp120 rerun on
  the fixed build. Known I6 break "no-read file reported readable" is in
  148's table but not in design.md Q5.
- The user's `/a` cleanup (164 decision 26) is unverified here.
