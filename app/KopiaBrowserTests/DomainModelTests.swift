// DomainModel.swift (prompts/design.md §4) and KopiaBrowserApp's scripting-hook
// dispatch, hosted in the KopiaBrowser app (TEST_HOST/BUNDLE_LOADER — see
// prompts/026-swift-test-coverage-70-percent.md §5 Q1). Scope deliberately follows the proposal's
// recommendations:
//
// - decodeToken and withDefaultedCacheSizes are pure static functions: tested
//   directly, no FFI/app-group state involved.
// - gateImport/requestImportToken/confirmSwitch/cancelSwitch are tested using
//   a deliberately MALFORMED token, so importToken() fails at decodeToken()
//   and returns before ever reaching KopiaFFI — this exercises the
//   PendingSwitch state machine's branching without touching the real
//   attached repository.
// - addDomain/removeDomain are covered through DomainModel.registry, a
//   DomainRegistry seam (prompts/092) replaced here with a recording fake, so
//   no real, persistent FileProvider domain is ever registered by these
//   tests (the original reason they were left to tools/e2e.sh).
// - refresh and reloadExtension (prompts/025-graceful-restart-path.md) ARE covered, run
//   against a "ghost" DomainConfig (an id never registered via
//   NSFileProviderManager.add). NOTE: an earlier version of this file assumed
//   that was inert because these methods never call .add/.remove themselves —
//   false in practice: fileproviderd was observed (prompts/004-stray-ghost-domain.md)
//   speculatively creating a real, permanently-broken domain registration
//   (a stray `KopiaBrowser-Ghost` in ~/Library/CloudStorage) just from being
//   asked about a plausible-looking, never-added domain identifier via
//   NSFileProviderManager(for:)/.signalEnumerator/.disconnect. Both tests
//   below now use a unique displayName per run and NSFileProviderManager.remove
//   in a defer to clean up whatever fileproviderd may have speculatively
//   registered. The assertion itself is unchanged: eventually report
//   *something* (success, failure, or no-manager) rather than silently
//   hanging.
// - ContentView.swift is not covered (declarative SwiftUI layout, no unit
//   testing infra in this project — proposal Q1).

import FileProvider
import KopiaExtension
import XCTest
@testable import KopiaBrowser

