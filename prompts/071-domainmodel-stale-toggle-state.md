---
id: 071
title: "DomainModel.domains is captured once at construction and never re-synced, so an already-open window's source-toggle can show a mounted domain as off"
status: done
priority: medium
type: bug
created: 2026-08-31
updated: 2026-08-31
tags: [domainconfig, ui-state, scripting-hooks, snapshotpickerview]
---

## Goal

Make the source list's r/w and r/o toggles (`SnapshotPickerView`) reflect the
actual, current domain state — not a snapshot frozen at whichever moment the
running window's `DomainModel` instance happened to construct.

## Context

Found live 2026-08-31 while restoring the "a" domain after
[[046-second-writer-resurrects-committed-delete]]'s live two-writer
replication (production "a"/"Pictures" were taken offline, a disposable
KopiaTest domain exercised the fix, then "a" was re-added). Screenshot from
the user: the source row for `rjkroege@adaskin:/a` shows **"read/write"** as
a label and the domain genuinely mounted and browsable in Finder, but the
row's own toggle switch renders **off**.

Cross-checked independently against ground truth before this was reported:
`fileproviderctl dump` showed the domain (`C700CB8C-...`) alive, `indexer
enabled: yes`, actively enumerating for Finder, `stream reset: no` — the
domain is not actually off. This is a pure UI-state bug, not a functional
regression in mounting/FileProvider registration.

**Root cause**, confirmed by reading the code, not just inferring:

- `DomainModel.domains` (`app/KopiaBrowser/DomainModel.swift:14`) is declared
  `@Published var domains: [DomainConfig] = DomainConfig.loadAll()` — read
  **once**, at property-initialization time. Nothing else in the file (or
  anywhere in `app/KopiaBrowser/`) ever calls `DomainConfig.loadAll()` again
  for this instance. `grep` for `DomainConfig.loadAll` outside this one line
  turns up only the *scripting hooks'* own throwaway `DomainModel()`
  instances in `KopiaBrowserApp.swift` (`--poll-now`, `--reload-domains`,
  `--add-test-domain`), never the UI's.
- `SnapshotPickerView.readWriteBinding(_:)`
  (`app/KopiaBrowser/SnapshotPickerView.swift:260-272`) computes the toggle's
  `get` purely from `model.domains.contains { $0.source == row.source && ... }`
  — i.e. from that possibly-stale in-memory array, not from any live query
  of `NSFileProviderManager` or a fresh `DomainConfig.loadAll()`.
- `DomainModel.domains` is only ever mutated after construction by that same
  instance's own `addDomain`/`removeDomain`/`removeDomains` methods
  (in-memory append/removeAll, paired with `DomainConfig.saveAll`). There is
  no observer of external changes to the persisted `DomainConfig` (no
  `NotificationCenter` UserDefaults-change subscription, no polling, no
  `onAppear` re-load — `ContentView.onAppear` only gates the connect sheet).

**Consequence — this specific repro path**: the CLI scripting hooks
(`--reset-domains`, `--add-domain`, used here to take "a" offline and back
online around the KopiaTest experiment) each construct their **own**,
separate, throwaway `DomainModel()` instance
(`KopiaBrowserApp.applyScriptingHooks`, e.g. lines 111, 130, 141). That
instance correctly calls `DomainConfig.saveAll`, so the persisted state is
right — but any KopiaBrowser window that was already open before the hook
ran (or whose `@StateObject` happened to construct before the hook's async
completion handler fired) keeps showing its old `domains` snapshot
indefinitely, until the app is fully quit and relaunched. This is not
specific to scripting hooks, though — any second window/process, or in
principle a future feature that lets two windows exist, would hit the same
staleness.

**Why this is worse than cosmetic**: `readWriteBinding`'s `set` branch, when
the toggle is flipped to "on" is unconditional —
`model.addDomain(displayName:source:readOnly:false)` — with no check for an
existing config first. A user who sees the (stale, wrong) "off" state for a
domain that is actually already mounted and, reasonably, clicks it to "turn
it on" will instead add a **second**, duplicate read-write domain for the
same source, immediately producing exactly the kind of `DomainConfig`
drift/ID churn [[070-remove-domain-id-leaves-stale-domainconfig]] describes
— but self-inflicted through the normal UI, not just through the CLI hooks
070 is about.

