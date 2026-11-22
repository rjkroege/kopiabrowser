---
id: 173
title: "Re-check 072 (r/w mount commits with no edits) and 068 (Put Back UI) now that r/w sessions run in KopiaWriter"
status: done
priority: high
type: test
created: 2026-11-12
updated: 2026-11-22
tags: [writer, verify, putback, rw-mount]
related: [072, 068, 124, 088]
---

## Goal

Know whether 072 and 068 still describe current behaviour.

## Context

Both predate 124 (r/w sessions moved into KopiaWriter) and 088. The
2026-11-12 triage found no code change in either but couldn't tell:
- 072: whether mounting a source r/w still dirties the store and commits a
  snapshot with no user edits.
- 068: whether the Put Back UI (`PutBackView.swift`, `PutBackXPC`) still
  works with the writer holding the r/w store.

## Task

On the guest (KopiaTest):
1. 072: mount a source r/w with no edits; wait past the debounce; check
   `kopia snapshot list` for a new snapshot and the store's dirty count.
2. 068: Put Back a file and a folder from a pinned domain into the r/w one;
   check it lands and is committed.
3. Update 072 and 068 with the result (close 072 if no commit happens).

## Update 2026-11-12

- User reports Put Back is currently not working correctly (experiment on the host, 2026-11-12; symptoms not yet recorded). Part 2 is now a bug to diagnose and fix, not a re-check. 068 (UI polish) is blocked on it. Priority raised to high.
- Symptom (user, 2026-11-12): Put Back grafted the selected file, but at an unexpected location in the destination. Suspects: the pathing choice (063's Share-Extension flow grafts at the destination root; same-source Put Back recreates the original path via `tipDirForPath`), or a wrong parent resolved through the writer. Need the expected vs actual path and the writer log lines for the accept.

## Update 2026-11-16

**Part 1 (072): no commit from a mount alone.** On the guest, a fresh r/w KopiaTest mount (through KopiaWriter) was browsed and read for 7 min, past the debounce maximum. No snapshot was made and the store had 0 dirty items. Details are in 072.

**Part 2 (Put Back): likely cause found in the code (not reproduced live).**
- Every mount on the host is a slice of `rjkroege@adaskin:/a` (091). A "Restore from…" pin (`addRestoreDomain`) mounts the whole source, with no subpath.
- `opPutBackResolve` answers the item's parent relative to the source domain's root, e.g. `lifestages/x/y`.
- `PutBackView.runPutBack` passed that `dirPath` unchanged to `history.putback.accept` on the destination slice. `tipDirForPath` resolves it from the slice's root, so it re-creates `lifestages/x/y` inside the slice.
- The item lands at `/a/lifestages/lifestages/x/y`: "grafted, but at an unexpected location".

Fix (branch fix-173-putback-slice, ee7ab6e0): `PutBackPath.destinationDirPath` moves the path from the source root to the destination root when both domains are of the same kopia source:
- the full path is the source's subpath + `dirPath`;
- the destination's subpath is stripped;
- a path outside the destination slice is refused with a message saying where the item was;
- domains of different sources keep the path unchanged, as before.

Tests are in `PutBackViewTests`. File-rooted Put Back (061) already computes its path from the destination's mount, so it is unchanged.

Still to do: the user confirms that the misplaced item was under `<slice>/<slice>/…`. A live Put Back after the fix needs the UI (NSOpenPanel), so it is the user's check after the next host redeploy.

**Gate (fix-173-putback-slice):**
- `make test` PASS;
- vm-test-swift: app 99 tests, 0 failures (the 4 new PutBackPath tests pass); ext 224, 1 skipped, 0 failures;
- vm-ui-smoke, vm-package-roundtrip and vm-e2e PASS;
- vm-fixture.

The first Swift run failed to build because `PutBackViewTests` lacked `import KopiaExtension`. Fixed. Merged to main, not pushed.

173 stays open until two things happen: the user confirms the symptom (an item under `<slice>/<slice>/…`), and a live Put Back on the redeployed host lands in the right folder.

## Closed 2026-11-22

The user closed 173. Host Release 2b98a186 (build 3677). Live Put Back at 10:39:03: Finder's Put Back action moved `juggler.pdf` from the pinned snapshot `declutter@synthetic:/all-pdfs` (at `1996/08/06/juggler.pdf`) into the debugexercise slice of `/a`. It landed at `debugexercise/juggler.pdf`, not under `debugexercise/debugexercise/`. It was committed to `/a` at 10:39:38 (file count +1, size and mtime kept) and shows on the `a` mount.

This run used Finder's action. debugexercise was the only r/w domain, so `resolvePutBackDestination` grafted at the slice root. The app's File › Put Back… path translation (whole-source pin → slice, the code this issue fixed) was not exercised live. Its tests are in `PutBackViewTests`.