final class DomainModelTests: XCTestCase {
    private func base64url(_ dict: [String: Any]) -> String {
        let data = try! JSONSerialization.data(withJSONObject: dict)
        return data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    // MARK: decodeToken

    @MainActor
    func testDecodeTokenValidRoundTrip() {
        let token = base64url(["version": "1", "storage": ["type": "filesystem"], "password": "s3cr3t"])
        let decoded = DomainModel.decodeToken(token)
        XCTAssertEqual(decoded?.password, "s3cr3t")
        XCTAssertEqual(decoded?.storage["type"] as? String, "filesystem")
    }

    @MainActor
    func testDecodeTokenRejectsMalformedBase64() {
        XCTAssertNil(DomainModel.decodeToken("not-valid-base64!!! ***"))
    }

    @MainActor
    func testDecodeTokenRejectsNonJSONPayload() {
        let notJSON = Data("hello world".utf8).base64EncodedString()
        XCTAssertNil(DomainModel.decodeToken(notJSON))
    }

    @MainActor
    func testDecodeTokenRejectsMissingVersion() {
        let token = base64url(["storage": ["type": "filesystem"], "password": "s3cr3t"])
        XCTAssertNil(DomainModel.decodeToken(token))
    }

    @MainActor
    func testDecodeTokenRejectsWrongVersion() {
        let token = base64url(["version": "2", "storage": ["type": "filesystem"], "password": "s3cr3t"])
        XCTAssertNil(DomainModel.decodeToken(token))
    }

    @MainActor
    func testDecodeTokenRejectsMissingStorage() {
        let token = base64url(["version": "1", "password": "s3cr3t"])
        XCTAssertNil(DomainModel.decodeToken(token))
    }

    @MainActor
    func testDecodeTokenRejectsEmptyPassword() {
        let token = base64url(["version": "1", "storage": ["type": "filesystem"], "password": ""])
        XCTAssertNil(DomainModel.decodeToken(token))
    }

    // MARK: withDefaultedCacheSizes

    @MainActor
    func testWithDefaultedCacheSizesFillsInMissingSizes() {
        let result = DomainModel.withDefaultedCacheSizes([:])
        XCTAssertEqual(result["maxCacheSize"] as? Int, 5_242_880_000)
        XCTAssertEqual(result["maxMetadataCacheSize"] as? Int, 5_242_880_000)
    }

    @MainActor
    func testWithDefaultedCacheSizesPreservesExistingPositiveValues() {
        let result = DomainModel.withDefaultedCacheSizes(["maxCacheSize": 42, "maxMetadataCacheSize": 99])
        XCTAssertEqual(result["maxCacheSize"] as? Int, 42)
        XCTAssertEqual(result["maxMetadataCacheSize"] as? Int, 99)
    }

    @MainActor
    func testWithDefaultedCacheSizesReplacesZeroOrNegativeValues() {
        let result = DomainModel.withDefaultedCacheSizes(["maxCacheSize": 0, "maxMetadataCacheSize": -1])
        XCTAssertEqual(result["maxCacheSize"] as? Int, 5_242_880_000)
        XCTAssertEqual(result["maxMetadataCacheSize"] as? Int, 5_242_880_000)
    }

    @MainActor
    func testWithDefaultedCacheSizesNeverTouchesCacheDirectory() {
        let result = DomainModel.withDefaultedCacheSizes(["cacheDirectory": "/some/path"])
        XCTAssertEqual(result["cacheDirectory"] as? String, "/some/path")
    }

    // MARK: PendingSwitch state machine (gateImport / confirmSwitch / cancelSwitch)

    @MainActor
    func testRequestImportAppliesImmediatelyWhenNoDomainsExist() {
        let model = DomainModel()
        model.domains = []

        model.requestImportToken("not-a-valid-token", source: "src", displayName: "New", readOnly: false)

        XCTAssertNil(model.pendingSwitch, "with no existing domains, gateImport applies immediately rather than gating")
        XCTAssertTrue(model.statusMessage.contains("could not decode token"),
                      "the malformed token must fail at decodeToken, before any FFI call")
    }

    @MainActor
    func testRequestImportGatesBehindPendingSwitchWhenDomainsExist() {
        let model = DomainModel()
        model.domains = [DomainConfig(id: "existing-1", displayName: "Existing", source: "test@x:/y", readOnly: false)]

        model.requestImportConfig(fromPath: "/nonexistent", source: "src", password: "pw",
                                  displayName: "New Repo", readOnly: false)

        let pending = try? XCTUnwrap(model.pendingSwitch)
        XCTAssertEqual(pending?.newRepoName, "New Repo")
        XCTAssertEqual(pending?.existing.map(\.id), ["existing-1"])
    }

    @MainActor
    func testCancelSwitchClearsPendingSwitchAndSetsStatus() {
        let model = DomainModel()
        model.domains = [DomainConfig(id: "existing-1", displayName: "Existing", source: "test@x:/y", readOnly: false)]
        model.requestImportToken("not-a-valid-token", source: "src", displayName: "New", readOnly: false)
        XCTAssertNotNil(model.pendingSwitch)

        model.cancelSwitch()

        XCTAssertNil(model.pendingSwitch)
        XCTAssertEqual(model.statusMessage, "switch cancelled — current repository unchanged")
    }

    @MainActor
    func testConfirmSwitchClearsPendingSwitchSynchronously() {
        let model = DomainModel()
        model.domains = [DomainConfig(id: "existing-1", displayName: "Existing", source: "test@x:/y", readOnly: false)]
        model.requestImportToken("not-a-valid-token", source: "src", displayName: "New", readOnly: false)
        XCTAssertNotNil(model.pendingSwitch)

        // confirmSwitch clears pendingSwitch synchronously before kicking off
        // the (async) domain removal; that removal targets a DomainConfig
        // that was never actually registered via NSFileProviderManager.add, so
        // it will fail and abort the switch rather than reaching apply() —
        // this test only asserts the synchronous half, to stay deterministic.
        model.confirmSwitch()

        XCTAssertNil(model.pendingSwitch)
    }

    // MARK: KopiaBrowserApp.applyScriptingHooks (extracted for testability)

    @MainActor
    func testApplyScriptingHooksWithNoMatchingArgsIsANoOp() {
        let before = DomainConfig.loadAll().count
        KopiaBrowserApp.applyScriptingHooks([])
        XCTAssertEqual(DomainConfig.loadAll().count, before)
    }

    // MARK: connect / cancelConnect (fixture-backed; safe — never adds a domain)

    private func requireFixture() throws {
        if !FileManager.default.fileExists(atPath: "/tmp/kopiabrowser-testrepo/.complete") {
            throw XCTSkip("test repository not present; run tools/mkrepo.sh first")
        }
    }

    @MainActor
    func testConnectAgainstFixtureRepoSucceeds() throws {
        try requireFixture()
        let model = DomainModel()

        model.connect(storagePath: "/tmp/kopiabrowser-testrepo/repo", password: "test-password")

        XCTAssertTrue(model.statusMessage.hasPrefix("connected:"), model.statusMessage)
    }

    @MainActor
    func testCancelConnectClearsProgressAndSetsStatus() {
        let model = DomainModel()
        model.connectProgress = DomainModel.ConnectProgress(stage: "Connecting…", requestId: "swifttest-fake-request")

        model.cancelConnect()

        XCTAssertNil(model.connectProgress)
        XCTAssertEqual(model.statusMessage, "connect cancelled")
    }

    // MARK: importConfig -> finishImport -> validateAndAddDomain (fixture-backed)

    /// A deliberately-failing validate (bad password, unknown source) so the
    /// chain exercises importConfig/finishImport/validateAndAddDomain's setup
    /// and error-handling code WITHOUT ever reaching addDomain — this project
    /// keeps real NSFileProviderManager registration (Q3) out of automated
    /// tests (see this file's header comment).
    @MainActor
    func testImportConfigFinishImportAndValidateFailurePathNeverAddsADomain() async throws {
        try requireFixture()
        let model = DomainModel()
        model.domains = []

        let configPath = FileManager.default.temporaryDirectory.appendingPathComponent("swifttest-\(UUID().uuidString).json")
        let configJSON: [String: Any] = ["storage": ["type": "filesystem",
                                                      "config": ["path": "/tmp/kopiabrowser-testrepo/repo"]]]
        try JSONSerialization.data(withJSONObject: configJSON).write(to: configPath)
        defer { try? FileManager.default.removeItem(at: configPath) }

        let displayName = "swifttest-import-\(UUID().uuidString)"
        let ok = model.importConfig(fromPath: configPath.path, source: "nobody@nowhere:/does/not/exist",
                                    password: "wrong-password", displayName: displayName, readOnly: false)
        XCTAssertTrue(ok, "importConfig itself succeeds at kicking off validation; the failure surfaces async")

        for _ in 0..<50 where model.connectProgress != nil {
            try await Task.sleep(nanoseconds: 100_000_000)
        }

        XCTAssertNil(model.connectProgress)
        XCTAssertTrue(model.statusMessage.hasPrefix("connect failed:"), model.statusMessage)
        XCTAssertFalse(model.domains.contains { $0.displayName == displayName },
                       "a failed validate must never add a domain")
    }

    /// Cleans up whatever fileproviderd may have speculatively registered for
    /// `config` (prompts/004-stray-ghost-domain.md) — mirrors DomainModel's own domain
    /// construction so it targets the exact same identifier. It must AWAIT the
    /// removal: fileproviderd registers the ghost asynchronously and the test
    /// process may exit first, which is how every test run used to leave a stale
    /// `swifttest-*` domain (and a leftover Provider) behind.
    private func removeGhost(_ config: DomainConfig) async {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        // give the speculative registration a moment to land, then remove — twice,
        // since the first attempt can still race it.
        for _ in 0..<2 {
            try? await Task.sleep(nanoseconds: 500_000_000)

            let done = expectation(description: "remove ghost \(config.id)")
            NSFileProviderManager.remove(domain) { _ in done.fulfill() }
            await fulfillment(of: [done], timeout: 5)
        }
    }

    // MARK: refresh (never registers or removes a domain itself, but see the
    // header comment — fileproviderd can still speculatively create one)

    @MainActor
    func testRefreshOnNeverRegisteredDomainEventuallySetsStatusMessage() async throws {
        let model = DomainModel()
        let config = DomainConfig(id: "swifttest-refresh-\(UUID().uuidString)",
                                  displayName: "swifttest-refresh-ghost-\(UUID().uuidString)",
                                  source: "test@x:/y", readOnly: false)
        addTeardownBlock { await self.removeGhost(config) }

        model.refresh(config)

        for _ in 0..<50 where model.statusMessage.isEmpty {
            try await Task.sleep(nanoseconds: 100_000_000)
        }

        XCTAssertFalse(model.statusMessage.isEmpty,
                       "refresh must report something — success, failure, or no-manager — never silently do nothing")
    }

    // MARK: reloadExtension (prompts/025-graceful-restart-path.md; never registers or
    // removes a domain itself, but see the header comment)

    @MainActor
    func testReloadExtensionOnNeverRegisteredDomainEventuallySetsStatusMessage() async throws {
        let model = DomainModel()
        let config = DomainConfig(id: "swifttest-reload-\(UUID().uuidString)",
                                  displayName: "swifttest-reload-ghost-\(UUID().uuidString)",
                                  source: "test@x:/y", readOnly: false)
        addTeardownBlock { await self.removeGhost(config) }

        model.reloadExtension(config)

        for _ in 0..<50 where model.statusMessage.isEmpty {
            try await Task.sleep(nanoseconds: 100_000_000)
        }

        XCTAssertFalse(model.statusMessage.isEmpty,
                       "reloadExtension must report something — success, failure, or no-manager — never silently do nothing")
    }

    // MARK: canMountSubpath (prompts/091 Task 3/5)
    //
    // Pure logic over model.domains — unlike addDomain/removeDomain (see
    // header comment), it never touches NSFileProviderManager, so these
    // tests populate `domains` directly rather than going through the real
    // registration path.

    @MainActor
    func testCanMountSubpathAllowsDisjointSiblings() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/B")
        XCTAssertTrue(result.ok)
        XCTAssertNil(result.reason)
    }

