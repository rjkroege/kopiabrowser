// Shared fixture-backed test infrastructure (prompts/design.md §9.3 P0 repo), used by
// every Swift test from DomainSessionTests onward. Mirrors the shape of
// ConnectionTests.swift (real kfp_call round-trips against
// tools/mkrepo.sh's fixture, skipping via XCTSkip when it's absent) rather
// than introducing a fake FFI layer.
//
// IMPORTANT: DomainSession.open resolves the kopia config through the single,
// shared RepositoryStore record ("one repository at a time", prompts/runbook.md §1) —
// not through a per-domain path. makeDomain() therefore calls repo.connect to
// point that shared container config at the P0 fixture, exactly like
// DomainModel.connect(storagePath:password:) (the same thing
// KopiaBrowserApp's `--add-test-domain` scripting hook does on every
// tools/e2e.sh run). repo.connect only (re)writes the client config file — it
// never touches repository content — so it is safe/idempotent to call
// repeatedly and this harness does so unconditionally, same as
// `--add-test-domain` already does. Shared.kopiaCacheDirectory (and Shared.defaults)
// transparently redirect to an isolated scratch container while running under
// XCTest (see Shared.isRunningTests, SharedConstants.swift) — so this switches
// only that scratch container's repository, never a developer's real attached
// one (prompts/002-test-suite-clobbered-shared-kopia-config.md).

import FileProvider
import XCTest
@testable import KopiaExtension

enum TestDomainHarness {
    static let fixtureRepoPath = "/tmp/kopiabrowser-testrepo/repo"
    static let fixturePassword = "test-password"
    static let fixtureSource = "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source"
    private static let fixtureCompleteMarker = "/tmp/kopiabrowser-testrepo/.complete"
    private static let fixtureKopia = "/tmp/kopiabrowser-testrepo/bin/kopia"
    private static let fixtureConfig = "/tmp/kopiabrowser-testrepo/config"
    private static let privateSourcePrefix = "test@kopiabrowser:/swifttest/"

    /// Skips the calling test when tools/mkrepo.sh hasn't been run. Mirrors
    /// ConnectionTests.requireTestRepo().
    static func requireFixture() throws {
        if !FileManager.default.fileExists(atPath: fixtureCompleteMarker) {
            throw XCTSkip("test repository not present; run tools/mkrepo.sh first")
        }
    }

