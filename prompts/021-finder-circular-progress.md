---
id: 021
title: "Finder circular (upload/download) progress"
status: done
priority: low
type: feature
created: 2026-07-13
updated: 2026-11-12
tags: [finder-ux, fileprovider, progress]
---

## Goal

The iCloud-style pie/circular progress badge on a file while it is
downloading (reifying) or uploading, so long transfers over a network
backend are visible in Finder — plus, per real usage, an iCloud-Drive-style
sidebar-level activity indicator for the domain as a whole while a
snapshot/prefetch is in flight, which is the open part of this issue (see
Task).

## Context

Part of the P0–P4 Finder-UX follow-up phase (see [[020-finder-remove-download]]
for the shared preamble). `fetchContents`/`fetchPartialContents` already
returned a `Progress` with `totalUnitCount = size`; the open question was
whether `completedUnitCount` advanced per chunk or only at the end.

## Task

- **Download (reify):** confirmed `DomainSession.read` advances
  `progress.completedUnitCount` inside its chunked read loop (4 MiB chunks
  via `KopiaFFI.read`), one update per chunk, not a single jump at the end —
  the pie animates rather than snapping 0→100%.
- **Upload:** intentionally out of scope for a per-file pie — snapshots are
  decoupled from Finder's write (`createItem`/`modifyItem` return quickly
  after copying into the delta store; the real durability event is the
  debounced kopia snapshot, surfaced instead by
  [[022-pending-upload-affordance]]).
- **Not done — the iCloud-Drive-style sidebar progress affordance.**
  iCloud shows a circular progress indicator next to "iCloud Drive" itself
  in the Finder sidebar while it has active uploads/downloads in flight —
  distinct from the per-file pie above. KopiaBrowser has no equivalent for
  its domains today. Desirable while a snapshot upload (or a background
  prefetch/reify) is actively running, so the user has an at-a-glance
  "something's happening" signal without opening a specific file.
  Mechanism unresearched: unclear whether `NSFileProviderManager`/the
  FileProvider framework exposes a sidebar-level activity indicator to a
  replicated provider at all, or whether this is purely
  `NSFileProviderService`/system UI outside extension control. Needs
  investigation before this can be scoped as a real task.

## Acceptance criteria

- Point a domain at a network backend (or throttle a filesystem read); open
  a large fixture asset from Finder and observe the circular progress fill
  as bytes arrive.
- Verify via the stats log (`fetch` events) that ranged reads correspond to
  the observed progress.
- No full materialization for a partial preview (unchanged guarantee from
  the original P5 build).
- **Open:** the sidebar activity affordance — mechanism researched and
  either implemented, or documented here as not exposed to a replicated
  provider (with the API evidence for that conclusion).

## Notes

Code-level requirement (per-chunk `completedUnitCount` advancement) is
confirmed in `DomainSession.swift`'s `read(itemID:offset:length:into:progress:)`.
Live Finder-pie visual observation against a throttled/network backend was
not independently re-run as part of this rewrite — flag for a manual check
if this ever regresses.

## Update 2026-11-12

- Resolution (user): done, no fix needed. Per-file download pie is in code (per-chunk `completedUnitCount`). Sidebar indicator: not pursued; the framework builds it from transfers fileproviderd knows about, and snapshot uploads happen after `modifyItem` completes, so showing them would mean holding the write open (against the write-path design). Upload visibility, if wanted, belongs to 022 or app UI.
