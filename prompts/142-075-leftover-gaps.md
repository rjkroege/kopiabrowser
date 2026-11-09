---
id: 142
title: "075 leftovers: the picker keeps a deleted snapshot's row, a deleted subpath isn't detected as gone, and a source can't be mounted twice"
status: backlog
priority: low
type: bug
created: 2026-11-09
updated: 2026-11-09
tags: [ui, picker, backing-gone, subpath, pinned]
related: [075, 091, 054, 097]
---

## Context

075 (merged ae55d1de, closed 2026-11-09) detects domains whose kopia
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
