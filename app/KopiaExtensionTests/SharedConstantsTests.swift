// SharedConstants.swift (prompts/design.md §4, §8): DomainConfig Codable round-trip
// and the Shared.* path helpers. Pure Foundation/UserDefaults logic, no FFI.
// Shared.defaults/kopiaCacheDirectory/stateDir/logDir all redirect to an isolated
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

    // MARK: saveAll unexpected-clear guard (prompts/003)

    func testSaveAllLogsUnexpectedClearWhenNonEmptyStoreGoesEmptyWithoutIntentionalClear() {
        let id = "sharedconstants-clear-test-\(UUID().uuidString)"
        DomainConfig.saveAll([DomainConfig(id: id, displayName: "Test", source: "test@x:/y")])

        var capturedStack: [String]?
        DomainConfig.onUnexpectedClear = { capturedStack = $0 }
        defer {
            DomainConfig.onUnexpectedClear = nil
            // Leave the suite empty again without re-tripping the guard.
            DomainConfig.saveAll([], intentionalClear: true)
        }

        DomainConfig.saveAll([]) // no intentionalClear — the mystery-clear shape prompts/003 describes

        XCTAssertNotNil(capturedStack, "clearing a non-empty store without intentionalClear should fire the hook")
        XCTAssertFalse(capturedStack?.isEmpty ?? true, "the hook should carry a non-trivial stack trace")
    }

    func testSaveAllIntentionalClearSuppressesTheUnexpectedClearHook() {
        let id = "sharedconstants-clear-test-\(UUID().uuidString)"
        DomainConfig.saveAll([DomainConfig(id: id, displayName: "Test", source: "test@x:/y")])

        var fired = false
        DomainConfig.onUnexpectedClear = { _ in fired = true }
        defer { DomainConfig.onUnexpectedClear = nil }

        DomainConfig.saveAll([], intentionalClear: true) // the known --reset-domains shape

        XCTAssertFalse(fired, "the known-intentional reset path (--reset-domains) must not be flagged as a mystery clear")
    }

    // MARK: saveAfterRemoving (prompts/133)

    func testSaveAfterRemovingTheLastDomainDoesNotFireTheGuard() {
        let id = "sharedconstants-133-\(UUID().uuidString)"
        DomainConfig.saveAll([DomainConfig(id: id, displayName: "Last", source: "test@x:/y")])

        var fired = false
        DomainConfig.onUnexpectedClear = { _ in fired = true }
        defer {
            DomainConfig.onUnexpectedClear = nil
            DomainConfig.saveAll([], intentionalClear: true)
        }

        DomainConfig.saveAfterRemoving([id], remaining: []) // unmount of the last domain

        XCTAssertFalse(fired, "removing the last stored domain is a deliberate clear")
        XCTAssertTrue(DomainConfig.loadAll().isEmpty)
    }

    func testSaveAfterRemovingFromAStaleListStillFiresTheGuard() {
        let a = "sharedconstants-133-a-\(UUID().uuidString)"
        let b = "sharedconstants-133-b-\(UUID().uuidString)"
        DomainConfig.saveAll([
            DomainConfig(id: a, displayName: "A", source: "test@x:/a"),
            DomainConfig(id: b, displayName: "B", source: "test@x:/b"),
        ])

        var fired = false
        DomainConfig.onUnexpectedClear = { _ in fired = true }
        defer {
            DomainConfig.onUnexpectedClear = nil
            DomainConfig.saveAll([], intentionalClear: true)
        }

        // A stale in-memory list (071) that no longer has B: removing A would
        // also wipe B. That is the mystery-clear shape 003 guards.
        DomainConfig.saveAfterRemoving([a], remaining: [])

        XCTAssertTrue(fired, "a removal that would drop other stored domains must still fire the guard")
    }

    func testSaveAfterRemovingOneOfTwoKeepsTheOther() {
        let a = "sharedconstants-133-a-\(UUID().uuidString)"
        let b = DomainConfig(id: "sharedconstants-133-b-\(UUID().uuidString)", displayName: "B", source: "test@x:/b")
        DomainConfig.saveAll([DomainConfig(id: a, displayName: "A", source: "test@x:/a"), b])

        var fired = false
        DomainConfig.onUnexpectedClear = { _ in fired = true }
        defer {
            DomainConfig.onUnexpectedClear = nil
            DomainConfig.saveAll([], intentionalClear: true)
        }

        DomainConfig.saveAfterRemoving([a], remaining: [b])

        XCTAssertFalse(fired)
        XCTAssertEqual(DomainConfig.loadAll(), [b])
    }

    func testEveryDomainConfigSaveAllCallSiteInProductionCodeIsAccountedFor() throws {
        // Regression guard for prompts/003: the original audit found three call
        // sites in DomainModel.swift plus the --reset-domains scripting hook in
        // KopiaBrowserApp.swift; prompts/070 later found a *fourth*, unaudited
        // removal path (--remove-domain-id) that the original audit missed
        // entirely. This makes that audit permanent instead of one-time: a new
        // saveAll call site anywhere in production code must be added here
        // deliberately, after checking whether it can ever clear a non-empty
        // store outside a deliberate, user-visible action.
        let repoRoot = URL(fileURLWithPath: #filePath)
            .deletingLastPathComponent() // KopiaExtensionTests
            .deletingLastPathComponent() // app
            .deletingLastPathComponent() // repo root
        let appRoot = repoRoot.appendingPathComponent("app")

        // The VM runs the built bundle without the source tree
        // (tools/vm/test-swift.sh): nothing to scan there.
        try XCTSkipUnless(FileManager.default.fileExists(atPath: appRoot.path),
                          "source tree not on this machine (\(appRoot.path))")

        let knownCallSites: Set<String> = [
            "app/KopiaBrowser/DomainModel.swift",
            "app/KopiaBrowser/KopiaBrowserApp.swift",
        ]

        var found: Set<String> = []
        let enumerator = FileManager.default.enumerator(
            at: appRoot, includingPropertiesForKeys: nil, options: [.skipsHiddenFiles])
        while let url = enumerator?.nextObject() as? URL {
            guard url.pathExtension == "swift", !url.path.contains("Tests/") else { continue }
            guard let contents = try? String(contentsOf: url, encoding: .utf8) else { continue }
            if contents.contains("DomainConfig.saveAll(") || contents.contains("DomainConfig.saveAfterRemoving(") {
                found.insert(url.path.replacingOccurrences(of: repoRoot.path + "/", with: ""))
            }
        }

        XCTAssertEqual(found, knownCallSites, """
            A DomainConfig.saveAll call site appeared outside the audited set — \
            difference: \(found.symmetricDifference(knownCallSites)). Audit it per \
            prompts/003 (can it ever write an empty array outside a deliberate, \
            user-visible clear?), then add it to knownCallSites here.
            """)
    }

    // MARK: Shared path helpers

    func testStateDirIncludesDomainsAndDomainID() {
        let url = Shared.stateDir(for: "some-domain-id")
        XCTAssertNotNil(url)
        XCTAssertTrue(url!.path.hasSuffix("domains/some-domain-id"), url!.path)
    }

    // prompts/091: removeDomain used to leave a domain's on-disk state
    // (store.bbolt, prefetch cache) behind forever — found live 2026-09-15
    // as a 38GB orphan. removeStateDir is the fix; this proves it actually
    // deletes a populated directory, not just a no-op on an absent one.
    func testRemoveStateDirDeletesAPopulatedDirectory() throws {
        let id = "sharedconstants-removestatedir-\(UUID().uuidString)"
        guard let dir = Shared.stateDir(for: id) else { return XCTFail("stateDir returned nil") }

        try FileManager.default.createDirectory(
            at: dir.appendingPathComponent("store", isDirectory: true),
            withIntermediateDirectories: true)
        try Data("fake prefetch content".utf8).write(
            to: dir.appendingPathComponent("store/prefetch-fake"))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.path))

        Shared.removeStateDir(for: id)

        XCTAssertFalse(FileManager.default.fileExists(atPath: dir.path))
    }

    func testRemoveStateDirOnAbsentDirectoryIsANoOp() {
        // Must never throw/crash for a domain that was never opened (no
        // state dir ever created) — removeDomain calls this unconditionally.
        Shared.removeStateDir(for: "sharedconstants-never-existed-\(UUID().uuidString)")
    }

    func testLogDirAndExtensionAndAppLogPaths() {
        XCTAssertNotNil(Shared.logDir)
        XCTAssertEqual(Shared.extensionLogPath?.lastPathComponent, "extension-stderr.log")
        XCTAssertEqual(Shared.appLogPath?.lastPathComponent, "app-stderr.log")
        XCTAssertTrue(Shared.extensionLogPath?.deletingLastPathComponent().path == Shared.logDir?.path)
    }

    func testKopiaCacheDirectoryEndsInKopiaCache() {
        XCTAssertTrue(Shared.kopiaCacheDirectory?.path.hasSuffix("kopia/cache") ?? false,
                     Shared.kopiaCacheDirectory?.path ?? "nil")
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

    func testKopiaCacheDirectoryIsIsolatedFromTheRealAppGroupContainer() {
        // Regression guard for prompts/002-test-suite-clobbered-shared-kopia-config.md: under XCTest,
        // Shared.kopiaCacheDirectory must never resolve inside the real App Group
        // container a developer's app uses.
        let realContainer = FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: Shared.appGroupID)
        guard let real = realContainer, let test = Shared.kopiaCacheDirectory else { return }
        XCTAssertFalse(test.path.hasPrefix(real.path), test.path)
    }
}

