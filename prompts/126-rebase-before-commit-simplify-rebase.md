---
id: 126
title: "A commit against a stale mutable top drops another client's snapshot from the kTLD's latest tree: rebase onto the latest before committing, and simplify Rebase around kopia's write-once trees"
status: in-progress
priority: high
type: design
created: 2026-11-06
updated: 2026-12-07
tags: [rebase, commit, multi-client, lineage, kopia-immutability, conflict]
---

Terms as in design.md §0 (repo, kTLD, snapshot, mutable top, commit,
subdomain).

## Goal

When another repo client (another Mac, or the kopia CLI) commits a kTLD
between our last rebase and our commit, our commit must keep that
client's changes in the kTLD's latest snapshot, not just in history.
Then simplify `gokopiafp.Rebase` so the poll-time rebase and the
commit-time merge are the same operation.

## Context

Split out of [[124-subpath-slice-concurrent-commit-lost-update]] (its
old Tasks 4 and 5) on 2026-11-06: the user ruled multi-client commits a
rebase problem and out of scope for 124.

**The scenario (the user's, 2026-11-05):**
1. Client 1 commits the kTLD, moving its latest snapshot from s1 to s2.
2. Client 2 holds a r/w mutable top based on s1, with edits.
3. Client 2 commits s2′ built from s1 + its edits. Nothing asks the repo
   whether the latest has moved past s1 in a way that changes what s2′
   should contain.
4. The latest is now s2′, which doesn't contain client 1's changes.
   They survive only in s2, until retention expires it.

**Today this is deliberate, not a bug in the code:** design.md Q8 chose
last-writer-wins for v1.
- `session/debounce.go` `doSnapshot` calls `detectConflict` (latest
  moved past our base?), commits against our own base anyway, then emits
  `conflict.detected` (`debounce.go:326`, also `snapshots.go:314`).
  `TestConcurrentWriterConflict` pins that behaviour.
- The poll-time rebase (`session.rebaseToLatest` → `gokopiafp.Rebase`,
  `rebase.go`) moves clean records onto the new latest and keeps dirty
  ones. It runs on the working-set refresh, not right before a commit,
  so a commit can still start from a stale base.

**Is this 034?** No. [[034-rebase-resurrects-deleted-item-after-upload-commit]]
was one client: after its own upload, its read handle still saw the
previous latest, and the next rebase re-registered an item the upload
had just deleted. Fixed 2026-09-13 (status done). The scenario above is
two clients and comes from Q8's LWW choice. Both involve a stale view of
"latest", which is why they look alike.

**Same race inside one Mac:** 124's subpath splice already reads the
kTLD's current latest right before saving, so a subpath commit is a
narrow rebase-before-commit of the kTLD tree. Its gap (two Provider
processes both read the same latest) is 124's. 124 closes it on one Mac
with one writer process; this issue covers writers on other machines,
where no lock or process on this Mac can help.

**The write-once property to use (user idea, 2026-11-06):** every kopia
snapshot and every directory and file object is immutable and
content-addressed. That gives three trees for any commit:
- **B**: the base our mutable top was built on (`baseManifest`);
- **T**: the kTLD's current latest (theirs);
- **O**: ours, B plus the store's dirty records (the upload overlay).

A three-way merge over those trees walks only directories whose ObjectIDs
differ. If T's directory equals B's, take O's. If O has no dirty record
under it, take T's. Recurse only where both changed. Unchanged subtrees
are pruned by one ObjectID compare, so the merge costs the size of the
changes, not the size of the tree. This is the same pruning `Rebase`
already relies on (design.md Q3).

What it could simplify (all to be checked against the code, not
assumed):
- Poll-time rebase becomes the merge with no dirty records in the
  question's subtrees. Commit-time rebase is the same merge followed by an
  upload.
- 047's lineage tombstones and the descent check (`lineageChecker`,
  `rebase.go:67`) exist to tell "deleted downstream" from "a stale
  writer never saw the delete". With B available, a name present in B
  and missing from T was deleted by them; missing from O, deleted by
  us. Check whether that removes the need for some of it.
- 124's `buildSpliceRoot` becomes the merge where O changed only the
  subpath subtree.

kopia has no compare-and-swap on manifests, so a merged commit can
still be overtaken while it uploads. The commit has to re-check the
latest after saving and merge again if it moved (bounded). This converges
rather than prevents; there's no lock across machines.

## Task

