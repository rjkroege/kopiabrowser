# Proposal: Swift unit test coverage to 70%/file

**Status: P1–P5 implemented** (§6/Go introspection deliberately skipped, per
request). Final coverage: every `KopiaExtension.framework` file 88–98%
(`make test-swift-cover`); `DomainModel.swift` 72.7% via the new
`KopiaBrowserTests` target (`make test-swift-app`); `ContentView.swift`
(68%, incidental — the host app's window renders during the test run) and
`KopiaBrowserApp.swift` (27%) were excluded from the floor per §5's Q1, as
recommended, and land under 70% as expected. One correction surfaced during
implementation, worth recording: §2's "only explicit snapshotNow() needs a
mkrepo.sh reset" undersold the actual constraint — `DomainSession.close()`
*and* the debounce timer both flush any pending dirty state into a real
snapshot (`gokopiafp/session/debounce.go`'s `flushAndClose`/`doSnapshot`), so
the safe pattern actually used is "always return the store to `DirtyCount==0`
via delete before a test ends," with exactly one deliberately-mutating test
per file (`DomainSessionTests.swift`, `ExtensionTests.swift`) documented and
isolated. `tools/mkrepo.sh` was re-run after each stage; the Go suite is green
against a clean 3-manifest fixture as of this writeup.

Baseline measured via `make test-swift-cover` (existing `build/swift-tests.xcresult`,
2026-07-30). Only the `KopiaExtension` framework and its test target are
currently wired for coverage; the `KopiaBrowser` app target has no test target
at all (§5 addresses this as an open question, not assumed).

## 1. Current baseline

| File | Lines instrumented | Covered | % | Gap to 70% |
|---|---:|---:|---:|---:|
| `KopiaExtension/Extension.swift` | 524 | 0 | 0.00% | ~367 lines |
| `KopiaExtension/DomainSession.swift` | 174 | 0 | 0.00% | ~122 lines |
| `KopiaExtension/Enumerator.swift` | 130 | 0 | 0.00% | ~91 lines |
| `KopiaExtension/KopiaFFI.swift` | 110 | 47 | 42.73% | ~30 lines |
| `KopiaExtension/Item.swift` | 63 | 10 | 15.87% | ~34 lines |
| `Shared/SharedConstants.swift` | 50 | 0 | 0.00% | ~35 lines |
| `KopiaExtension/CredentialStore.swift` | 35 | 0 | 0.00% | ~25 lines |
| **framework total** | **1086** | **57** | **5.25%** | |
| `KopiaBrowser/DomainModel.swift` | (untested; no test target) | — | — | — |
| `KopiaBrowser/ContentView.swift` | (untested; no test target) | — | — | — |
| `KopiaBrowser/KopiaBrowserApp.swift` | (untested; no test target) | — | — | — |
| `Provider/main.swift` | 3-line comment stub, no executable code | n/a | n/a | excluded |
| `*/GeneratedAssetSymbols.swift` | Xcode-generated | n/a | n/a | excluded |

("Lines instrumented" is xccov's executable-line count, not raw source lines —
that's why e.g. `Item.swift` shows 63 for a 95-line file.)

## 2. Testing philosophy: extend the existing pattern, don't introduce a fake FFI

`design.md` §9.3 anticipated testing "Item mapping and enumerator paging
against a fake FFI." In practice the two existing Swift test files took a
different, cheaper path that this proposal continues:

- **`EvictionSafetyTests.swift`** constructs `FFIItem` values by hand and feeds
  them straight into `Item` — no FFI involved, because `Item` is pure mapping.
- **`ConnectionTests.swift`** makes real `kfp_call` round-trips against the
  live P0 fixture repo (`tools/mkrepo.sh`), skipping with `XCTSkip` when the
  fixture is absent — proving the Swift→cgo→Go wiring actually works, not a
  mock of it.

Everything below follows one of these two shapes. No `repoBackend`-style
protocol seam (contrast the Go-side proposal in `better-testing.md`) is
introduced on the Swift side: `DomainSession`/`Extension` don't hold a
substitutable dependency to seam around — they hold a `UInt64` FFI handle — so
a fake would have to reimplement `kfp_call` dispatch in Swift, which tests
nothing real. Where a file needs a live repo, tests use the P0 fixture exactly
as `ConnectionTests.swift` already does, register a throwaway `DomainConfig`
directly (no FileProvider system registration needed — see §3), and skip via
the same `requireTestRepo()` helper when the fixture is absent.

**Consequence for write-path tests**: any test that calls `session.snapshotNow()`
adds a real manifest to the shared P0 repo, exactly like `tools/testsnap.sh
accept`/`write-accept` already do. Per `runbook.md` §3 these are expected to be
followed by `tools/mkrepo.sh` to reset the fixture for the Go suite. Tests that
only reach `Dirty`/`isUploaded=false` state (create/modify/delete without an
explicit snapshot) don't touch the repo at all — the delta lives in the
per-domain App-Group store — so most write-path tests are repo-safe by
construction; only the handful that explicitly force a snapshot need the
reset-after caveat, called out per-test below.

## 3. The test-domain harness (shared piece of infrastructure, build first)

A `TestDomainHarness.swift` helper (new file in `KopiaExtensionTests/`), used
by every stage from P2 onward:

```swift
enum TestDomainHarness {
    /// Registers a throwaway DomainConfig pointed at the P0 fixture and
    /// returns a same-shaped NSFileProviderDomain. No call to
    /// NSFileProviderManager.add — DomainSession.open only needs the config to
    /// exist in Shared.defaults and the password in CredentialStore, neither
    /// of which requires the domain to be registered with fileproviderd.
    /// Because KopiaExtensionTests has no entitlements/sandbox, both
    /// Shared.defaults (UserDefaults(suiteName:)) and the CredentialStore
    /// App-Group container resolve to the real team group container, the same
    /// one ConnectionTests.swift already reads/writes.
    static func makeDomain(readOnly: Bool = false, source: String? = nil) -> NSFileProviderDomain

    /// Removes the DomainConfig, its CredentialStore entry (if this harness
    /// wrote one — it doesn't, since the P0 repo already has one from
    /// ConnectionTests' account key), and its per-domain state directory
    /// (Shared.stateDir(for:)) so bbolt store state never leaks between tests.
    static func teardown(_ domain: NSFileProviderDomain)
}
```

Each test domain gets a unique `id` (`"swifttest-" + UUID`) so parallel tests
don't collide on `Shared.stateDir(for:)`. Read-only tests reuse the fixture's
default source (`test@kopiabrowser:/tmp/kopiabrowser-testrepo/source`);
write-path tests do too, since dirty state lives per-domain, not per-source —
only `snapshotNow()` calls need isolating (see the reset caveat above).

## 4. Staged plan (KopiaExtension.framework)

### P1 — Pure-mapping files (no FFI, no fixture repo needed)

Highest ROI, zero infra, do first.

- **`Item.swift`** (extend `EvictionSafetyTests.swift` or add
  `ItemMappingTests.swift`): `contentType` for `.folder`/`.symbolicLink`/known
  extension/unknown-extension-falls-back-to-`.data`; `documentSize` nil for
  dirs; `parentItemIdentifier` for root vs non-root; `itemVersion` byte
  encoding (assert `contentVersion`/`metadataVersion` change when `version`,
  `name`, `size`, or `modTime` change — this is the FileProvider identity
  contract); `capabilities` full matrix (historical × read-only-domain ×
  file/dir, 2×2×2 minus the historical-implies-readonly overlap = 6 cases);
  `isHistorical` for `.snapshots` and `snap:`-prefixed ids vs a plain id.
  Target: >90%.
- **`Extension.mapError(_:)`** (static, pure): one test per `FFIError.code` →
  `NSFileProviderError` case (`not-found`, `bad-handle`, `bad-password`,
  `repo-not-found`, `read-only`, `repo-unreachable`, an unknown code → the
  generic `serverUnreachable` fallback with the message preserved), plus a
  non-`FFIError` passed straight through unchanged. No domain/session needed.
- **`SharedConstants.swift`**: `DomainConfig` Codable round-trip (encode/decode
  preserves all fields incl. `readOnly`); `loadAll`/`saveAll`/`find` against
  `Shared.defaults` (use a unique throwaway id, clean up after); the `Shared.*`
  path helpers (`stateDir`, `logDir`, `extensionLogPath`, `appLogPath`,
  `kopiaConfigPath`) — assert each resolves to a non-nil URL ending in the
  expected path suffix.
- **`CredentialStore.swift`**: `setPassword`/`password` round-trip using a
  synthetic account string (e.g. `"swifttest-credential-" + UUID`, not a real
  config path) so tests never touch the real repo's stored password; assert
  `password(account:)` returns nil for an account never set; delete the
  written file in `tearDown`.
- **`KopiaFFI.swift`** remainder: `setLogPath`/`setLoggingEnabled` (call both,
  assert no throw — these are `void` C calls); the custom date-decoding
  closure's two accepted formats (fractional-seconds and whole-seconds RFC3339)
  round-tripped through a small `Codable` struct using `KopiaFFI.decoder`
  directly, and the malformed-date case throwing `DecodingError`.

Expected result: `Item.swift`, `SharedConstants.swift`, `CredentialStore.swift`
all clear 70% from this stage alone; `KopiaFFI.swift` gets most of the way
there (the remaining gap — `call`/`read` — closes in P2).

### P2 — `DomainSession.swift` (fixture-backed, via the harness)

- `open(domain:)` happy path (handle, `baseManifest` non-empty) **and** all
  four early-throw branches: no matching `DomainConfig`, missing kopia config
  file, no stored password, `Shared.stateDir` unavailable (hard to force
  directly — note as accepted gap unless `Shared.stateDir` is refactored to
  take an injectable root, which is out of scope here).
- `storeID`/`fpID` round-trip, including the `.rootContainer` ↔ `"root"`
  special case.
- `item(identifier:)`, `enumerate(container:)` against the fixture's known
  tree (`tools/README.md`'s fixture layout — assert root has the expected
  top-level entries).
- `poll()` against the fixture (no external change ⇒ `changed == false`;
  `PollResult`'s tolerant decoding of absent `added`/`removed`).
- `createItem`/`modifyItem`/`deleteItem`/`putBack` — modify+delete round-trip
  on a freshly created item; `putBack` against a `snap:`-id historical item
  resolved via `.snapshots` enumeration (P6 feature, already implemented).
- `snapshotNow()` — **triggers a real manifest**; run once, assert the
  returned id is non-empty and `kopia snapshot list` grows by one; document
  the mkrepo.sh-reset requirement inline in the test's doc comment, same as
  `testsnap.sh`.
- `snapshotAnchor`/`snapshotBaseline`/`snapshotChanges` against the fixture's
  3 known manifests.
- `read(itemID:offset:length:into:progress:)`: full-file read byte-compared
  against `source/README.txt`; a length-0 read; cancellation via
  `progress.isCancelled = true` mid-loop throwing `CocoaError(.userCancelled)`
  (drive with a large-enough file — `media/bigasset.bin` — and a progress
  object flipped from another queue after the first chunk).
- `makeScratchFile(domain:)`: since the harness domain is never registered
  with fileproviderd, `NSFileProviderManager(for:)` returns nil here by
  construction, so this test exercises the `FileManager.default.temporaryDirectory`
  fallback branch specifically — note that the manager-present branch is only
  reachable against a truly registered domain and stays covered by
  `tools/testsnap.sh` at the e2e layer, not by XCTest.

Target: DomainSession.swift comfortably past 70%; the manager-present half of
`makeScratchFile` is the one documented, intentional gap.

### P3 — `Enumerator.swift` (fixture-backed, needs two small observer test doubles)

`NSFileProviderEnumerationObserver` and `NSFileProviderChangeObserver` are
plain `NSObject`-based protocols (`FileProvider/NSFileProviderEnumerating.h`),
so two lightweight spies suffice — no framework mocking library needed:

```swift
final class EnumerationObserverSpy: NSObject, NSFileProviderEnumerationObserver {
    var enumerated: [NSFileProviderItem] = []
    var finished = false
    var error: Error?
    let expectation: XCTestExpectation
    func didEnumerateItems(_ items: [NSFileProviderItem]) { enumerated += items }
    func finishEnumerating(upTo: NSFileProviderPage?) { finished = true; expectation.fulfill() }
    func finishEnumeratingWithError(_ error: Error) { self.error = error; expectation.fulfill() }
}
```

(a `ChangeObserverSpy` analog adds `didUpdate`/`didDeleteItems`/
`finishEnumeratingChanges`). Both `enumerateItems`/`enumerateChanges` dispatch
onto `DispatchQueue.global()`, so tests drive them via `XCTestExpectation` +
`wait(for:timeout:)`, not synchronously.

- **`DirectoryEnumerator`**: non-empty directory (`didEnumerate` called once
  with the fixture's known children, then `finishEnumerating`); an empty
  directory case (assert `didEnumerate` is *not* called — the code special-cases
  `!items.isEmpty`); error path (nonexistent container id ⇒
  `finishEnumeratingWithError` with the mapped error); `enumerateChanges` is
  always a no-op (`finishEnumeratingChanges(upTo: anchor, moreComing: false)`
  regardless of anchor content — assert the anchor is echoed back unchanged).
- **`WorkingSetEnumerator`**: `enumerateItems` against `snapshotBaseline()`
  (the 3 fixture `.snapshots` folders); `enumerateChanges` against
  `snapshotChanges()` — both the empty-delta case (freshly opened, matches
  baseline) and a delta case (requires a `snapshotNow()` in test setup — same
  reset caveat as P2, so keep this one test isolated/opt-in); `currentSyncAnchor`
  returns the session's anchor, falling back to `"0"` only when
  `ext.session()` itself throws (simulate via a harness domain whose
  `DomainConfig` was removed after construction).
- **`EmptyEnumerator`**: trivial — `enumerateItems` finishes immediately with
  no items; `enumerateChanges` echoes the anchor. Two tests, ~100% coverage of
  this type for free.

Target: >70%, likely >85% since there's little branching.

### P4 — `Extension.swift` (fixture-backed, the largest gap: ~367 of the 524 lines)

Built directly on the P2/P3 harness — an `Extension` is constructed with
`Extension(domain: harnessDomain)` and its `NSFileProviderReplicatedExtension`
methods are called exactly like the system would, with hand-rolled completion
handlers captured via `XCTestExpectation`. Nothing here requires the extension
to actually be hosted by `fileproviderd`.

- **`init(domain:)`**: constructing it doesn't throw and sets up logging
  (assert `Shared.extensionLogPath` exists afterward, `#if DEBUG` logging on).
- **`session()`/`invalidate()`**: second call returns the same cached session
  (assert via `handle` equality); `invalidate()` clears the cache and cancels
  the poll timer (indirectly: a subsequent `session()` call reopens — assert
  handle differs, or add a tiny internal counter — see the visibility note
  below).
- **`item(for:)`**: `.trashContainer` ⇒ immediate `noSuchItem` (no FFI call);
  a real fixture id ⇒ the mapped `Item`; a bogus id ⇒ mapped `not-found` error.
- **`fetchContents(for:)`**: byte-for-byte against `source/README.txt` and
  against `media/bigasset.bin` (whole-file — exercises the progress
  bookkeeping, incl. the "empty file completes 1/1" special case using
  `source/empty.txt`).
- **`fetchPartialContents(...)`**: the alignment math is the interesting
  branch coverage here — assert the returned `NSRange` for: a range already
  aligned; a range needing outward rounding on both ends; a range whose
  rounded-up end exceeds file size (clamped); an alignment of 1 (no-op
  rounding). Byte-compare the fetched region against the source file at the
  *aligned* offsets, not the originally requested ones.
- **`makeItem(_:)`**: `readOnlyDomain` reflects the harness domain's
  `DomainConfig.readOnly` (test both true and false via two harness domains).
- **`createItem`/`modifyItem`/`deleteItem`**: full round trip on the harness
  domain (create a file, assert `isUploaded == false`; modify its content,
  assert dirty persists with a bumped version; delete it, assert a subsequent
  `item(for:)` on its id throws `noSuchItem`); rename/reparent via
  `modifyItem`'s `changedFields` branches (`.filename`, `.parentItemIdentifier`,
  `.contents` each tested independently since they're independent `if`s in the
  implementation).
- **`performAction`**: `FetchNow` (asserts `pollAndRefresh()` runs without
  throwing — the harness domain has no registered `NSFileProviderManager`, so
  `signalEnumerator` silently no-ops, which is fine, it's still exercising the
  poll/error-handling code); `PutBack` on a `snap:`-id item from `.snapshots`;
  `SnapshotNow` (real-manifest caveat, same as P2 — one opt-in test); an
  unknown action identifier ⇒ `NSFeatureUnsupportedError`.
- **`enumerator(for:)`**: dispatch to `WorkingSetEnumerator` for `.workingSet`,
  `EmptyEnumerator` for `.trashContainer`, `DirectoryEnumerator` otherwise —
  three trivial assertions on the returned type.
- **`mapError`**: already covered in P1.

**Testability note — `handleGoEvent`**: currently `private`. Recommend
widening to `internal` (package-visible, no behavior change, matches how
`storeID`/`fpID` are already `static` and directly testable) so tests can call
`ext.handleGoEvent(json:)` with synthetic `"snapshot.started"`,
`"snapshot.completed"`, `"conflict.detected"`, and unknown-kind JSON strings
directly, instead of routing through the global `KopiaFFI.eventHandler`
closure (process-global state that's awkward to isolate across parallel
tests). This is the one source change in this whole proposal outside of adding
`Rebase`-style Go seams — call it out for explicit sign-off since the
"OVERRIDE any default behavior" instructions in this repo's CLAUDE.md-equivalent
(design.md §11 preamble) ask every implementation prompt to flag such changes
rather than assume them.

Target: 70% is very reachable given the size of the mutation/read/enumerator
surface above; the ceiling this proposal *doesn't* try to reach is
`handleGoEvent`'s actual Finder-signaling effect (needs a truly registered
domain — stays `tools/testsnap.sh`'s job) and the poll-timer's 15-minute firing
(never unit-test a real 15-minute timer; assert `startPollTimerLocked()`
doesn't schedule twice and leave the actual fire-cadence to code review).

## 5. Open questions — app target (`KopiaBrowser/`)

`design.md` §9.3 only ever describes `KopiaExtension.framework` as
"unit-testable ... fruitbasket's stated reason for the framework split" — the
app target was never scoped for XCTest. The user's "every .swift file" ask is
broader than the original design intent, so this needs explicit sign-off
rather than silent assumption:

### Q1 — Add a `KopiaBrowserTests` target?

There is currently no test target for `KopiaBrowser` at all — reaching 70% on
`DomainModel.swift` (475 lines of real logic: token decode, import gating,
switch-confirmation state machine) requires adding one (Xcode "unit test
bundle" with Host Application = `KopiaBrowser.app`, `@testable import
KopiaBrowser`, project.pbxproj surgery analogous to the existing
`KopiaExtensionTests` target).

- **Recommend: yes, for `DomainModel.swift` only.** It's the one file in the
  app target with logic dense enough to be worth it. Candidates for its own
  fixture-backed tests (same harness/reset caveats as §3–4, since it also
  calls `KopiaFFI`/`CredentialStore` directly):
  - `decodeToken(_:)` — pure static function, no FFI: valid token round-trip,
    malformed base64, missing `version`/`storage`/`password` keys, empty
    password. Highest ROI in the whole app target, zero infra cost.
  - `connect`/`importConfig`/`importToken`/`finishImport` against the P0
    fixture (mirrors `ConnectionTests.swift`): success path sets
    `statusMessage` and stores a password; each failure branch (no app-group
    container — hard to force, note as gap; bad JSON; missing/short
    `caching` sizes triggering the 5 GB default — see Q2).
  - `gateImport`/`requestImportToken`/`requestImportConfig`/`confirmSwitch`/
    `cancelSwitch`: the `PendingSwitch` state machine is pure control flow
    over `domains.isEmpty` — testable without any FFI at all by seeding
    `model.domains` directly.
- **Recommend: exclude `ContentView.swift`.** It's declarative SwiftUI layout
  with no branching logic beyond what's already exercised indirectly through
  `DomainModel`; meaningfully testing it needs a UI-testing or snapshot-testing
  dependency (e.g. ViewInspector) this project doesn't have, for low
  bug-catching value. If the 70% floor is meant to be literal per-file with no
  exceptions, flag this file specifically for a scope call.
- **Recommend: small testability refactor for `KopiaBrowserApp.swift`.**
  Its scripting-hook dispatch (`--reset-domains`, `--poll-now`,
  `--import-descriptor`, `--add-test-domain`) currently runs inline in
  `init()` gated on `CommandLine.arguments`, which is fixed per-process and so
  can't be varied between test cases. Extracting it into an internal
  `static func applyScriptingHooks(_ args: [String], model: DomainModel)`
  called from `init()` with `CommandLine.arguments` lets tests call it
  directly with synthetic arrays. Behavior-preserving, same spirit as the
  `handleGoEvent` visibility change in P4.

### Q2 — Extract the cache-size-defaulting logic as a pure helper?

`finishImport`'s inline defaulting of `maxCacheSize`/`maxMetadataCacheSize` to
5 GB when absent/zero (the fix for the "cache dir with zero size ⇒ SIGSEGV on
first blob fetch" bug documented in its own comment) is exactly the kind of
branchy-but-pure logic that's cheap to isolate:
`static func withDefaultedCacheSizes(_ caching: [String: Any]) -> [String: Any]`.
Recommend extracting it — a two-line change, and it turns a fixture-dependent
test into a fixture-free one.

### Q3 — Do `addDomain`/`removeDomain`/`refresh`/`removeDomains` count toward 70%?

These call real `NSFileProviderManager.add/remove/signalEnumerator` — system
APIs that only do something observable against a domain actually registered
with `fileproviderd` (which requires the one-time manual "enable extension"
step in `runbook.md` §0, i.e. an environment precondition XCTest can't set up
itself). Two options:

- **(a)** Exercise them against the same live `"KopiaTest"` domain
  `tools/e2e.sh`/`testsnap.sh` already assume is enabled, with an
  `XCTSkip`-if-not-enabled guard mirroring `ConnectionTests.requireTestRepo()`.
  This makes these specific tests environment-dependent (not run in a fresh
  checkout / plain CI), same tier as `testsnap.sh accept` already is.
- **(b)** Leave them uncovered by XCTest and documented as e2e-covered
  (`tools/e2e.sh` already exercises `addDomain`/`removeDomain` transitively via
  `--add-test-domain` and the app UI's Remove button).

Recommend **(a)**, since it's a small addition once the P4 harness exists and
these methods hold real error-handling branches (`error` vs success) worth
line coverage — but this is a genuine judgment call the user should make
before a target is built for it.

## 6. Go-side state introspection (separate, deferred step)

The user's brief asked to flag any Go additions needed for Swift-side test
introspection, to be implemented as their own separate step rather than
bundled into the Swift work above. One concrete candidate surfaced by this
survey:

- **`stats.get` real aggregation.** `runbook.md` §5 documents this FFI op as a
  **placeholder that returns no aggregates today** — the only way to verify
  e.g. "partial fetch only reads aligned ranges, never the whole file" (the F4
  fetchPartialContents acceptance criterion) is `tools/statsview.sh`
  log-scraping, which is a shell-level check, not something an XCTest can
  assert on in-process. None of the P1–P4 Swift tests above *require* this —
  `fetchPartialContents`'s own return values (the clamped `NSRange`, the byte
  content) are directly assertable without stats — but if the user wants an
  in-process Swift assertion of *actual fetch counts/bytes* (stronger than
  "the range math looks right"), that needs `stats.get` implemented for real
  in Go first. Proposed as its own follow-up, not part of reaching 70%.

No other Go addition looks necessary: every Swift-side test above is either
pure Swift logic or drives existing, already-implemented `kfp_call` ops
against the existing P0 fixture.

## 7. Sequencing summary

1. **P1** (pure mapping — `Item`, `mapError`, `SharedConstants`,
   `CredentialStore`, `KopiaFFI` remainder): no new infra, do first.
2. **P2** (`TestDomainHarness` + `DomainSession.swift`): the one piece of new
   shared infrastructure everything after it depends on.
3. **P3** (`Enumerator.swift` + the two observer spies).
4. **P4** (`Extension.swift`), including the `handleGoEvent` visibility
   change — flagged for sign-off, not assumed.
5. **Decide Q1–Q3** before touching the app target at all; only then build
   `KopiaBrowserTests` (Q1) and the two small extractions (Q1's
   `applyScriptingHooks`, Q2's `withDefaultedCacheSizes`).
6. **Separately**, if wanted: real `stats.get` aggregation (§6) — its own Go
   change, its own commit, not gating any of 1–5.

Run `make test-swift-html` after each stage lands to check per-file numbers
against the 70% floor before moving to the next stage.
