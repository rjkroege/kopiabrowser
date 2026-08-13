---
id: 026
title: "Swift unit test coverage to 70%/file"
status: done
priority: medium
type: refactor
created: 2026-07-30
updated: 2026-08-12
tags: [testing, swift, coverage]
---

## Goal

Bring every `KopiaExtension.framework` Swift file to ≥70% test coverage,
extending the existing testing pattern rather than introducing a fake FFI.

## Context

Baseline (2026-07-30, `make test-swift-cover`): framework total 5.25%
(1086 instrumented lines, 57 covered); `KopiaBrowser` app target had no
test target at all. Testing philosophy: `Item` is pure mapping (test by
constructing `FFIItem` values by hand, no FFI involved, per
`EvictionSafetyTests.swift`'s existing pattern); anything needing a live
repo uses the P0 fixture directly (`ConnectionTests.swift`'s pattern), not a
`repoBackend`-style fake — `DomainSession`/`Extension` hold a raw FFI
handle, not a substitutable dependency, so a Swift-side fake would
reimplement `kfp_call` dispatch and test nothing real. (Contrast the
Go-side fake in [[033-fake-repo-interleaved-test]], which has a real seam
to fake around.)

## Task

- **`TestDomainHarness.swift`** (new shared helper): registers a throwaway
  `DomainConfig` pointed at the P0 fixture, no `NSFileProviderManager.add`
  needed since `DomainSession.open` only needs the config + credential to
  exist.
- **P1 — pure-mapping files** (`Item.swift`, `Extension.mapError`,
  `SharedConstants.swift`, `CredentialStore.swift`, `KopiaFFI.swift`
  remainder): highest ROI, zero infra.
- **P2 — `DomainSession.swift`** (fixture-backed via the harness): open
  happy path + all four early-throw branches; item/enumerate/poll against
  the fixture; create/modify/delete/putBack round trips; `snapshotNow()`
  (real-manifest caveat, `mkrepo.sh`-reset required after); read with
  cancellation.
- **P3 — `Enumerator.swift`**: two lightweight `NSObject`-based observer
  spies (`EnumerationObserverSpy`/`ChangeObserverSpy`) drive
  `DirectoryEnumerator`/`WorkingSetEnumerator`/`EmptyEnumerator` via
  `XCTestExpectation`.
- **P4 — `Extension.swift`** (the largest gap, ~367/524 lines): built on
  the P2/P3 harness. `handleGoEvent` widened from `private` to `internal`
  (the one source change outside pure test additions — flagged for
  sign-off per this repo's convention, not assumed).
- **Q1–Q3 (app target `KopiaBrowser/`)**: new `KopiaBrowserTests` target,
  host app = `KopiaBrowser.app`, for `DomainModel.swift` only (not
  `ContentView.swift` — declarative SwiftUI with no branching logic worth
  a UI-testing dependency this project doesn't have). `decodeToken(_:)` and
  the `PendingSwitch` state machine tested as pure logic;
  `withDefaultedCacheSizes` extracted as a pure helper (Q2);
  `applyScriptingHooks` extracted so scripting-hook dispatch is testable
  with synthetic argument arrays.

## Acceptance criteria

- **Final coverage achieved**: every `KopiaExtension.framework` file
  88–98% (`make test-swift-cover`); `DomainModel.swift` 72.7% via the new
  `KopiaBrowserTests` target (`make test-swift-app`).
- `ContentView.swift` (68%, incidental) and `KopiaBrowserApp.swift` (27%)
  explicitly excluded from the floor per the Q1 scope decision, landing
  under 70% as expected — not a gap.
- `go test ./...`/Swift suite green against a clean 3-manifest fixture.

## Notes

**Status: P1–P5 implemented** ("P5" = building `KopiaBrowserTests` and
resolving Q1–Q3). §6 (Go-side state introspection) was deliberately
deferred, per request — see [[027-stats-get-real-aggregation]].

One correction surfaced during implementation, worth recording: the
original plan's "only explicit `snapshotNow()` needs a `mkrepo.sh` reset"
undersold the actual constraint — `DomainSession.close()` *and* the
debounce timer both flush any pending dirty state into a real snapshot, so
the safe pattern actually used is "always return the store to
`DirtyCount==0` via delete before a test ends," with exactly one
deliberately-mutating test per file, documented and isolated.

Accepted gaps, by design: `makeScratchFile`'s manager-present branch (needs
a truly registered domain — stays `tools/testsnap.sh`'s job, not XCTest);
`handleGoEvent`'s actual Finder-signaling effect; the poll timer's
15-minute firing (never unit-test a real 15-minute timer).
