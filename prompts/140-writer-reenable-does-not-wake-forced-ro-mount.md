---
id: 140
title: "Turning the KopiaWriter back on in System Settings doesn't wake a mount forced read-only; it reopens r/w only when something next calls its Provider"
status: done
priority: low
type: enhancement
created: 2026-11-08
updated: 2026-11-13
tags: [writer, read-only, capabilities, ux]
related: [124, 129, 135]
---

## Behaviour (accepted by the user, 2026-11-08)

A domain configured r/w opens read-only, in-process, when the writer
doesn't answer within the 30 s retry window (135 review fixes). While its
Provider runs, a 30 s timer retries the writer and reopens r/w. But
fileproviderd invalidates an idle Provider about 5 s after its last request
and the process exits, taking the timer with it. Then:
- `--writer-register` (app hook) and app launch signal the r/w domains'
  working sets (`WriterAgent.wakeReadWriteDomains` /
  reload), so the Provider starts, finds the writer and reopens r/w.
- Re-enabling the writer in System Settings → Login Items sends no signal.
  The mount stays r/o (r/o capabilities, refused writes backed off with
  `.cannotSynchronize`) until something next calls the Provider: a Finder
  window, a read, a write. (The 15 min poll runs in the Provider, so it
  stops with it and wakes nothing.) That open goes r/w and uploads the refused
  writes.

The user accepted this as is. Filed so it stays on record.

## If it ever matters

The app could watch `SMAppService.status` for the writer (or poll it while
running) and call `wakeReadWriteDomains()` when it turns `.enabled`. Only
helps while the app is running. 129 (no silent r/o fallback) would change
the whole picture.

## Update 2026-11-13: closed as accepted

No change. The first call to the Provider after re-enabling reopens r/w and
uploads the refused writes, and the app-side fix only helps while the app
runs. Revisit with 129, which removes the silent r/o fallback.
