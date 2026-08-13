---
id: 022
title: "Not-yet-snapshotted (pending upload) affordance"
status: done
priority: medium
type: feature
created: 2026-07-13
updated: 2026-08-12
tags: [finder-ux, fileprovider, snapshot, debounce]
---

## Goal

A Finder indicator that a file (or its containing folder) has local edits
captured in the delta store but not yet written to a kopia snapshot — the
honest analogue of iCloud's "waiting to upload" badge, since snapshots are
debounced (30s quiet, 5min cap; design.md Q7) and that pending window is
real and user-visible.

## Context

Part of the P0–P4 Finder-UX follow-up phase (see
[[020-finder-remove-download]] for the shared preamble).
`NSFileProviderItemProtocol` exposes optional `isUploaded`/`isUploading`;
the dirty bit driving this was already at the Swift boundary
(`FFIItem.dirty`).

## Task

- **`Item.isUploaded`** = `!(ffi.dirty ?? false)` — verified in
  `app/KopiaExtension/Item.swift`.
- **`Item.isUploading` — decided: spin during the active push.** A new
  `snapshot.started` Go event (paired with the existing
  `snapshot.completed`) sets an in-flight flag the `item.get` response
  reads as `uploading`; `Item.isUploading = ffi.uploading ?? false` —
  verified: `KopiaFFI.swift` decodes `uploading: Bool?`,
  `gokopiafp/session/debounce.go` emits the event.
- **Clearing:** on `snapshot.completed`, `handleGoEvent` signals the
  working set; re-fetched items report `dirty:false` ⇒ both badge and
  spinner clear.
- Read-only/historical items are never dirty, so never show spurious
  badges under `.snapshots/`.
- **Folder propagation (decided: propagate).** A `dir.hasDirtyDescendant(id)`
  query lets a collapsed folder still signal unsaved work beneath it.

## Acceptance criteria

- Edit a file in the mounted domain; before the debounce fires, Finder
  shows the pending badge on that file (and, with roll-up, its folders).
- After the snapshot completes (or a manual Snapshot Now), the badge
  clears within working-set sync latency (a few seconds).
- Verify the transition against the `snapshot` stats event and `kvdump
  -item` dirty flag.

## Notes

`uploadingError` was left nil for v1 (relies on the stats log for failed
snapshots) — not verified as changed in this rewrite; a smaller follow-on
if a failed-snapshot UI signal is ever wanted.