/// prompts/138: the writer's sweep of orphaned staging entries.
final class WriterStagingSweepTests: XCTestCase {
    private var container: URL!

    override func setUpWithError() throws {
        container = FileManager.default.temporaryDirectory
            .appendingPathComponent("sweep-\(UUID().uuidString)", isDirectory: true)
        for d in WriterClient.stagingDirs {
            try FileManager.default.createDirectory(at: container.appendingPathComponent(d),
                                                    withIntermediateDirectories: true)
        }
    }

    override func tearDownWithError() throws {
        try? FileManager.default.removeItem(at: container)
    }

    private func plant(_ dir: String, _ name: String, package: Bool = false) throws -> String {
        let p = container.appendingPathComponent(dir).appendingPathComponent(name)
        if package {
            try FileManager.default.createDirectory(at: p, withIntermediateDirectories: true)
            try Data("x".utf8).write(to: p.appendingPathComponent("inner"))
        } else {
            try Data("x".utf8).write(to: p)
        }
        return p.path
    }

    func testEntriesPastTheAgeAreRemovedFromBothDirs() throws {
        let a = try plant("writer-incoming", "a")
        let b = try plant("writer-outgoing", "b", package: true)
        let removed = WriterClient.sweepStaging(container: container,
                                                now: Date().addingTimeInterval(WriterClient.stagingMaxAge + 60))
        XCTAssertEqual(Set(removed), [a, b])
        XCTAssertFalse(FileManager.default.fileExists(atPath: a))
        XCTAssertFalse(FileManager.default.fileExists(atPath: b))
    }

