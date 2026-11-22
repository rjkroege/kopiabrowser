---
id: 172
title: "Try supportsSyncingTrash = false instead of an empty trash answer"
status: done
priority: low
type: idea
created: 2026-11-12
updated: 2026-11-16
tags: [fileprovider, trash, enumerate, 164]
related: [164]
---

## Goal

Find out whether `NSFileProviderDomain.supportsSyncingTrash = false` stops
fileproviderd asking for the trash container at all.

## Context

164 decision 19: throwing `NSFeatureUnsupportedError` from the trash
enumerator worked but left the trash container pending for good (throttled
retry, Cocoa 3328), so it was reversed 2026-11-11; the empty answer stays.
That code is on local branch `j2-decision-19-trash` (1b636f6a code, 3c357569
docs). The domain flag was never tried.

## Task

1. On the guest: set the flag where domains are created, remount, check
   fileproviderd no longer enumerates the trash and nothing stays pending
   (fpaudit quiescence), and that Finder delete still works.
2. Ship only if nothing user-visible changes. Then delete the branch
   `j2-decision-19-trash`; if not shipped, record the result here and
   delete it anyway.

## Done 2026-11-16

**Guest (macOS 27.2, KopiaTest fixture). The same test on main and on the flagged build:**
- **main**: each domain start brings 1 `item(for: trash)` and 5 trash `enumerator(for:)` calls. `FileManager.trashItem` on a file in the mount fails: `NSCocoaErrorDomain 3328 "couldn't be moved to the trash because the volume "Macintosh HD" doesn't have one"`. The file stays, and the mount has a `.Trash` directory.
- **`supportsSyncingTrash = false`**: 1 `item(for: trash)` at domain start, then no trash enumerators.
  - `trashItem` → "trashed to ~/.Trash/t172c.txt", content intact.
  - The extension got one `deleteItem recursive=true`, and the next commit dropped the file (65 → 64 files).
  - fpstate: backlog 0, nothing pending or retrying.
- Finder's own AppleEvent `delete` timed out over ssh (an Automation prompt, most likely). It wasn't used. `trashItem` is the API Finder's Move to Trash uses.

**Correction 2026-11-22 (185):** this was checked with `FileManager.trashItem`, which skips Finder's capability check. In Finder, Move to Trash also needs `.allowsTrashing` on the item; without it Finder offers only "Delete Immediately". 185 adds it.

**User-visible change.** Move to Trash now works: the item goes to the user's Trash and is deleted from the mount. Older snapshots still have it. The user chose to ship it.

**Change.** `DomainModel.addDomain` sets `domain.supportsSyncingTrash = false`. That covers r/w, slices and pins (`addRestoreDomain` calls `addDomain`). Test: `testAddedDomainsDoNotSyncTrash`. design.md Q9 is updated.

A domain added before this change gets the flag only after a remove and re-add.

**Gate (branch try-172, a6a957ec):**
- `make test` PASS;
- vm-test-swift: ext 224 tests, 1 skipped, 0 failures; app 95, 0 failures;
- vm-ui-smoke, vm-package-roundtrip and vm-e2e PASS;
- vm-fixture.

Merged to main, not pushed. Branch `j2-decision-19-trash` (decision 19's `NSFeatureUnsupportedError` version) is deleted.