    @MainActor
    func testCanMountSubpathRejectsExactDuplicate() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertFalse(result.ok)
        XCTAssertNotNil(result.reason)
    }

    @MainActor
    func testCanMountSubpathRejectsAncestorOfExisting() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A/deep")]

        // "foo/A" contains the existing "foo/A/deep" — must be rejected in
        // this direction too, not just descendant-of-existing.
        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertFalse(result.ok)
    }

    @MainActor
    func testCanMountSubpathRejectsDescendantOfExisting() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertFalse(result.ok)
    }

    @MainActor
    func testCanMountSubpathDoesNotSpuriouslyMatchSiblingPrefix() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A")]

        // "foo/A" must not be treated as a path-segment prefix of "foo/AB" —
        // a raw string-prefix bug this segment-wise check must avoid.
        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/AB")
        XCTAssertTrue(result.ok, "foo/AB must not spuriously overlap foo/A: \(result.reason ?? "")")
    }

    @MainActor
    func testCanMountSubpathRejectsFullSourceWhenSubpathDomainExists() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil)
        XCTAssertFalse(result.ok)
    }

    @MainActor
    func testCanMountSubpathRejectsSubpathWhenFullSourceDomainExists() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Whole", source: "test@x:/y", subpath: nil)]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertFalse(result.ok)
    }

    @MainActor
    func testCanMountSubpathIgnoresDomainsOfOtherSources() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/other", subpath: "foo/A")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertTrue(result.ok, "a same-named subpath on a different source must never overlap")
    }

    @MainActor
    func testCanMountSubpathAllowsFirstFullSourceDomain() {
        let model = DomainModel()
        model.domains = []

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil)
        XCTAssertTrue(result.ok)
    }

    // MARK: overlap applies only between domains that commit (prompts/125)

    @MainActor
    func testCanMountPinnedBesideLiveFullSource() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Live", source: "test@x:/y")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil, readOnly: true,
                                           pinnedManifestID: "m1")
        XCTAssertTrue(result.ok, result.reason ?? "")
    }

    @MainActor
    func testCanMountTwoPinnedOfOneSource() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Old", source: "test@x:/y", readOnly: true,
                                      pinnedManifestID: "m1")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil, readOnly: true,
                                           pinnedManifestID: "m2")
        XCTAssertTrue(result.ok, result.reason ?? "")
    }

    @MainActor
    func testCanMountPinnedBesideRWSlices() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo/A"),
                         DomainConfig(displayName: "B", source: "test@x:/y", subpath: "foo/B")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil, readOnly: true,
                                           pinnedManifestID: "m1")
        XCTAssertTrue(result.ok, result.reason ?? "")
    }

    @MainActor
    func testCanMountRWFullSourceBesidePinned() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Old", source: "test@x:/y", readOnly: true,
                                      pinnedManifestID: "m1")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: nil)
        XCTAssertTrue(result.ok, result.reason ?? "")
    }

    @MainActor
    func testCanMountRWSliceBesidePinnedFullSource() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Old", source: "test@x:/y", readOnly: true,
                                      pinnedManifestID: "m1")]

        let result = model.canMountSubpath(source: "test@x:/y", subpath: "foo/A")
        XCTAssertTrue(result.ok, "the picker's r/w slice must not be blocked by a pinned domain")
    }

    @MainActor
    func testCanMountLiveReadOnlyBesideRWOfSamePath() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Live", source: "test@x:/y"),
                         DomainConfig(displayName: "A", source: "test@x:/z", subpath: "foo/A")]

        XCTAssertTrue(model.canMountSubpath(source: "test@x:/y", subpath: nil, readOnly: true).ok,
                      "a live r/o full-source domain may sit beside the r/w one")
        XCTAssertTrue(model.canMountSubpath(source: "test@x:/y", subpath: "foo/A", readOnly: true).ok,
                      "a live r/o slice inside a r/w full-source domain is allowed")
        XCTAssertTrue(model.canMountSubpath(source: "test@x:/z", subpath: "foo/A", readOnly: true).ok,
                      "a live r/o slice of the same path as a r/w slice is allowed")
    }

    @MainActor
    func testCanMountRWBesideLiveReadOnlySlice() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "RO", source: "test@x:/y", readOnly: true, subpath: "foo")]

        XCTAssertTrue(model.canMountSubpath(source: "test@x:/y", subpath: "foo").ok)
        XCTAssertTrue(model.canMountSubpath(source: "test@x:/y", subpath: nil).ok)
    }

    @MainActor
    func testRWOverlapStillRejectedWithReadOnlyDomainsPresent() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "Old", source: "test@x:/y", readOnly: true,
                                      pinnedManifestID: "m1"),
                         DomainConfig(displayName: "A", source: "test@x:/y", subpath: "foo")]

        XCTAssertFalse(model.canMountSubpath(source: "test@x:/y", subpath: "foo/bar").ok)
        XCTAssertFalse(model.canMountSubpath(source: "test@x:/y", subpath: nil).ok)
    }

    // MARK: addDomain/removeDomain via the DomainRegistry seam (prompts/092)

    private final class FakeRegistry: DomainRegistry {
        var added: [NSFileProviderDomain] = []
        var removed: [NSFileProviderDomain] = []
        var addError: Error?
        var removeError: Error?

        func add(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void) {
            added.append(domain)
            completion(addError)
        }

        func remove(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void) {
            removed.append(domain)
            completion(removeError)
        }
    }

    private let sliceSource = "test@x:/y"

    /// A model wired to a fake registry and an empty (test-suite) config store.
    @MainActor
    private func makeModel() -> (DomainModel, FakeRegistry) {
        let fake = FakeRegistry()
        let model = DomainModel()
        model.registry = fake
        model.domains = []
        DomainConfig.saveAll([], intentionalClear: true)

        addTeardownBlock { DomainConfig.saveAll([], intentionalClear: true) }

        return (model, fake)
    }

    /// addDomain/removeDomain finish on the main actor via a Task hop.
    private func settle() async throws {
        try await Task.sleep(nanoseconds: 100_000_000)
    }

    @MainActor
    func testAddSubpathDomainRegistersAndPersistsSubpath() async throws {
        let (model, fake) = makeModel()

        model.addDomain(displayName: "lifestages", source: sliceSource, readOnly: false, subpath: "lifestages")
        try await settle()

        XCTAssertEqual(fake.added.count, 1)
        XCTAssertEqual(model.domains.count, 1)
        XCTAssertEqual(model.domains.first?.subpath, "lifestages")
        XCTAssertEqual(model.domains.first?.source, sliceSource)
        XCTAssertEqual(fake.added.first?.identifier.rawValue, model.domains.first?.id,
                       "the registered domain must be the one whose config carries the subpath")

        let persisted = DomainConfig.loadAll()
        XCTAssertEqual(persisted.count, 1)
        XCTAssertEqual(persisted.first?.subpath, "lifestages",
                       "the extension reads DomainConfig.subpath from here to scope repo.open")
    }

    @MainActor
    func testAddDisjointSubpathDomainsBothRegister() async throws {
        let (model, fake) = makeModel()

        model.addDomain(displayName: "photos", source: sliceSource, readOnly: false, subpath: "media/photos")
        model.addDomain(displayName: "docs", source: sliceSource, readOnly: false, subpath: "docs")
        try await settle()

        XCTAssertEqual(fake.added.count, 2)
        XCTAssertEqual(Set(model.domains.compactMap(\.subpath)), ["media/photos", "docs"])
        XCTAssertEqual(Set(DomainConfig.loadAll().compactMap(\.subpath)), ["media/photos", "docs"])
    }

    @MainActor
    func testAddOverlappingSubpathIsRejectedWithoutRegistering() async throws {
        let (model, fake) = makeModel()
        model.domains = [DomainConfig(displayName: "A", source: sliceSource, subpath: "foo")]

        model.addDomain(displayName: "nested", source: sliceSource, readOnly: false, subpath: "foo/bar")
        try await settle()

        XCTAssertTrue(fake.added.isEmpty, "an overlapping slice must never reach fileproviderd")
        XCTAssertEqual(model.domains.count, 1)
        XCTAssertTrue(model.statusMessage.contains("cannot add"), model.statusMessage)
    }

    @MainActor
    func testAddFullSourceRejectedWhenASubpathDomainExists() async throws {
        let (model, fake) = makeModel()
        model.domains = [DomainConfig(displayName: "A", source: sliceSource, subpath: "foo")]

        model.addDomain(displayName: "whole", source: sliceSource, readOnly: false)
        try await settle()

        XCTAssertTrue(fake.added.isEmpty)
        XCTAssertEqual(model.domains.count, 1)
    }

    @MainActor
    func testAddRestoreDomainBesideLiveRWDomainRegisters() async throws {
        let (model, fake) = makeModel()
        model.domains = [DomainConfig(displayName: "Live", source: sliceSource)]

        model.addRestoreDomain(displayName: "Live @ then", source: sliceSource, manifestID: "m1")
        model.addRestoreDomain(displayName: "Live @ earlier", source: sliceSource, manifestID: "m2")
        try await settle()

        XCTAssertEqual(fake.added.count, 2, model.statusMessage)
        XCTAssertEqual(Set(model.domains.compactMap(\.pinnedManifestID)), ["m1", "m2"])
    }

    @MainActor
    func testAddReadOnlySliceOverlappingRWSliceRegisters() async throws {
        let (model, fake) = makeModel()
        model.domains = [DomainConfig(displayName: "A", source: sliceSource, subpath: "foo")]

        model.addDomain(displayName: "A (r/o)", source: sliceSource, readOnly: true, subpath: "foo")
        try await settle()

        XCTAssertEqual(fake.added.count, 1, model.statusMessage)
        XCTAssertEqual(model.domains.count, 2)
    }

    @MainActor
    func testAddExactDuplicateSubpathIsANoOp() async throws {
        let (model, fake) = makeModel()

        model.addDomain(displayName: "A", source: sliceSource, readOnly: false, subpath: "foo")
        try await settle()
        model.addDomain(displayName: "A again", source: sliceSource, readOnly: false, subpath: "foo")
        try await settle()

        XCTAssertEqual(fake.added.count, 1)
        XCTAssertEqual(model.domains.count, 1)
        XCTAssertTrue(model.statusMessage.contains("already mounted"), model.statusMessage)
    }

    /// prompts/142: two pins of one source whose snapshots share a minute
    /// get the same picker name; fileproviderd refuses a duplicate display
    /// name, so the second is suffixed and both register.
    @MainActor
    func testAddTwoPinsWithTheSameNameRegistersBoth() async throws {
        let (model, fake) = makeModel()

        model.addRestoreDomain(displayName: "src @ 13 Nov 2026 at 13:41", source: sliceSource, manifestID: "m1")
        try await settle()
        model.addRestoreDomain(displayName: "src @ 13 Nov 2026 at 13:41", source: sliceSource, manifestID: "m2")
        try await settle()

        XCTAssertEqual(fake.added.count, 2, model.statusMessage)
        XCTAssertEqual(model.domains.map(\.displayName), ["src @ 13 Nov 2026 at 13:41", "src @ 13 Nov 2026 at 13:41-2"])
        XCTAssertEqual(Set(model.domains.map(\.id)).count, 2)
    }

    /// prompts/172: every new domain says it has no trash to sync, so Move
    /// to Trash moves the item to the user's Trash (a delete here) instead
    /// of failing with "the volume doesn't have one" (Cocoa 3328).
    @MainActor
    func testAddedDomainsDoNotSyncTrash() async throws {
        let (model, fake) = makeModel()

        model.addDomain(displayName: "A", source: sliceSource, readOnly: false, subpath: "foo")
        try await settle()
        model.addRestoreDomain(displayName: "src @ pin", source: sliceSource, manifestID: "m1")
        try await settle()

        XCTAssertEqual(fake.added.count, 2, model.statusMessage)
        for d in fake.added {
            XCTAssertFalse(d.supportsSyncingTrash, d.displayName)
        }
    }

    func testUniqueDisplayName() {
        XCTAssertEqual(DomainModel.uniqueDisplayName("A", taken: []), "A")
        XCTAssertEqual(DomainModel.uniqueDisplayName("A", taken: ["A"]), "A-2")
        XCTAssertEqual(DomainModel.uniqueDisplayName("A", taken: ["A", "A-2", "A-3"]), "A-4")
    }

    @MainActor
    func testAddDomainRegistrationFailureLeavesNoConfig() async throws {
        let (model, fake) = makeModel()
        fake.addError = NSError(domain: "test", code: 1, userInfo: [NSLocalizedDescriptionKey: "boom"])

        model.addDomain(displayName: "A", source: sliceSource, readOnly: false, subpath: "foo")
        try await settle()

        XCTAssertTrue(model.domains.isEmpty, "a failed registration must not leave a phantom config behind")
        XCTAssertTrue(DomainConfig.loadAll().isEmpty)
        XCTAssertTrue(model.statusMessage.contains("add domain failed"), model.statusMessage)
    }

    @MainActor
    func testAddFullSourceDomainStillWorksWithNoSubpath() async throws {
        let (model, fake) = makeModel()

        model.addDomain(displayName: "whole", source: sliceSource, readOnly: true)
        try await settle()

        XCTAssertEqual(fake.added.count, 1)
        XCTAssertNil(model.domains.first?.subpath)
        XCTAssertEqual(model.domains.first?.readOnly, true)
    }

    @MainActor
    func testRemoveSubpathDomainUnregistersAndForgetsIt() async throws {
        let (model, fake) = makeModel()
        model.addDomain(displayName: "lifestages", source: sliceSource, readOnly: false, subpath: "lifestages")
        try await settle()

        let config = try XCTUnwrap(model.domains.first)
        model.removeDomain(config)
        try await settle()

        XCTAssertEqual(fake.removed.map(\.identifier.rawValue), [config.id])
        XCTAssertTrue(model.domains.isEmpty)
        XCTAssertTrue(DomainConfig.loadAll().isEmpty)
        XCTAssertTrue(model.statusMessage.contains("removed"), model.statusMessage)
    }

    @MainActor
    func testRemoveFailureKeepsTheDomainConfig() async throws {
        let (model, fake) = makeModel()
        model.addDomain(displayName: "lifestages", source: sliceSource, readOnly: false, subpath: "lifestages")
        try await settle()

        fake.removeError = NSError(domain: "test", code: 2, userInfo: [NSLocalizedDescriptionKey: "busy"])
        model.removeDomain(try XCTUnwrap(model.domains.first))
        try await settle()

        XCTAssertEqual(model.domains.count, 1, "a failed unregister must keep the config so the user can retry")
        XCTAssertTrue(model.statusMessage.contains("remove failed"), model.statusMessage)
    }

    // MARK: FileRootedPutBack.relativePath (prompts/061)

    func testRelativePathOfDescendant() {
        let rel = FileRootedPutBack.relativePath(of: URL(fileURLWithPath: "/mnt/root/a/b"),
                                                 under: URL(fileURLWithPath: "/mnt/root"))
        XCTAssertEqual(rel, "a/b")
    }

    func testRelativePathOfRootItselfIsEmpty() {
        let rel = FileRootedPutBack.relativePath(of: URL(fileURLWithPath: "/mnt/root/"),
                                                 under: URL(fileURLWithPath: "/mnt/root"))
        XCTAssertEqual(rel, "")
    }

    func testRelativePathOutsideRootIsNil() {
        XCTAssertNil(FileRootedPutBack.relativePath(of: URL(fileURLWithPath: "/mnt/other/a"),
                                                    under: URL(fileURLWithPath: "/mnt/root")))
        XCTAssertNil(FileRootedPutBack.relativePath(of: URL(fileURLWithPath: "/mnt"),
                                                    under: URL(fileURLWithPath: "/mnt/root")),
                     "an ancestor of the root is not under it")
    }

    func testRelativePathDoesNotMatchSiblingWithSharedPrefix() {
        XCTAssertNil(FileRootedPutBack.relativePath(of: URL(fileURLWithPath: "/mnt/rootless/a"),
                                                    under: URL(fileURLWithPath: "/mnt/root")),
                     "component-wise, so /mnt/rootless must not match /mnt/root")
    }

    // MARK: full-source toggle must ignore subpath slices (prompts/092)

    @MainActor
    func testFullSourceReadWriteDomainIgnoresSubpathSlices() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "lifestages", source: "test@x:/y", subpath: "lifestages")]

        XCTAssertNil(model.fullSourceReadWriteDomain(for: "test@x:/y"),
                     "a source with only slices must not look 'mounted' to the full-source toggle")
    }

    @MainActor
    func testFullSourceReadWriteDomainFindsTheWholeSourceDomainAmongSlices() {
        let model = DomainModel()
        let whole = DomainConfig(displayName: "whole", source: "test@x:/y")
        model.domains = [DomainConfig(displayName: "s", source: "test@x:/y", subpath: "s"), whole]

        XCTAssertEqual(model.fullSourceReadWriteDomain(for: "test@x:/y")?.id, whole.id)
    }

    @MainActor
    func testFullSourceReadWriteDomainIgnoresReadOnlyAndOtherSources() {
        let model = DomainModel()
        model.domains = [DomainConfig(displayName: "ro", source: "test@x:/y", readOnly: true),
                         DomainConfig(displayName: "other", source: "test@x:/z")]

        XCTAssertNil(model.fullSourceReadWriteDomain(for: "test@x:/y"))
    }
}

