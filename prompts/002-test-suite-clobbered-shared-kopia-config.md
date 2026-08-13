---
id: 002
title: Test suite clobbered the shared production kopia config
status: done
priority: high
type: bug
created: 2026-07-31
updated: 2026-08-12
tags: [testing, config, isolation]
---

## Goal

Running `make test-swift-app` (or `tools/e2e.sh`) on a machine with a real
domain configured must never overwrite that domain's connection info.

## Context

`app/KopiaBrowserTests/DomainModelTests.swift`'s
`testConnectAgainstFixtureRepoSucceeds` calls `model.connect(...)` against
the P0 test repo. `DomainModel.connect` wrote directly to the **one** shared
`kopia/config` (+ credential) every domain in this project uses (`runbook.md`
§1's "one repository at a time"). Reproduced twice, back to back, during the
2026-07-31 verification session; recovered both times using `runbook.md` §8.
See `runbook.md` §1 for the App Group container layout this collides with.

## Task

Fixed in `Shared` (`app/Shared/SharedConstants.swift`): it now detects
`XCTest` at runtime (`Shared.isRunningTests`, via
`NSClassFromString("XCTestCase")`) and transparently redirects
`kopiaConfigPath`, `logDir`, `stateDir(for:)`, and `defaults` to an isolated
scratch container (`<tmp>/kopiabrowser-test-container`) and a dedicated
`UserDefaults` suite instead of the real App Group container/suite. No test
file needs to opt in.

## Acceptance criteria

- `make test-swift` (102 tests) and `make test-swift-app` (21 tests,
  including `testConnectAgainstFixtureRepoSucceeds`) run back to back and the
  real
  `~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/kopia/config`
  mtime is unchanged before/after.
- App-target test log shows `repo.connect` writing to
  `.../Data/tmp/kopiabrowser-test-container/kopia/config` instead.
- Regression guard:
  `SharedConstantsTests.testKopiaConfigPathIsIsolatedFromTheRealAppGroupContainer`.

## Notes

Verified 2026-07-31: all criteria above passed. `make test-swift-app` and
`tools/e2e.sh` are safe to run on this machine again. This is also the
unchecked acceptance box in [[025-graceful-restart-path]] ("test-suite
isolation for the shared kopia config") — resolved here.