## Task

- Give `DomainModel` a way to learn about domain changes made outside its
  own `addDomain`/`removeDomain` calls. Candidates, roughly in order of
  simplicity:
  - Re-read `DomainConfig.loadAll()` whenever the app/window becomes active
    (`NSApplication.didBecomeActiveNotification`, or SwiftUI's
    `\.scenePhase`), so at minimum switching back to KopiaBrowser after any
    external change self-heals.
  - Observe `UserDefaults` change notifications on `Shared.defaults` for the
    `domains` key directly, for near-real-time correction without needing a
    foreground event.
  - Have the scripting hooks in `KopiaBrowserApp.swift` reuse/signal the
    already-live `@StateObject` `DomainModel` instance when the app process
    is already running, instead of constructing a second, disconnected one
    (note the existing doc comment on `--reload-domains`: "this only takes
    effect on a fresh process launch... if KopiaBrowser.app is already
    running, `open ... --args` may just reactivate the existing instance" —
    the scripting-hook/UI-instance split is already a known sharp edge for a
    different reason; this bug is a second symptom of the same split).
- Regardless of the mechanism chosen, close the unconditional-add hazard in
  `readWriteBinding`'s `set` (and `readOnlyBinding`'s, same shape): guard
  against adding a domain for a source that already has one, or at minimum
  make `addDomain` itself idempotent/rejecting for a duplicate
  `(source, readOnly=false, pinnedManifestID=nil)` triple.

## Acceptance criteria

- [ ] A domain added or removed by a scripting hook (or, once fixed, by any
      out-of-instance path) is reflected in an already-open window's toggle
      state within one reasonable trigger (app foreground, or near-real-time
      if the UserDefaults-observer route is taken) — no relaunch required.
- [ ] Toggling "on" a row that already has a matching domain does not create
      a second, duplicate domain — verified by a test or a manual repro
      matching this doc's screenshot scenario.

## Notes

Found opportunistically during [[046]]'s live verification session, not
chased to a fix. Filed at `medium` rather than `low` (unlike
[[070]]) because the failure mode here is reachable through completely
normal UI interaction (not just the CLI scripting hooks) and its outcome —
an accidental duplicate read-write domain for a source that already has
one — is a plausible contributor to the very ID-churn pattern
[[project_live_domain_topology]] already tracks as a live nuisance.

**Fixed 2026-08-31** (`36148eea`, alongside [[070]]): `DomainConfig.saveAll`
now posts a `.domainConfigChanged` notification on every persist; `DomainModel`
observes it, plus `NSApplication.didBecomeActiveNotification` as a foreground
fallback, and resyncs `domains = DomainConfig.loadAll()` on either — the first
"candidates, roughly in order of simplicity" bullet, not the
`UserDefaults`-observer or scripting-hook-reuse alternatives. Chosen because
`DomainConfig.saveAll` is already the one place every add/remove path (UI and
every scripting hook) funnels through, so it's a single choke point rather
than a new subsystem. `addDomain` also gained the idempotency guard the task
asked for at minimum: rejects a duplicate `(source, readOnly,
pinnedManifestID)` triple instead of registering a second domain, with a
status-message no-op instead.

Live-verified 2026-08-31, but via full app restarts, not an in-window
external-change repro: this session's restart (see [[070]]'s closing note)
surfaced a real production gap where `DomainConfig` had lost the live "a"
domain entirely; after reconciling it and restarting, both domains'
toggles displayed correctly. The acceptance criterion's specific claim — an
*already-open* window self-healing via the notification/foreground path
*without* a relaunch — was not separately exercised live this session (would
need an external change landing while a window stays open, e.g. via
`--add-test-domain`'s isolated KopiaTest fixture; not attempted today to
avoid further disruption to the two live production domains). Verified
instead by code reading (the observer closures are unconditional and
reachable) and `make test-swift-app` (26/26 green, no new dedicated test for
the observer or the duplicate-add guard — worth adding if this area gets
touched again).