// prompts/075 Step 1: BackingCheck marks a domain only from listings that
// succeeded.
final class BackingCheckTests: XCTestCase {
    private let live = DomainConfig(id: "live", displayName: "live", source: "u@h:/live")
    private let liveRO = DomainConfig(id: "liveRO", displayName: "liveRO", source: "u@h:/gone", readOnly: true)
    private let liveRW = DomainConfig(id: "liveRW", displayName: "liveRW", source: "u@h:/gone")
    private let pinned = DomainConfig(id: "pinned", displayName: "pinned", source: "u@h:/live",
                                      readOnly: true, pinnedManifestID: "m1")
    private let pinnedGoneSource = DomainConfig(id: "pinnedGone", displayName: "pinnedGone", source: "u@h:/gone",
                                                readOnly: true, pinnedManifestID: "m9")

    private func manifest(_ id: String, _ source: String, _ t: TimeInterval) throws -> ManifestOut {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .secondsSince1970
        let json = #"{"id":"\#(id)","source":"\#(source)","startTime":\#(t),"rootType":"d"}"#
        return try d.decode(ManifestOut.self, from: Data(json.utf8))
    }

    /// prompts/176: a re-list replaces the cached rows of each source it
    /// listed, attached rows (source\0subpath) included, so a deleted pinned
    /// snapshot's row disappears; sources it didn't reach keep their rows.
    func testRelistReplacesCachedSnapshotRows() throws {
        let a = "u@h:/a", b = "u@h:/b"
        let cache: [String: [ManifestOut]] = [
            a: [try manifest("m2", a, 200), try manifest("m1", a, 100)],
            "\(a)\u{0}lifestages": [try manifest("m1", a, 100)],
            b: [try manifest("b1", b, 50)],
        ]
        let out = BackingCheck.refreshedSnapshotRows(cache, relisted: [a: [try manifest("m1", a, 100), try manifest("m3", a, 300)]])

        XCTAssertEqual(out[a]?.map(\.id), ["m3", "m1"], "m2 deleted, m3 new, newest first")
        XCTAssertEqual(out["\(a)\u{0}lifestages"]?.map(\.id), ["m3", "m1"])
        XCTAssertEqual(out[b]?.map(\.id), ["b1"], "not re-listed: kept")
        XCTAssertEqual(BackingCheck.source(ofRowKey: "\(a)\u{0}x\u{0}ro"), a)
        XCTAssertEqual(BackingCheck.source(ofRowKey: a), a)
    }

