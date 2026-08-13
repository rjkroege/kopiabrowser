---
id: 025
title: "Graceful extension restart path"
status: done
priority: high
type: feature
created: 2026-07-30
updated: 2026-08-12
tags: [fileproviderd, restart, dev-workflow]
---

## Goal

A dev-restart workflow that picks up a rebuilt `Provider.appex`/
`KopiaExtension.framework` without triggering a full-domain reconciliation
storm.

## Context

Written after a restart-induced full reconciliation cost ~11 hours of wall
clock to settle (106,252 → 66,818 tracked items). The prior dev loop was
`kill <pid>` the running `Provider.appex`, which gives `fileproviderd` no
advance notice and forces a `stream reset` → full reconciliation.
`NSFileProviderManager.disconnectWithReason:options:`/`reconnectWithCompletionHandler:`
(confirmed against the actual SDK,
`NSFileProviderManager.h:535-549`) is the sanctioned "this extension is
going away on purpose" signal, naming this exact scenario in its own doc
comment.

## Task

1. `DomainModel.reloadExtension(_ config: DomainConfig)`
   (`app/KopiaBrowser/DomainModel.swift`): `disconnect(reason: "dev reload",
   options: .temporary)`, poll briefly for the old `Provider` process to
   exit, `reconnect()`, iterate all `DomainConfig.loadAll()` (one
   `Provider.appex` process serves every domain).
2. Wired to a UI action (button next to Refresh/Snapshot Now) — a
   `--reload-domains` scripting hook alone can silently no-op against an
   already-running app process.
3. Also added the scripting hook (`--reload-domains` in
   `KopiaBrowserApp.applyScriptingHooks`) for `tools/e2e.sh`-style
   automation.
4. `runbook.md` §0 updated: "rebuild, then click Reload (or
   `--reload-domains`)" replaces the `kill <pid>` habit as the supported
   restart path.

## Acceptance criteria

- ✅ `disconnect`/`reconnect` round-trips a code change into the running
  extension without `fileproviderctl dump` showing a scheduled stream
  reset or a reconciliation pass larger than the ordinary working-set
  delta. Verified against the live domain, 2026-07-31.
- ✅ `runbook.md` §0 reflects the new restart procedure.
- ✅ Test-suite isolation for the shared kopia config — resolved by
  [[002-test-suite-clobbered-shared-kopia-config]] (was the one unchecked
  box here).

## Notes

**Verification (2026-07-31):** `disconnect(.temporary)` does suppress the
stream-reset fallback (`+ reconciliation` stayed flat at 66,818, no fresh
`+ stream reset:` scheduled). The `Provider` process exits cleanly ~6-8s
after the new one takes over, with one brief harmless overlap.
Rebuild-then-disconnect ordering works fine; end-to-end content reification
through the restarted extension confirmed (real Storj-backed read).

One real bug found during this verification, unrelated to the mechanism
itself and tracked separately: [[002-test-suite-clobbered-shared-kopia-config]].
`fruitbasket-example`'s `AppDelegate.swift` wires `disconnect`/`reconnect`
to a manual UI toggle purely for testing purposes — no dev-restart tooling
existed there; this project is the first to use it for that purpose.
