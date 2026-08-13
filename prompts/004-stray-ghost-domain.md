---
id: 004
title: "Stray KopiaBrowser-Ghost domain left behind by test teardown"
status: done
priority: medium
type: bug
created: 2026-07-31
updated: 2026-08-12
tags: [testing, filesystem-persistence, cleanup]
---

## Goal

Ghost-domain unit tests must not leave a permanently broken, inaccessible
domain registration behind after the test run ends.

## Context

A `KopiaBrowser-Ghost` entry existed in `~/Library/CloudStorage`,
inaccessible (`ls` failed with `fts_read: Operation not permitted`).
Fallout from `testRefreshOnNeverRegisteredDomainEventuallySetsStatusMessage`
and the `reloadExtension` equivalent — both tests assumed calling
`NSFileProviderManager` methods against a never-`.add()`-ed domain ID is
inert. It isn't: `fileproviderd` speculatively spun up a real (if
permanently broken) domain registration for an ID that merely looked like it
belonged to this provider.

**Root cause confirmed (2026-07-31):** `fileproviderctl dump` showed the
domain persisted at the system level, created by
`testReloadExtensionOnNeverRegisteredDomainEventuallySetsStatusMessage`'s
call to `manager.disconnect(reason:options:)`/`.reconnect()` — a heavier
`NSFileProviderManager` call than plain `.signalEnumerator` (used by the
`refresh` test, which left no persistent registration).

## Task

- `DomainModelTests.swift`'s two ghost tests use a unique `displayName` per
  run (not the literal `"Ghost"`) and clean up in a `defer` via
  `NSFileProviderManager.remove`.
- New scripting hook `--remove-domain-id <identifier>`
  (`KopiaBrowserApp.swift`), constructing the domain client-side and calling
  `NSFileProviderManager.remove` directly by identifier — needed because
  `getDomainsWithCompletionHandler` never listed this domain (it was never
  added through the normal path), so `--reset-domains`'s list-then-remove
  approach couldn't reach it.
- `runbook.md` §6 updated: `fileproviderctl domain remove <domain-id>` does
  not exist on this machine's macOS 26 (no `domain` subcommand) — §6 now
  points at `--remove-domain-id` instead, with a note on finding the real
  (unobfuscated) identifier via `log show` when `fileproviderctl dump` only
  gives an obfuscated one.

## Acceptance criteria

- Verified over two full `make test-swift-app` runs with the fix in place:
  no new stray `~/Library/CloudStorage` entry either time.
- The existing stray registration was removed:
  `~/Library/CloudStorage/KopiaBrowser-Ghost` is gone and
  `fileproviderctl dump` no longer lists the domain, while
  `KopiaBrowser-verify` (the real domain) was untouched throughout.

## Notes

Closed 2026-07-31. If a similar ghost domain appears again, `--remove-domain-id`
plus the `log show` identifier-recovery trick in `runbook.md` §6 is the
known fix.