    func testHealthyDomainsUnmarked() {
        let out = BackingCheck.classify(domains: [live, pinned], sources: ["u@h:/live"],
                                        snapshotIDs: ["u@h:/live": ["m1", "m2"]])
        XCTAssertEqual(out, [:])
    }

    func testLiveSourceMissingRWAndRO() {
        let out = BackingCheck.classify(domains: [live, liveRO, liveRW], sources: ["u@h:/live"], snapshotIDs: [:])
        XCTAssertEqual(out, ["liveRO": .sourceMissing, "liveRW": .sourceMissing])
    }

    /// E2: the extension blocked a live r/w domain's commits. Only refines a
    /// missing source; a read-only or listed one is unaffected.
    func testBlockedCommitsRefineSourceMissing() {
        let out = BackingCheck.classify(domains: [live, liveRO, liveRW], sources: ["u@h:/live"], snapshotIDs: [:],
                                        commitsBlocked: ["live", "liveRO", "liveRW"])
        XCTAssertEqual(out, ["liveRO": .sourceMissing, "liveRW": .contentsRemoved])
        XCTAssertTrue(BackingProblem.contentsRemoved.removalNeedsLossCheck(liveRW))
    }

    func testPinnedManifestDeleted() {
        let out = BackingCheck.classify(domains: [pinned], sources: ["u@h:/live"],
                                        snapshotIDs: ["u@h:/live": ["m2"]])
        XCTAssertEqual(out, ["pinned": .snapshotDeleted])
    }

