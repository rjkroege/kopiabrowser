---
id: 068
title: "Polish the in-app \"Put Back…\" UI (KopiaBrowser.app, File menu)"
status: open
priority: low
type: refactor
created: 2026-08-28
updated: 2026-12-07
tags: [ui, putback, swiftui, cosmetic]
related: [063, 173]
---

## Goal

The in-app "Put Back…" flow ([[063-ui-for-cross-domain-putback-send-extension]],
fourth proposal) is confirmed working live end to end, but its UI was built
for functional verification, not polish — the user's own assessment after
trying it ("we can have a better ui"). Improve it, without touching the
underlying resolve/accept mechanism.

## Context

Filed separately from 063 at the user's request, mirroring how
[[067-share-sheet-cosmetic-fixes]] was split out from that issue's earlier
Share Extension attempt — keep 063's history focused on the functional
design (app-process XPC reachability, pathing) rather than SwiftUI/AppKit
presentation details. Everything in scope lives in
`app/KopiaBrowser/PutBackView.swift` alone; `PutBackXPC`
(`app/KopiaExtension/PutBackService.swift`) and the Go layer are out of
scope and should not need to change for anything here.

Read `app/KopiaBrowser/PutBackView.swift` (current state, ~230 lines) and
`app/KopiaBrowser/SnapshotPickerView.swift` (the app's other, more mature
picker UI — search field, expandable rows, consistent row styling) for
comparison; `PutBackView` was deliberately *not* a literal reuse of that
view (063's Task notes explain why), but borrowing more of its visual
conventions is fair game here.

## Task

No specific complaints were captured yet beyond "we can have a better UI" —
this issue starts as a punch list of candidates from re-reading the current
implementation, for the user to prioritize/cut down, not a committed spec:

- [ ] No way to go back a step. Picking the wrong source domain (step 1)
      means closing the whole sheet and starting over — no back button from
      the destination-domain step to the source-domain step.
- [ ] No search/filter on either domain list, unlike `SnapshotPickerView`'s
      search field — likely fine for a handful of domains, but worth a
      decision if someone routinely has many.
- [ ] No visual distinction in the source-domain list between a pinned
      read-only "Restore from…" domain (the expected common case) and an
      ordinary read-write mutable-top domain (an unusual but allowed
      choice) — `SnapshotPickerView` shows "read/write" inline; consider
      mirroring that, or a "pinned @ <date>" label for restore domains.
- [ ] No confirmation summary before the open panel runs and the graft
      starts — the user goes from "pick destination" straight into
      `NSOpenPanel` with no recap of (source → destination) shown together.
- [ ] The `.working` step has no cancel affordance once `NSOpenPanel` opens
      or the resolve/accept loop starts, unlike `DomainModel.cancelConnect()`'s
      pattern for repo validation.
- [ ] The result screen's per-item failure list is a plain bulleted text
      block (`PutBackView.summarize`) — no per-item icons/formatting, and
      long paths/filenames aren't truncated or wrapped considered.
- [ ] Sheet is fixed at `width: 460` with no explicit height management;
      a long domain list or long result text may not size well — check
      against `SnapshotPickerView`'s `maxWindowHeight()` pattern used for
      the main window.
- [ ] After a successful run, there's no quick "Put Back more from the same
      source" — the user must close and reopen the whole sheet, re-picking
      both domains, for a second batch.

## Acceptance criteria

- [ ] Whatever subset of the above the user actually wants fixed is fixed,
      confirmed live in the running app (not just by code review — this
      issue is UI-only, so live visual confirmation is the only real check).
- [ ] `PutBackXPC.resolve`/`.accept` and the Go layer remain untouched.
- [ ] Existing `PutBackViewTests.swift` coverage of `PutBackView.summarize`
      still passes; extend it if `summarize`'s output shape changes.

## Notes

- 063 itself is now marked done/live-verified — this issue exists purely to
  carry forward the "make it nicer" follow-up without reopening that one or
  blocking its closure on cosmetic work.
- Low priority: the feature works and is usable as shipped; this is
  incremental polish, not a fix for something broken.

## Update 2026-11-12

- Blocked on 173 (user): Put Back is currently not working correctly (user's experiment, 2026-11-12). UI polish stays open; revisit the punch list once 173 has Put Back working again. Suggested keep-list then: back button, source → destination summary, "more from the same source".
- User's experiment (2026-11-12): Put Back did put back the selected file, but in an unexpected location in the destination domain. Diagnosis and fix belong to 173.

## Update 2026-12-07: unblocked

173 (Put Back restoring to an unexpected place) is done (2026-11-22), so
the UI polish can go ahead. Start from the keep-list in the 2026-11-12
update (back button, source → destination summary, "more from the same
source") and check Put Back's current behaviour on the deployed build
first.
