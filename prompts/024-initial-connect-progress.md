---
id: 024
title: "Initial-connect progress"
status: done
priority: low
type: feature
created: 2026-07-13
updated: 2026-08-12
tags: [finder-ux, connect-ui, progress]
---

## Goal

Give the user a progress affordance while a first repository attach
populates the kopia metadata cache (slow on Storj/S3), instead of a frozen
button.

## Context

Part of the P0–P4 Finder-UX follow-up phase (see
[[020-finder-remove-download]] for the shared preamble). kopia's `repo.Open`
and first manifest load don't expose a clean, monotonic "cache warmed: X%"
signal — a byte-counted determinate bar would need wrapping the storage
backend to count bytes, and would be an estimate at best.

## Task

**Style — decided: staged activity (indeterminate + stage labels).** An
indeterminate `ProgressView` with a live label walking known stages —
"Connecting…" → "Opening repository…" → "Loading snapshot index…" →
"Ready." Verified shipped:
- `DomainModel.swift`'s `@Published var connectProgress: ConnectProgress?`,
  updated from Go `connect.stage` events.
- `gokopiafp/session/ops.go` emits `connect.stage` at each milestone
  (`"opening"`, `"loading-index"`, `"ready"`), tested by
  `gokopiafp/session/validate_test.go`.
- `ContentView.swift` renders `model.connectProgress`.
- Cancel wired via `request.cancel` (existing FFI op) so a wedged Storj
  connect is escapable.

## Acceptance criteria

- Attaching a network-backed repo shows live progress (advancing stage
  labels) from click to browsable; the main thread never blocks.
- Cancel aborts a hung connect and restores the form.
- A fast filesystem repo shows a brief indicator and completes.

## Notes

The byte-counted determinate bar was explicitly rejected for v1 and is not
planned. Live end-to-end progress-through-cancel walkthrough against a real
network backend was not independently re-run as part of this rewrite —
code-level wiring (stage events, `@Published` progress, cancel op) is
confirmed present.