    /// Connects the shared App-Group kopia config to the P0 fixture and
    /// registers a throwaway DomainConfig pointed at `source`. Returns a
    /// same-shaped NSFileProviderDomain — DomainSession.open/Extension only
    /// need the repository record to exist in RepositoryStore, not an
    /// actual fileproviderd registration, so nothing here needs the domain to
    /// be added via NSFileProviderManager.
    @discardableResult
    static func makeDomain(readOnly: Bool = false, source: String = fixtureSource,
                          manifestID: String? = nil) throws -> NSFileProviderDomain {
        try requireFixture()

        // Unhosted xctest has no keychain entitlement (-34018): keep the repository
        // record in memory. The extension code under test reads it through
        // RepositoryStore exactly as in production.
        RepositoryStore.storage = RepositoryStorage(backend: HarnessMemoryBackend.shared)

        let storage: [String: Any] = ["type": "filesystem", "config": ["path": fixtureRepoPath]]
        guard RepositoryStore.save(RepositoryConnection(storage: storage, password: fixturePassword)) else {
            throw XCTSkip("could not store the fixture repository connection")
        }

        let config = DomainConfig(id: "swifttest-\(UUID().uuidString)",
                                  displayName: "SwiftTest", source: source, readOnly: readOnly,
                                  pinnedManifestID: manifestID)
        var all = DomainConfig.loadAll()
        all.append(config)
        DomainConfig.saveAll(all)

        return NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)
    }

    /// A r/w domain on its own new source in the fixture repository, seeded
    /// with one small file. Any test that commits a snapshot must use this:
    /// the Go tests depend on the fixture source holding exactly mkrepo.sh's
    /// three snapshots. teardown(_:) deletes the source.
    static func makePrivateSourceDomain() throws -> NSFileProviderDomain {
        try requireFixture()

        let tree = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: tree, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: tree) }
        try Data("private source\n".utf8).write(to: tree.appendingPathComponent("seed.txt"))

        let source = privateSourcePrefix + UUID().uuidString
        try runFixtureKopia(["snapshot", "create", tree.path, "--override-source=\(source)", "--no-progress"])

        return try makeDomain(source: source)
    }

    private static func runFixtureKopia(_ args: [String]) throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: fixtureKopia)
        process.arguments = ["--config-file=\(fixtureConfig)"] + args
        process.environment = ["KOPIA_PASSWORD": fixturePassword, "KOPIA_CHECK_FOR_UPDATES": "false",
                               "HOME": NSHomeDirectory(),
                               "KOPIA_LOG_DIR": "/tmp/kopiabrowser-testrepo/logs"]
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        try process.run()
        process.waitUntilExit()
        if process.terminationStatus != 0 {
            throw NSError(domain: "TestDomainHarness", code: Int(process.terminationStatus), userInfo: [
                NSLocalizedDescriptionKey: "kopia \(args.joined(separator: " ")) exited \(process.terminationStatus)"
            ])
        }
    }

    /// Removes the DomainConfig and its per-domain state directory, and the
    /// source itself if it came from makePrivateSourceDomain. Never
    /// touches the shared kopia config/credential (those are meant to persist
    /// across the whole test run — see makeDomain). Does NOT close the
    /// session: DomainSession.close() -> repo.close synchronously flushes any
    /// still-dirty state into a real snapshot (session.close's
    /// flushAndClose), so callers must return the store to a clean state
    /// themselves (e.g. delete what they created) rather than rely on
    /// teardown to do it safely.
    static func teardown(_ domain: NSFileProviderDomain) {
        var all = DomainConfig.loadAll()
        let source = all.first { $0.id == domain.identifier.rawValue }?.source
        all.removeAll { $0.id == domain.identifier.rawValue }
        DomainConfig.saveAll(all)

        if let source, source.hasPrefix(privateSourcePrefix) {
            do {
                try runFixtureKopia(["snapshot", "delete", "--all-snapshots-for-source", "--delete", source])
            } catch {
                XCTFail("deleting private source \(source): \(error)")
            }
        }

        if let dir = Shared.stateDir(for: domain.identifier.rawValue) {
            try? FileManager.default.removeItem(at: dir)
        }
    }

    /// Registers (but does not open — that's the caller's job, directly via
    /// DomainSession.open or indirectly via Extension.session(), never both:
    /// bbolt's file lock is not reentrant even within one process) a
    /// pinned-manifest read-only domain at the fixture source's CURRENT
    /// newest manifest (prompts/054's cross-domain put-back), read live via
    /// listSnapshots() rather than the static tools/mkrepo.sh-written
    /// snapshots.json: kopia's own retention/thinning (design Q3) can and
    /// does prune the OLDEST manifests once enough newer ones accumulate
    /// (this project's own write-path/snapshotNow tests create new
    /// manifests), so a hard-coded "oldest" manifest ID can 404 ("snapshot
    /// not found") once enough such tests have run. The newest manifest is
    /// never thinned.
    @discardableResult
    static func makePinnedDomainAtNewestManifest(sourceSession: DomainSession) throws -> NSFileProviderDomain {
        let manifests = try sourceSession.listSnapshots()
        guard let newest = manifests.max(by: { $0.startTime < $1.startTime }) else {
            throw XCTSkip("no snapshots for the fixture source")
        }

        return try makeDomain(readOnly: true, source: fixtureSource, manifestID: newest.id)
    }

    /// Resolves a "/"-separated path from the domain root to its store item
    /// ID by walking `enumerate`, the same way the system would page through
    /// directories. Used to reach nested fixture files (e.g. "media/bigasset.bin")
    /// whose IDs are Go-assigned and not derivable any other way.
    static func resolveItemID(_ session: DomainSession, path: String) throws -> String {
        var container = NSFileProviderItemIdentifier.rootContainer
        let components = path.split(separator: "/").map(String.init)

        for (index, name) in components.enumerated() {
            let items = try session.enumerate(container: container)
            guard let match = items.first(where: { $0.name == name }) else {
                throw XCTSkip("fixture path component \(name) not found under \(path)")
            }

            if index == components.count - 1 {
                return match.id
            }

            container = DomainSession.fpID(match.id)
        }

        throw XCTSkip("empty path")
    }
}


/// An in-memory CredentialBackend for unhosted tests (the real Keychain needs the
/// signed app's entitlement).
final class HarnessMemoryBackend: CredentialBackend {
    static let shared = HarnessMemoryBackend()

    private var items: [String: String] = [:]
    private let lock = NSLock()

    func read(account: String) -> CredentialLookup {
        lock.lock(); defer { lock.unlock() }
        return items[account].map(CredentialLookup.found) ?? .missing
    }

    func write(_ password: String, account: String) -> CredentialWrite {
        lock.lock(); defer { lock.unlock() }
        items[account] = password
        return .stored
    }

    @discardableResult
    func remove(account: String) -> Bool {
        lock.lock(); defer { lock.unlock() }
        items[account] = nil
        return true
    }
}
