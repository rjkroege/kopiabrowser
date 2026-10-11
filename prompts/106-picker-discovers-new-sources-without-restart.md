---
id: 106
title: "The picker shows new sources and snapshots without restarting the app"
status: backlog
priority: medium
type: feature
created: 2026-10-12
updated: 2026-10-12
tags: [ui, picker, sources, discovery, refresh]
---

## Goal

When a new source or snapshot appears in the repository (a `kopia
snapshot create` from another machine, or a tool such as `declutter`
writing a synthetic source), the KopiaBrowser window shows it without the
user quitting and relaunching the app.

## Context

- Found 2026-10-12 while investigating issue 105: the `declutter` tool made
  the source `declutter@synthetic:/all-pdfs`, and it could only be found
  in the picker after a restart.
- The picker: `app/KopiaBrowser/SnapshotPickerView.swift` (prompts/054
  introduced it; it is the whole window content).
  - Sources: `repoSources` is filled by `loadSources()` from
    `.task(id: model.hasRepository)` (around line 187). That task runs once
    when the repository becomes available and never again, so the source list
    is a snapshot of the repository at launch.
  - Snapshots: `loadSnapshotsIfNeeded` (around line 262) fetches a source's
    manifests the first time its row is expanded and caches them in
    `snapshotsBySource` for the life of the view, so a new snapshot of an
    already-expanded source never shows either.
- `DomainModel` already re-syncs *mounted domains* on
  `NSApplication.didBecomeActiveNotification` and `.domainConfigChanged`
  (prompts/070/071, `DomainModel.swift` around line 90). Repository sources
  and snapshots have no equivalent.
- `DomainModel.listSources` → Go `repo.sources` (`gokopiafp/session/ops.go`,
  `opRepoSources`) opens a fresh repository handle per call, so a re-call
  does see new manifests; no kopia manifest-cache refresh is needed (contrast
  design.md P6's `Repository.Refresh` gotcha, which applies to long-lived
  handles). The cost is a repository open per call, which goes over the
  network to the production repository.

## Task

1. Refetch the source list when the window comes to the front
   (`didBecomeActive`), reusing the existing observer pattern, and add a
   visible **Refresh** control (toolbar button, ⌘R) for the impatient.
2. On refetch, drop the `snapshotsBySource` cache (or refetch it for
   currently expanded rows) so new snapshots of known sources appear too.
3. Keep the UI stable across a refetch: preserve expansion state, the search
   text and edited mount names; don't flash the list empty while loading.
   Rows for sources that vanished (all manifests deleted) disappear unless a
   domain still references them.
4. Throttle: skip a foreground refetch if the last successful one finished
   less than ~30 s ago, and never run two at once, since each costs a network
   repository open.
5. Optional, decide during implementation: a slow periodic refetch while the
   window is visible (for example every 15 minutes, matching design.md Q4's
   poll cadence).

## Acceptance criteria

- With the app open, create a new source with the kopia CLI against the
  fixture repo (or declutter against a throwaway repo); bring KopiaBrowser
  to the front, or press Refresh; the new source appears with no relaunch.
- A new snapshot of an already-expanded source appears the same way.
- Expansion state and search text survive the refresh.
- Rapid app switching does not trigger more than one repository open per
  throttle window (check the app log).
- Never test against the production repository's live write path. Read-only
  listing against it is fine.

## Notes

- Repository-wide polling is out of scope: kopia has no change notification,
  and the extension's own 15-minute poll covers *mounted* sources.
- Related: issue 105 (the source that exposed this), prompts/071 (the
  analogous stale-toggle bug for domains), prompts/092 (subpath UI polish).