    func testPinnedWhoseSourceIsGone() {
        let out = BackingCheck.classify(domains: [pinnedGoneSource], sources: ["u@h:/live"], snapshotIDs: [:])
        XCTAssertEqual(out, ["pinnedGone": .snapshotDeleted])
    }

    /// The snapshot listing for the pinned domain's source failed: no entry,
    /// so nothing is marked.
    func testPinnedWithFailedSnapshotListingUnmarked() {
        let out = BackingCheck.classify(domains: [pinned], sources: ["u@h:/live"], snapshotIDs: [:])
        XCTAssertEqual(out, [:])
    }

    /// prompts/191: the upload banners show only for a live read-write
    /// domain, with the button that fits the state.
    func testUploadProblemsCommitFailingOnlyForReadWrite191() {
        let since = Date(timeIntervalSince1970: 1_796_722_595)
        let states = ["live": Shared.UploadState(kind: .failing, since: since, error: "no such host"),
                      "liveRO": Shared.UploadState(kind: .failing, since: since, error: "stale"),
                      "pinned": Shared.UploadState(kind: .stopped, since: since)]

        let up = BackingCheck.uploadProblems(domains: [live, liveRO, liveRW, pinned], states: states)
        XCTAssertEqual(up, ["live": .failing(since: since, error: "no such host")])

        let slow = BackingCheck.uploadProblems(domains: [live], states: ["live": .init(kind: .slow, since: since)])
        XCTAssertEqual(slow, ["live": .slow(since: since)])
        let stopped = BackingCheck.uploadProblems(domains: [live], states: ["live": .init(kind: .stopped, since: since)])
        XCTAssertEqual(stopped, ["live": .stopped])

        XCTAssertEqual(UploadProblem.failing(since: since, error: "e").message, "Failed. Re-trying every 30 minutes...")
        XCTAssertEqual(UploadProblem.failing(since: nil, error: "e").detail, "e")
        XCTAssertEqual(UploadProblem.slow(since: since).message, "In-progress upload now very slow...")
        XCTAssertEqual(UploadProblem.stopped.message, "Not uploading")
        XCTAssertEqual(UploadProblem.failing(since: since, error: "e").buttonTitle, "Stop trying for now?")
        XCTAssertEqual(UploadProblem.slow(since: nil).buttonTitle, "Stop trying for now?")
        XCTAssertEqual(UploadProblem.stopped.buttonTitle, "Try again now")
    }

