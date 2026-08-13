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
// - addDomain/removeDomain are intentionally NOT covered here: they call
//   NSFileProviderManager.add/.remove, which would leave a real, persistent
//   FileProvider domain on the machine running these tests. Left to
//   tools/e2e.sh, per the proposal's Q3 flagged-for-sign-off note.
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
    /// construction so it targets the exact same identifier.
    private func removeIfRegistered(_ config: DomainConfig) {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)
        NSFileProviderManager.remove(domain) { _ in }
    }

    // MARK: refresh (never registers or removes a domain itself, but see the
    // header comment — fileproviderd can still speculatively create one)

    @MainActor
    func testRefreshOnNeverRegisteredDomainEventuallySetsStatusMessage() async throws {
        let model = DomainModel()
        let config = DomainConfig(id: "swifttest-refresh-\(UUID().uuidString)",
                                  displayName: "swifttest-refresh-ghost-\(UUID().uuidString)",
                                  source: "test@x:/y", readOnly: false)
        defer { removeIfRegistered(config) }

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
        defer { removeIfRegistered(config) }

        model.reloadExtension(config)

        for _ in 0..<50 where model.statusMessage.isEmpty {
            try await Task.sleep(nanoseconds: 100_000_000)
        }

        XCTAssertFalse(model.statusMessage.isEmpty,
                       "reloadExtension must report something — success, failure, or no-manager — never silently do nothing")
    }
}
