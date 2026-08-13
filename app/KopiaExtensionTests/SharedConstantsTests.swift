// SharedConstants.swift (prompts/design.md §4, §8): DomainConfig Codable round-trip
// and the Shared.* path helpers. Pure Foundation/UserDefaults logic, no FFI.
// Shared.defaults/kopiaConfigPath/stateDir/logDir all redirect to an isolated
// scratch container while running under XCTest (Shared.isRunningTests) —
// never the real App Group container a developer's app uses
// (prompts/002-test-suite-clobbered-shared-kopia-config.md) — so loadAll/saveAll/find are exercised against that dedicated
// test suite using a throwaway id that can't collide with a real domain.

import XCTest
@testable import KopiaExtension

final class SharedConstantsTests: XCTestCase {
    // MARK: DomainConfig codable round-trip

    func testDomainConfigRoundTripsAllFields() throws {
        let original = DomainConfig(id: "cfg-1", displayName: "My Repo",
                                    source: "user@host:/path", readOnly: true)
        let data = try JSONEncoder().encode(original)
        let decoded = try JSONDecoder().decode(DomainConfig.self, from: data)
        XCTAssertEqual(decoded, original)
    }

    func testDomainConfigDefaultsReadOnlyFalseAndMintsID() {
        let a = DomainConfig(displayName: "A", source: "s")
        let b = DomainConfig(displayName: "A", source: "s")
        XCTAssertFalse(a.readOnly)
        XCTAssertNotEqual(a.id, b.id, "each DomainConfig() gets its own UUID unless one is supplied")
    }

    // MARK: loadAll / saveAll / find

    func testSaveAllThenLoadAllThenFindRoundTrips() {
        let id = "sharedconstants-test-\(UUID().uuidString)"
        let config = DomainConfig(id: id, displayName: "Test Domain", source: "test@x:/y", readOnly: false)

        var all = DomainConfig.loadAll()
        all.append(config)
        DomainConfig.saveAll(all)
        defer {
            var cleaned = DomainConfig.loadAll()
            cleaned.removeAll { $0.id == id }
            DomainConfig.saveAll(cleaned)
        }

        XCTAssertEqual(DomainConfig.find(id: id), config)
        XCTAssertNil(DomainConfig.find(id: "no-such-id-\(UUID().uuidString)"))
    }

    // MARK: Shared path helpers

    func testStateDirIncludesDomainsAndDomainID() {
        let url = Shared.stateDir(for: "some-domain-id")
        XCTAssertNotNil(url)
        XCTAssertTrue(url!.path.hasSuffix("domains/some-domain-id"), url!.path)
    }

    func testLogDirAndExtensionAndAppLogPaths() {
        XCTAssertNotNil(Shared.logDir)
        XCTAssertEqual(Shared.extensionLogPath?.lastPathComponent, "extension-stderr.log")
        XCTAssertEqual(Shared.appLogPath?.lastPathComponent, "app-stderr.log")
        XCTAssertTrue(Shared.extensionLogPath?.deletingLastPathComponent().path == Shared.logDir?.path)
    }

    func testKopiaConfigPathEndsInKopiaConfig() {
        XCTAssertTrue(Shared.kopiaConfigPath?.path.hasSuffix("kopia/config") ?? false,
                     Shared.kopiaConfigPath?.path ?? "nil")
    }

    func testDefaultsResolvesToADedicatedSuiteNotStandard() {
        // Round-trip an arbitrary key through Shared.defaults to prove it
        // isn't silently falling back to .standard (which would make every
        // domain-config test a false positive against a suite the extension
        // never reads).
        let key = "sharedconstants-probe-\(UUID().uuidString)"
        Shared.defaults.set("probe", forKey: key)
        defer { Shared.defaults.removeObject(forKey: key) }
        XCTAssertEqual(Shared.defaults.string(forKey: key), "probe")
        XCTAssertFalse(Shared.defaults === UserDefaults.standard)
    }

    func testKopiaConfigPathIsIsolatedFromTheRealAppGroupContainer() {
        // Regression guard for prompts/002-test-suite-clobbered-shared-kopia-config.md: under XCTest,
        // Shared.kopiaConfigPath must never resolve inside the real App Group
        // container a developer's app uses.
        let realContainer = FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: Shared.appGroupID)
        guard let real = realContainer, let test = Shared.kopiaConfigPath else { return }
        XCTAssertFalse(test.path.hasPrefix(real.path), test.path)
    }
}