1. **Inventory.** List every behaviour `Rebase` and the commit path
   guarantee today and the test that pins each: 034, 044, 047, 069, 091,
   092, 075 E2, `TestConcurrentWriterConflict`. The merge must keep all of
   them or say which one it deliberately changes.
2. **Design the merge** and write it up here before coding:
   - File-level conflict policy when B, T and O all differ. The options
     are: keep ours (today's LWW, but the latest keeps every non-conflicting
     change of theirs); keep both as a conflict copy; or ask the user.
     **Decide with the user.**
   - Deletes against edits (they deleted, we edited, and the reverse).
   - The re-check-after-save loop and its bound.
3. **Reproduce first.** A test with two independent repo handles on the
   P0 fixture as two clients (`openTestRepo` twice). Client 1 commits,
   then client 2 commits with edits based on the older snapshot. Assert
   the latest contains both. It should fail today.
4. Implement rebase-before-commit with the merge, then move the poll-time
   rebase onto the same merge. Retire whatever the inventory shows is now
   redundant, in a separate commit.
5. Check the full-kTLD r/w subdomain against a subpath subdomain of the
   same kTLD on another Mac (124's old Task 5). 091 forbids that pair on
   one Mac only.
6. Update design.md Q3 and Q8 (LWW replaced), and the runbook.

## Acceptance criteria

- The Task 3 test failed before the change and passes after, under
  `go test -race`.
- The 034/044/047/069/091/092 tests pass, or each deliberate change to
  what they assert is recorded here.
- `cmd/actionaudit` clean on a live run in the VM (runbook §9, §10).
- design.md Q3 and Q8 rewritten.

## Notes

- Live checks go in the VM ([[123-vm-test-tooling]]), never against the
  production repo. Two clients can be the VM's Provider plus the kopia CLI
  on the guest, or two VMs.
- [[127-slow-storage-test-server]] widens the window between "read
  latest" and "save" so a live run can catch an overtaken commit.

## Update 2026-11-13

- Reviewed (user): stays backlog, high. No second writer today, but other tools and platforms writing the same sources are planned, so the multi-client case will come. Resume later.

## Update 2026-12-06: it happened live, with declutter as the second writer

The second writer the 2026-11-13 review expected already exists:
kopiadeclutter's `declutter domain build --publish` writes synthetic
kTLDs such as `declutter@synthetic:/all-music`. Robert mounts that kTLD
r/w (Apple Music's library lives in its `music/`), so declutter and the
writer both commit it. On 2026-12-06 the writer's commit dropped
declutter's snapshot from the latest tree, exactly as in Context's
scenario.

**Timeline** (manifests of `declutter@synthetic:/all-music`, from
`kopia manifest list --filter=type:snapshot --filter=path:/all-music`):

| time (EST) | manifest | root | written by | parent tag |
|---|---|---|---|---|
| 11:08:30 | `90ae559d…` | `k57659973…` | writer | `23652bd4…` |
| 13:07:04 | `e979836b…` | `k89971797…` | declutter (new layout) | none |
| 14:38:28 | `845ca586…` | `ka527c0d…` | writer | `90ae559d…` |
| 14:42:41 | `b7fccba1…` | `k89971797…` | declutter (republished by hand) | none |

- The mounted top's base was `90ae559d` (old layout: `music/`,
  `music-imported/`, `new/`).
- declutter published a new layout at 13:07: `imported/`,
  `new-complete/`, `new-incomplete/`, `new-replaceable/`,
  `replaced-complete/` and `replaced-incomplete/`, each split by letter.
- No rebase ran on the mount between 13:07 and 14:38. Its log shows no
  `[rebase]` line that day.
- At 14:38 the writer committed `90ae559d` plus its edits. The latest
  went back to the old layout, and the mount kept showing it.
- Robert unmounted at about 14:38, and the commit landed then.
  `writer-stderr.log` was last written on Nov 29, so the commit's
  trigger isn't recorded.

**The only edit was a directory mtime.** `kopia diff k57659973…
ka527c0d…` reports one change: `./music-imported` mtime 04:26:52 →
14:37:57. No file was added, removed or modified. Something touching a
folder in the mount was enough to roll the whole 266.8 GB tree back.

**Why the existing pieces didn't stop it:**
- **The rebase only runs on polls.** `rebaseToLatest` runs only from
  `workingSetChangesFrom` (`session/snapshots.go:505`), when
  fileproviderd asks for changes. A quiet mount, or one being unmounted,
  never asks.
- **The commit doesn't re-read the latest.** `CreateSnapshotHolding`
  (`createsnapshot.go`) builds from `baseManifest` for a whole-kTLD
  domain. Only the subpath branch re-reads `LatestSnapshot`
  (124/091/092).
- **The conflict signal changes nothing.** `doSnapshot`'s
  `detectConflict` (`debounce.go:328`) at most emits
  `conflict.detected` after LWW has already happened (Q8).
- **The lineage check can't see declutter's snapshots.** declutter
  doesn't set `kb.parent`, so its manifests end the chain the 047
  descent check (`lineageChecker`) walks. This doesn't matter for the
  overwrite, but it does matter for the merge's tombstone handling.
  Either the merge stops depending on lineage (Context's B/T/O idea), or
  declutter tags its parent. That fix would go in kopiadeclutter.

**The edit-free case is the cheap one to fix first.** A commit whose
dirty records hold no content changes (mtimes only, or nothing that
differs from T) could rebase and drop them, or skip the commit, when the
latest has moved. That needs no conflict policy, and it would have
prevented this. The general three-way merge (Task 2) is still needed for
real edits on both sides.

**Recovered** by republishing from declutter (root `k89971797…` again,
manifest `b7fccba1`). Nothing was lost: the writer's only change was the
mtime, and declutter copies `music/` from the latest snapshot.

**Until this is fixed (kopiadeclutter runbook):** unmount a r/w mount
of a synthetic kTLD before publishing to it, and mount it again after.
Don't touch a mount that was open across a publish.

**Priority:** this is no longer only planned. A second writer runs
whenever Robert publishes all-music while it is mounted.


## Design 2026-12-07

### Decisions (user, 2026-12-07)

1. **Both sides changed a file's content:** keep ours, and emit
   `conflict.detected` for that item. The latest keeps every other change
   of theirs.
2. **They deleted a folder, we changed something inside it:** bring back
   only what we changed, and the folders on the path to it. Nothing else
   of the deleted folder comes back.
3. **We deleted a folder (not yet committed), they changed something
   inside it:** bring back only what they changed, and the folders on the
   path to it. Symmetric with 2. For a single file: they changed it, we
   deleted it, their file comes back.
4. **A folder's mtime alone never makes a commit.** `item.modify` with only
   `.contentModificationDate` on a plain folder (not a package) is answered
   without storing it. A folder's date doesn't matter.

### Inventory (Task 1)

What `Rebase` and the commit path guarantee today, and what pins each:

| Guarantee | Pinned by | After this change |
|---|---|---|
| 034: a rebase never moves onto a latest older than our own base | `TestRebaseToLatestDoesNotResurrectAcrossStaleReadHandle` | kept: the commit-time rebase uses the same newer-than-base check |
| 043: the newer-than-base check uses `baseManifestTime`, not the base's ID still being listed | `TestRebaseToLatestProceedsWhenBaseManifestIDIsNoLongerListed` | kept |
| 044: a rebase's changes reach the working-set feed | `TestWorkingSetCarriesRebaseChanges`, `TestRebaseFeedCarriesAChangedChildOfEveryChangedContainer` | kept, and also for the commit-time rebase |
| 047: a confirmed delete isn't resurrected by a stale second writer (lineage check) | `TestRebaseTombstoneNotResurrected`, `TestRebaseDoesNotResurrectTombstoneAcrossStaleManifestEvenAfterOwnCommit`, `TestRebaseAllowsLegitimateRecreationProvenByLineage`, `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` | kept in stage 1; revisited in stage 3 |
| 047: one actor slot serializes commit, poll and rebase | `TestConcurrentManualSnapshotRacesDebounceFire` | kept: the commit-time rebase runs inside the commit, under the slot |
| 069: put-back grafts count as modified | `TestPutBack*` | kept |
| 091/092/183: subpath slices share one lineage; a sibling's commit isn't a conflict; no nesting | `TestSubpath*`, `TestSubpathSlicesShareOneLineage` | kept: a subpath store rebases onto its slice of the latest |
| 124: commits of one kTLD in one process are sequential | `TestSubpathConcurrentCommitsKeepBothEdits` | kept |
| 155: uncommitted moves are kept | `TestRebaseKeeps*`, `TestRebaseMovedDirectoryTakesUpstreamEdits` | kept |
| 075 E2: commits blocked when the source's content is gone | `TestCollectedSourceBlocksCommits` and the rest of `backing_test.go` | kept |
| 181: held items stay at their committed version | `session/hold_test.go` | kept: held items are dirty records, which the rebase keeps |
| Q8: a commit against a moved latest is last-writer-wins over the whole tree, then `conflict.detected` | `TestConcurrentWriterConflict` | **changed on purpose**: per-item merge; see below |
| A folder another client deleted, with our edit inside, comes back whole | `TestRebasePreservesDirtyDescendantWhenCleanAncestorVanishes`, `TestRebaseKeepsMoveIntoUpstreamDeletedDir` | **changed on purpose** (decision 2): only the edited items and their folders come back |

### Stage 1: rebase before commit

All in `CreateSnapshotHolding`, under the per-kTLD commit lock and after
both handles are refreshed, so every commit path (debounce, explicit
`snapshot.create`, the commit at close) gets it:

1. Read the source's latest. If it's newer than our base (the 034/043
   check), run `Rebase` onto it: onto the latest's root, or for a subpath
   store onto the slice at the subpath. The result goes back to the
   session in `SnapshotResult.Rebase`; the session reports it to the
   working-set feed and emits per-item `conflict.detected`, as the poll
   does. A `rebase` stats event records the base transition for
   actionaudit.
2. If nothing is modified after the rebase, don't upload:
   `SnapshotResult.Committed` is false and its manifest is the latest.
   (Held items alone never reach here; `doSnapshot` stops earlier.)
3. Otherwise build the overlay on the new base and commit as today. The
   result is T plus our edits.

`detectConflict` and its whole-tree "last-writer-wins" event go away:
conflicts now come per item from the rebase.

Rules added to `rebaseDir` (the B/T/O view: B is a record's `Base`, T the
latest's entry, O the record):

- **Metadata-only edits give way.** A record whose only change is local
  metadata (`MetaModified`, not `Dirty`, not moved, has a Base) takes T's
  entry when T changed it, dropping the local metadata, and is forgotten
  when T deleted it. Metadata-only records no longer protect a deleted
  folder.
- **Decision 2.** When T deleted a folder that holds substantive local
  edits (content, created, moved in), the folders on the path to each edit
  become local folders (no Base, metadata kept), clean registered children
  that aren't on such a path are forgotten, and tombstones under them are
  dropped. The overlay of a folder without a Base lists only its store
  children, so nothing else of the deleted folder is uploaded.
- **Decision 3.** When we have a pending (not yet committed) delete of a
  name and T's entry there differs from the deleted record's Base: for a
  file, the tombstone is cleared and T's file is registered. For a folder,
  diff B's folder against T's: the tombstone is cleared, the folder comes
  back as a local folder, and each file T added or changed is registered
  under local folders on its path. A pending delete whose entry T didn't
  change stays deleted and is no longer flagged as a conflict.
- **Decision 4** is in `session/ops.go` (`item.modify`), not the rebase.

What stage 1 doesn't close: a commit overtaken during its own upload. kopia
has no compare-and-swap, so another client can save between our read of the
latest and our save. Stage 1 detects it (after saving, list the source; a
manifest that isn't ours with a start time after our read) and logs and
emits `commit.overtaken`. The window shrinks from hours (until the next
poll) to one upload.

Tests (written first, `-race`):
- `TestCommitKeepsOtherClientsSnapshot` (gokopiafp, two repo handles on the
  P0 fixture as two clients): client 1 adds a file and deletes a folder;
  client 2, based on the older snapshot, edits another file's content and
  only the metadata of the deleted folder, then commits. The latest has
  client 1's file, the folder stays deleted, client 2's edit is there.
- `TestCommitMetadataOnlyAfterLatestMovedSavesNothing`: the all-music
  shape. No new manifest; the base moves to the latest.
- Decision 2 and 3 cases in `rebase_fake_test.go`.
- `TestModifyFolderDateAloneIsNotStored` (session).
- `TestConcurrentWriterConflict` rewritten for the per-item merge.

### Stage 2: merging a commit another client overtook

Stage 1 rebases right before the upload, but kopia has no compare-and-swap
on manifests: another client can save between our read of the latest (L)
and our save (M). Their manifest X then has an earlier start time than M,
so M is the latest and X's changes are missing from it. Stage 1 only
reports that (`commit.overtaken`). Stage 2 merges it.

**Detection.** After saving M, list the source. The overtakers are the
manifests that started after L, other than ours.

**The merge, `merge3(B, T, O)`** (`gokopiafp/merge3.go`): a three-way merge
of kopia directory entries, no store. B = L's root, T = the overtaker's
root, O = our root. It reads only folders whose ObjectIDs differ, so it
costs the size of the changes. Per name, with b, t, o the entries (any may
be absent) and "same" meaning the same encoded DirEntry:

1. o same as b (or both absent): take t. Covers their delete.
2. t same as b: take o. Covers our delete.
3. t same as o: take o.
4. o absent (we deleted), t changed: decision 3. Both folders: only what t
   added or changed against b (content changes, recursively), or nothing if
   that's empty; otherwise t.
5. t absent (they deleted), o changed: decision 2, the mirror of 4. A
   metadata-only change of ours (same ObjectID as b) gives way: deleted.
6. Both present and changed:
   - ours is metadata-only (o's ObjectID is b's): take t;
   - theirs is metadata-only: take o;
   - both folders: recurse, with b if b is a folder, else none;
   - otherwise (content both sides, or the kind changed): keep o
     (decision 1), and record a conflict.

An entry taken whole is served from its DirEntry (`entryForBase`: the
uploader reuses the object by ID, no reads). A merged folder is a
`mergedDir` (like `splicedDir`) listing its merged children; its own
metadata is ours where we have it, else theirs.

**Saving.** The merged root is uploaded as one more manifest, tagged
`kb.parent` = M, with the retention policy applied as for any commit.
The store then rebases from M onto it (`Rebase`): clean records follow
their changes, records edited during the upload stay modified. With
several overtakers, each is merged in start-time order onto the
running result, all against the same B. Then the source is listed again;
at most 3 rounds. If it is still overtaken after that, `commit.overtaken`
is emitted as in stage 1. That converges in practice and never loses
data: every manifest stays in history.

**Limits.** Every difference between L and an overtaker counts as theirs,
and is taken wherever we didn't change the same item. A client that
writes a whole tree from an older base (the kopia CLI, declutter) means
that tree, so this is the intended reading, and it is the same rule the
stage 1 rebase applies. An overtaker is a manifest that wasn't visible
when we read L and started after it, so only a manifest really saved
during our upload qualifies; across Macs with skewed clocks a manifest
can be ordered wrongly, as with the 043 check.

**Tests.**
- `merge3` unit tests on the in-memory reader, one per rule.
- `TestOvertakenCommitIsMerged` (two real clients): client 2's commit is
  overtaken by client 1 during its upload (the test saves client 1's
  commit from the upload hook, bypassing the per-kTLD lock as another Mac
  would). The latest has both clients' changes, and client 2's store is
  based on it.

### Stage 3: simplify `Rebase` (later)

Move the poll-time rebase onto the same rules, then decide what of 047's
lineage tombstones is still needed when B is always known. This also ends
the dependence on `kb.parent`, which declutter doesn't set.

## Update 2026-12-07: stages 1 and 2 implemented (branch fix-126)

Commits on `fix-126` (worktree `~/tools/kopiabrowser-126`), not merged:
`60adb95a` stage 1, `46da5427` stage 2, plus the design, the live check
script and actionaudit commits around them.

**Stage 1.** `rebaseBeforeCommit` (`gokopiafp/commitrebase.go`) runs
`Rebase` under the per-kTLD commit lock right before the upload, when the
source's latest is newer than the store's base; a commit left with
nothing modified saves no manifest (`Committed: false`). The rebase rules
carry decisions 1-4 (`store/merge126.go`: `MetadataOnly`, `Substantive`,
`Detach`, `ReviveTombstoneDetached`; `rebase.go`: `keepOnlyEdits`,
`pendingDeleteMeetsUpstream`, `bringBackChanged`). The whole-tree LWW
`detectConflict` is gone; conflicts are per item. A folder's date alone is
logged as `modTime ignored for folder` and not stored.

**Stage 2.** `merge3` (`gokopiafp/merge3.go`) and `mergeOvertakers`
(`commitrebase.go`) as designed above; `CreateSnapshotHolding` saves
through `saveRoot`, shared with the merge. Merge conflicts are emitted as
`conflict.detected` with `path`. `buildSpliceRoot` was not changed: it
still serves 124's same-Mac case and is covered by the lock.

**Tests.** New: `commit126_test.go` (4, two real clients),
`rebase126_fake_test.go`, `merge3_test.go` (rules, metadata-only, and
`TestOvertakenCommitIsMerged`, which fails with merging off: the latest
then lacks the other client's changes). Changed on purpose:
`TestConcurrentWriterConflict`, `TestConflictDetectedOnExternalAdvance`
(now `TestExternalAdvanceWithoutOverlapIsNotConflict`),
`TestSubpathSiblingCommitIsNotConflict`, the fixtures' external clients
(`restoreTop`), and the 143 test (folder dates).

**Gate (on the branch's build, guest revision ff1915b1):** `make test`
(all Go packages) pass; `go test -race` of gokopiafp, store and session pass on stage 2;
`vm-test-swift ARGS=--fixture`, `vm-ui-smoke`, `vm-package-roundtrip`,
`vm-e2e` (accept, write-accept) pass; `vm-merge126` (two-writer,
folder-date) pass, with actionaudit clean on the two-writer run. The
writer log shows `[snapshot] rebased before commit` onto the CLI's
manifest.

**actionaudit.** Its rebase check compared the logged updated+added+removed
with the diff's leaf count, but `Rebase` also reports each registered
folder whose ObjectID changed, so any rebase with a nested change was a
MISMATCH (on main too). It now accepts a sum up to the leaf count plus the
changed ancestor folders.

**Not verified live:** an overtaken commit. On the guest the fixture
uploads in well under a second, so the CLI can't be timed into the
window; `TestOvertakenCommitIsMerged` covers it with two real repository
handles. Stage 3 (moving the poll rebase onto these rules, 047's lineage
tombstones) is not started.

## Update 2026-12-07: stage 3 (branch fix-126-s3)

Stages 1-2 merged to main as `dc92295a` (not pushed).

**The poll rebase already uses the same rules.** Stage 1 put decisions 1-4
into `Rebase`, which both the poll (`session.rebaseToLatest`) and the
commit (`RebaseOntoLatest`, newly exported) call. `merge3` is the same
rules over kopia trees, for the overtaken commit only, where no store
holds O. Nothing else to move.

**047's lineage tombstones are gone** (`dfea98ed`). `CommitSnapshot`
drops a tombstone once a commit captures it, instead of tagging it with
the manifest; `rebaseDir` no longer walks `kb.parent` (the
`lineageChecker` is deleted). Why that is safe now:
- A KopiaBrowser writer on another Mac (this build) rebases onto our
  delete before it commits, so its tree never brings the name back. 046's
  `TestSecondWriterResurrectsDeleteCommittedByFirstWriter` and the
  delete-ordering fuzz pass through that; the session tests' fake
  repository now rebases before commit like the real one.
- A manifest older than our base is never rebased onto (034/043).
- The parent's Base is refreshed at commit (047 Part A), so the deleted
  name doesn't come back from it.

What changes: a name we deleted and committed comes back when a later
manifest has it. That is another client's add, also when the client is a
whole-tree writer from an older base (the kopia CLI, declutter, a
pre-126 KopiaBrowser), which already reverted our edits the same way; the
lineage check only protected deletes, and only against writers that set
`kb.parent`, which declutter and the CLI don't, so for them it hid their
re-adds behind a conflict. `kb.parent` is still written (informational).
A captured tombstone left by an older build is cleared if the name
reappears.

Not done: `buildSpliceRoot` (124) still splices instead of using
`merge3`; it is covered by the per-source lock. Task 5 (whole-source
mount here, subpath mount on another Mac) needs a second guest.

**Tests.** `TestCommittedDeleteLeavesNoTombstone`,
`TestRebaseClearsLegacyCapturedTombstone` replace the two lineage tests;
the store's rename-tombstone test asserts the tombstone is dropped.
Live: `make vm-merge126` gained `readd` (delete a file in the mount,
commit; the CLI commits the source directory, which still has it; the
file is back after a poll, no conflict, actionaudit clean). Before stage
3 that file would stay hidden as a conflict (predicted from the code, not
run on the old build).

**Gate (guest revision dfea98ed, stage 3):** all Go packages pass;
`-race` of gokopiafp, store and session pass; `vm-test-swift
ARGS=--fixture`, `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e`,
`vm-merge126` (two-writer, folder-date, readd; actionaudit clean) pass.

## Update 2026-12-07: merged and deployed to the host

Stage 3 merged into main as `b4f63936` (not pushed). Host Release
`b4f63936` (build 3766) built with nothing mounted: notarization
Accepted and stapled, `spctl` accepts the app; the DMG step failed on the
known ambiguous Developer ID (harmless). ArchiveIntermediates records
unregistered (0 for KopiaBrowser), pluginkit points at `dist/export`. The
user remounts.

**To watch on the host:** the writer log's `[snapshot] rebased before
commit` and `overtaken by ... merged as` lines when declutter or the CLI
commits a mounted source, and any `conflict.detected` with a `path`.
