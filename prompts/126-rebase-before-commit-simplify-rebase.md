---
id: 126
title: "A commit against a stale mutable top drops another client's snapshot from the kTLD's latest tree: rebase onto the latest before committing, and simplify Rebase around kopia's write-once trees"
status: backlog
priority: high
type: design
created: 2026-11-06
updated: 2026-11-13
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
