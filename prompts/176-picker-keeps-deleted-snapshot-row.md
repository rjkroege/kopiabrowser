---
id: 176
title: "The picker keeps a deleted pinned snapshot's row, switch on"
status: done
priority: low
type: bug
created: 2026-11-13
updated: 2026-11-16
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

## Done 2026-11-16

**Fix.** `SnapshotPickerView.loadSources` (the re-list on appear and on every app activation) now re-lists both the pinned domains' sources and every source whose snapshot rows are cached. `BackingCheck.refreshedSnapshotRows` then replaces each cached row list of a re-listed source, newest first. Attached rows (`source\0subpath[\0ro]`) are included. A source whose re-list failed keeps its rows. Test: `testRelistReplacesCachedSnapshotRows`.

**Guest (macOS 27.2, branch build 07547217).**
1. Pinned the oldest fixture snapshot `ee651b00…` as `Pin176` (`--add-domain … --manifest`).
2. The picker, expanded by searching "testrepo" via System Events, showed three snapshot rows, `ee651b00…` switched on.
3. Ran `vkopia snapshot delete ee651b00… --delete`, activated Finder, then KopiaBrowser.
4. After the re-list, only `47ac…` and `eb16…` were listed, and `Pin176` showed only under Unavailable ("Snapshot deleted from the repository").

The guest's domains were reset afterwards (`attach.sh --reset`).

**Gate (fix-176):**
- `make test` PASS;
- vm-test-swift: app 100 tests, 0 failures; ext 224, 1 skipped, 0 failures;
- vm-ui-smoke, vm-package-roundtrip and vm-e2e PASS;
- vm-fixture.

Merged to main, not pushed.
