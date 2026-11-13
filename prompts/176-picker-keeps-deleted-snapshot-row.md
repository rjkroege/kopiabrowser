---
id: 176
title: "The picker keeps a deleted pinned snapshot's row, switch on"
status: backlog
priority: low
type: bug
created: 2026-11-13
updated: 2026-11-13
tags: [ui, picker, backing-gone, pinned]
related: [075, 142]
---

Split from 142 part 1 (2026-11-13), left for later as UI polish.

After `snapshot delete` of a pinned domain's manifest, the picker's
Unavailable section is right, but the expanded source row still lists the
deleted snapshot with its switch on. The snapshot rows are cached per
source and not rebuilt from the re-list. Wanted: the re-list that feeds
`BackingCheck` also replaces the source's snapshot rows, so a deleted
snapshot's row disappears (its mounted domain shows only in Unavailable).

Done when: a DomainModel/picker test, and on the guest: delete a pinned
manifest with `make vm-kopia`, re-list, see the row gone and the domain
under Unavailable.
