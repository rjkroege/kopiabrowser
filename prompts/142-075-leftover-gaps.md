---
id: 142
title: "075 leftovers: the picker keeps a deleted snapshot's row, a deleted subpath isn't detected as gone, and a source can't be mounted twice"
status: done
priority: low
type: bug
created: 2026-11-09
updated: 2026-11-13
tags: [ui, picker, backing-gone, subpath, pinned]
related: [075, 091, 054, 097]
---

## Context

075 (merged 3d0429b4, closed 2026-11-09) detects domains whose kopia
content is gone and shows them in the picker's Unavailable section
(`app/KopiaBrowser/BackingCheck.swift`, `CodeBackingGone` in
`gokopiafp/session/session.go`). Its "Remaining" list and VM check
(prompts/075, "Implementation" and "Live check in the VM", 2026-11-05) left
three gaps open. Each is independent; they can be split if one grows.

## 1. The picker keeps a deleted snapshot's row (075 Remaining 3, case B)

After `snapshot delete` of a pinned domain's manifest, the Unavailable
section is right, but the expanded source row still lists the deleted
snapshot with its switch on. The snapshot rows are cached per source and
not rebuilt from the re-list. Wanted: the re-list that feeds
`BackingCheck` also replaces the source's snapshot rows, so a deleted
snapshot's row disappears (its mounted domain shows only in Unavailable).

## 2. A subpath deleted in the latest snapshot isn't classified as gone (075 Remaining 4)

A subpath domain (091) whose subpath no longer exists in the source's
latest snapshot: `rebaseToLatest` fails in `gokopiafp.DescendVia`
(`gokopiafp/subpath.go`), logs "rebase to latest failed" on every
working-set feed, and the domain is never reported as backing-gone, so the
UI shows nothing. Wanted: a missing subpath maps to the backing-gone state
(a "subpath removed from the source" reason), the same way a missing
source does, and the session stops retrying the rebase. Decide what a
r/w subpath domain with pending local edits does then (commit blocked, as
075's E2).

## 3. A second mount of one source is refused (075 finding, case B setup)

`DomainModel.addDomain` runs `canMountSubpath` (091) whenever the source
already has a domain, and that rejects every pair except two
non-overlapping subpaths. So two pinned snapshots of one source, or a
pinned snapshot plus the live mount, can't both be mounted. The 091 rule
(one shared lineage per source, no overlapping writable slices) is about
writable live domains; a pinned domain (054) is read-only and never
commits. Wanted: pinned domains are exempt from the overlap check (against
each other and against the live domain); live slices keep the 091 rule.
Check that the domain IDs and CloudStorage folder names of two pins of one
source don't collide.

## Done when

- Each of the three has a unit test (DomainModelTests / BackingCheck /
  session) and is checked on the guest (runbook §10), e.g. with the
  KopiaTest fixture: delete a pinned manifest and re-list (1); commit a
  snapshot without the subpath with `make vm-kopia` (2); mount two
  snapshots of `KopiaTest`'s source (3).
- The full merge gate passes on the branch's build (runbook §10).

Not in scope: 075's Remaining 5 (the "failed listing marks nothing" path,
covered by classifier tests) and 6 (097 reusing `BackingCheck`).

## Update 2026-11-13: parts 2 and 3 done; part 1 moved to 176

**Part 2, a subpath deleted from the latest snapshot.** `DescendVia` returns
`gokopiafp.ErrPathNotFound` for a missing segment. `rebaseToLatest` maps it
to `ErrSubpathGone`: it records the manifest in the store's
`subpathMissingIn`, reports `source.missing` with what "subpath" once, and
returns without descending that manifest again, so the feed neither logs
nor retries per call. A newer manifest is checked afresh. Commits are held
(`createSnapshotChecked` returns `ErrSubpathGone`; `snapshot.create` answers
`backing-gone`) rather than recreating a directory another client deleted.
When a snapshot has the slice again the state clears (`source.restored`)
and a commit is scheduled for the held edits. Swift: the extension keeps
`Shared.subpathMissingDomainIDs`; the picker's Unavailable section shows
`BackingProblem.subpathRemoved` ("Folder removed from the source's latest
snapshot"; Remove runs the Loss Check for a r/w one).

**Part 3, two mounts of one source.** The overlap rule already exempted
pinned and r/o domains (125, 1186942d; `testCanMountTwoPinnedOfOneSource`).
The live check found what still blocked it: fileproviderd refuses a domain
whose display name is already in use, and the picker names a pin by its
snapshot's time to the minute. `addDomain` now suffixes a taken name
(`name-2`, `name-3`; a hyphen because CloudStorage folder names drop
spaces) and logs add failures (before: status text only).

**Tests.** Go: `TestSubpathDeletedFromSourceIsBackingGone` (it fails
without the restore-time commit), `TestOtherSubpathDeletedLeavesSliceHealthy`.
Swift: `testSubpathRemoved`, `testAddTwoPinsWithTheSameNameRegistersBoth`,
`testUniqueDisplayName`.

**Guest (R124 slices on gofakes3).**
- Part 2: `meta/` moved out of the source and snapshotted. The meta slice
  logged "subpath "meta" is not in source …'s latest manifest", its ID went
  into `subpathMissing`, and the other three slices were unaffected. A
  write into the meta mount was held ("commit held … 1 unsaved items stay
  local"; no new snapshot). `meta/` put back and snapshotted: "backing
  restored: subpath "meta" …", `subpathMissing` emptied, and 30 s later the
  held `held142b.txt` was committed into `meta/` of the latest snapshot.
- Part 3: three pins of one source beside its four r/w slices, two of them
  named the same. Before the fix the second same-name add failed silently;
  after it, `KopiaBrowser-Pin142` and `KopiaBrowser-Pin142-2` both mount and
  each serves its own snapshot.

Gate (§10) on fix-142 (586557f9): make test; vm-build, deploy, health;
vm-test-swift: ext 221 and app 94, 0 failures; vm-e2e;
vm-package-roundtrip; vm-fixture; vm-ui-smoke. All pass. Not deployed to
the host. Closed 2026-11-13.