    func testFreshEntriesAreKept() throws {
        let a = try plant("writer-incoming", "a")
        let removed = WriterClient.sweepStaging(container: container,
                                                now: Date().addingTimeInterval(WriterClient.stagingMaxAge - 60))
        XCTAssertEqual(removed, [])
        XCTAssertTrue(FileManager.default.fileExists(atPath: a))
    }

    /// A clone keeps its source's old mtime; only ctime says it's new.
    func testOldModificationDateDoesNotMakeAFreshEntryStale() throws {
        let a = try plant("writer-outgoing", "clone")
        try FileManager.default.setAttributes([.modificationDate: Date(timeIntervalSince1970: 0),
                                               .creationDate: Date(timeIntervalSince1970: 0)],
                                              ofItemAtPath: a)
        XCTAssertEqual(WriterClient.sweepStaging(container: container), [])
        XCTAssertTrue(FileManager.default.fileExists(atPath: a))
    }

    /// prompts/190: an entry a call in flight names stays at any age; the
    /// age rule still removes the rest.
    func testEntriesInUseAreKeptAtAnyAge() throws {
        let busy = try plant("writer-outgoing", "busy", package: true)
        let left = try plant("writer-outgoing", "left")
        let upload = try plant("writer-incoming", "upload")
        let removed = WriterClient.sweepStaging(container: container,
                                                now: Date().addingTimeInterval(100 * 3600),
                                                skip: ["writer-outgoing/busy", "writer-incoming/upload"])
        XCTAssertEqual(removed, [left])
        XCTAssertTrue(FileManager.default.fileExists(atPath: busy))
        XCTAssertTrue(FileManager.default.fileExists(atPath: upload))
        XCTAssertFalse(FileManager.default.fileExists(atPath: left))
    }

    /// The skip keys come from request paths (destPath, contentPath).
    func testStagingEntryOfPaths() {
        let c = container.path
        XCTAssertEqual(WriterClient.stagingEntry(of: "\(c)/writer-outgoing/ABC"), "writer-outgoing/ABC")
        XCTAssertEqual(WriterClient.stagingEntry(of: "\(c)/writer-outgoing/ABC/Data/x.img"), "writer-outgoing/ABC")
        XCTAssertEqual(WriterClient.stagingEntry(of: "\(c)/writer-incoming/U/"), "writer-incoming/U")
        XCTAssertNil(WriterClient.stagingEntry(of: "\(c)/writer-outgoing"))
        XCTAssertNil(WriterClient.stagingEntry(of: "/tmp/some/file"))
        XCTAssertNil(WriterClient.stagingEntry(of: ""))
    }

    func testMissingDirsAndContainerAreFine() throws {
        try FileManager.default.removeItem(at: container)
        XCTAssertEqual(WriterClient.sweepStaging(container: container), [])
        XCTAssertEqual(WriterClient.sweepStaging(container: nil), [])
    }
}

/// prompts/190: the writer cancels the calls of a Provider that went away,
/// and only that Provider's.
final class PeerRequestsTests: XCTestCase {
    func testRemoveReturnsThatPeersRequestsOnly() {
        let r = PeerRequests()
        // Both peers stay alive, so their identifiers differ.
        let pa = NSObject(), pb = NSObject()
        let ia = ObjectIdentifier(pa), ib = ObjectIdentifier(pb)

        r.begin("a1", peer: ia)
        r.begin("a2", peer: ia)
        r.begin("b1", peer: ib)
        r.begin("a3", peer: ia)
        r.end("a3", peer: ia)

        XCTAssertEqual(r.remove(peer: ia), ["a1", "a2"])
        XCTAssertEqual(r.remove(peer: ia), [], "a gone peer is forgotten")
        // A removed peer's calls run until Go stops them.
        XCTAssertTrue(r.isRunning("a1"))
        XCTAssertFalse(r.isRunning("a3"))

        XCTAssertEqual(r.remove(peer: ib), ["b1"])
        r.end("a1", peer: ia)
        XCTAssertFalse(r.isRunning("a1"))
        XCTAssertTrue(r.isRunning("a2"))
        withExtendedLifetime(pa) {}
        withExtendedLifetime(pb) {}
    }
}