    func testSourcesNeedingSnapshots() {
        let need = BackingCheck.sourcesNeedingSnapshots(domains: [live, pinned, pinnedGoneSource],
                                                        sources: ["u@h:/live"])
        XCTAssertEqual(need, ["u@h:/live"])
    }

    /// prompts/142: a live slice whose folder the extension found gone. Only
    /// with the source listed (else it's sourceMissing), and never for a
    /// whole-source or pinned domain.
    func testSubpathRemoved() {
        let slice = DomainConfig(id: "slice", displayName: "slice", source: "u@h:/live", subpath: "media")
        let sliceRO = DomainConfig(id: "sliceRO", displayName: "sliceRO", source: "u@h:/live", readOnly: true, subpath: "docs")
        let goneSlice = DomainConfig(id: "goneSlice", displayName: "goneSlice", source: "u@h:/gone", subpath: "media")
        let out = BackingCheck.classify(domains: [slice, sliceRO, goneSlice, live, pinned], sources: ["u@h:/live"],
                                        snapshotIDs: ["u@h:/live": ["m1"]],
                                        subpathMissing: ["slice", "sliceRO", "goneSlice", "live", "pinned"])
        XCTAssertEqual(out, ["slice": .subpathRemoved, "sliceRO": .subpathRemoved, "goneSlice": .sourceMissing])
        XCTAssertTrue(BackingProblem.subpathRemoved.removalNeedsLossCheck(slice))
        XCTAssertFalse(BackingProblem.subpathRemoved.removalNeedsLossCheck(sliceRO))
    }

    func testRemovalLossCheckOnlyForLiveReadWrite() {
        XCTAssertTrue(BackingProblem.sourceMissing.removalNeedsLossCheck(liveRW))
        XCTAssertFalse(BackingProblem.sourceMissing.removalNeedsLossCheck(liveRO))
        XCTAssertFalse(BackingProblem.snapshotDeleted.removalNeedsLossCheck(pinned))
    }
}

// prompts/184: every available domain is a top-level row, so a mounted
// pinned snapshot shows (with its own Unmount) without expanding its source.
final class PickerRowsTests: XCTestCase {
    private let src = "u@h:/home"

    private func sources(_ names: String...) throws -> [SourceOut] {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .secondsSince1970
        return try names.map {
            try d.decode(SourceOut.self, from: Data(#"{"source":"\#($0)","latestSnapshot":1,"rootType":"d"}"#.utf8))
        }
    }

    func testPinnedDomainIsItsOwnRowUnderItsSource() throws {
        let pinned = DomainConfig(id: "p", displayName: "home @ Nov 12", source: src,
                                  readOnly: true, pinnedManifestID: "m1")
        let rows = SnapshotPickerView.pickerRows(domains: [pinned], repoSources: try sources(src, "u@h:/other"),
                                                 unavailable: [])

        XCTAssertEqual(rows.map(\.source), [src, src, "u@h:/other"])
        XCTAssertFalse(rows[0].attached)
        XCTAssertNil(rows[0].config, "the pinned domain doesn't take over the source row")
        XCTAssertTrue(rows[1].attached)
        XCTAssertEqual(rows[1].config?.id, "p")
        XCTAssertEqual(SnapshotPickerView.attachedRowLabel(rows[1]), "snapshot, read-only")
    }

    func testPinnedRowsBesideRWAndRODomainsHaveDistinctIDs() throws {
        let rw = DomainConfig(id: "rw", displayName: "home", source: src)
        let ro = DomainConfig(id: "ro", displayName: "home ro", source: src, readOnly: true)
        let p1 = DomainConfig(id: "p1", displayName: "home @ B", source: src, readOnly: true, pinnedManifestID: "m1")
        let p2 = DomainConfig(id: "p2", displayName: "home @ A", source: src, readOnly: true, pinnedManifestID: "m2")
        let rows = SnapshotPickerView.pickerRows(domains: [p1, rw, p2, ro], repoSources: try sources(src),
                                                 unavailable: [])

        XCTAssertEqual(rows.map { $0.config?.id }, ["rw", "ro", "p2", "p1"], "live r/o first, then pinned by name")
        XCTAssertEqual(Set(rows.map(\.id)).count, rows.count)
        XCTAssertEqual(rows.filter(\.attached).map { BackingCheck.source(ofRowKey: $0.id) }, [src, src, src])
    }

    func testPinnedDomainShowsWhenTheSourceListingFailed() {
        let pinned = DomainConfig(id: "p", displayName: "home @ Nov 12", source: src,
                                  readOnly: true, pinnedManifestID: "m1")
        let rows = SnapshotPickerView.pickerRows(domains: [pinned], repoSources: [], unavailable: [])

        XCTAssertEqual(rows.map(\.attached), [false, true])
        XCTAssertEqual(rows[1].config?.id, "p")
    }

    func testUnavailablePinnedDomainIsLeftToTheUnavailableSection() throws {
        let pinned = DomainConfig(id: "p", displayName: "home @ Nov 12", source: src,
                                  readOnly: true, pinnedManifestID: "m1")
        let rows = SnapshotPickerView.pickerRows(domains: [pinned], repoSources: try sources(src), unavailable: ["p"])

        XCTAssertEqual(rows.map(\.attached), [false])
    }
}
