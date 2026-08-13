// Shared fixture-backed test infrastructure (prompts/design.md §9.3 P0 repo), used by
// every Swift test from DomainSessionTests onward. Mirrors the shape of
// ConnectionTests.swift (real kfp_call round-trips against
// tools/mkrepo.sh's fixture, skipping via XCTSkip when it's absent) rather
// than introducing a fake FFI layer.
//
// IMPORTANT: DomainSession.open resolves the kopia config through the single,
// shared Shared.kopiaConfigPath ("one repository at a time", prompts/runbook.md §1) —
// not through a per-domain path. makeDomain() therefore calls repo.connect to
// point that shared container config at the P0 fixture, exactly like
// DomainModel.connect(storagePath:password:) (the same thing
// KopiaBrowserApp's `--add-test-domain` scripting hook does on every
// tools/e2e.sh run). repo.connect only (re)writes the client config file — it
// never touches repository content — so it is safe/idempotent to call
// repeatedly and this harness does so unconditionally, same as
// `--add-test-domain` already does. Shared.kopiaConfigPath (and Shared.defaults)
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
    /// need the config to exist in Shared.defaults/CredentialStore, not an
    /// actual fileproviderd registration, so nothing here needs the domain to
    /// be added via NSFileProviderManager.
    @discardableResult
    static func makeDomain(readOnly: Bool = false, source: String = fixtureSource) throws -> NSFileProviderDomain {
        try requireFixture()

        guard let configURL = Shared.kopiaConfigPath else {
            throw XCTSkip("no App Group container available")
        }

        try FileManager.default.createDirectory(
            at: configURL.deletingLastPathComponent(), withIntermediateDirectories: true)
        let cacheDir = configURL.deletingLastPathComponent().appendingPathComponent("cache").path

        try KopiaFFI.callVoid(op: "repo.connect", args: RepoConnectArgs(
            configPath: configURL.path, password: fixturePassword,
            storageType: "filesystem", storagePath: fixtureRepoPath, cacheDir: cacheDir))

        guard CredentialStore.setPassword(fixturePassword, account: configURL.path) else {
            throw XCTSkip("could not store fixture repo password")
        }

        let config = DomainConfig(id: "swifttest-\(UUID().uuidString)",
                                  displayName: "SwiftTest", source: source, readOnly: readOnly)
        var all = DomainConfig.loadAll()
        all.append(config)
        DomainConfig.saveAll(all)

        return NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)
    }

    /// Removes the DomainConfig and its per-domain state directory. Never
    /// touches the shared kopia config/credential (those are meant to persist
    /// across the whole test run — see makeDomain). Does NOT close the
    /// session: DomainSession.close() -> repo.close synchronously flushes any
    /// still-dirty state into a real snapshot (session.close's
    /// flushAndClose), so callers must return the store to a clean state
    /// themselves (e.g. delete what they created) rather than rely on
    /// teardown to do it safely.
    static func teardown(_ domain: NSFileProviderDomain) {
        var all = DomainConfig.loadAll()
        all.removeAll { $0.id == domain.identifier.rawValue }
        DomainConfig.saveAll(all)

        if let dir = Shared.stateDir(for: domain.identifier.rawValue) {
            try? FileManager.default.removeItem(at: dir)
        }
    }

    /// The current newest manifest ID for the fixture source, read live via
    /// snapshotBaseline() rather than the static tools/mkrepo.sh-written
    /// snapshots.json: kopia's own retention/thinning (design Q3) can and does
    /// prune the OLDEST manifests once enough newer ones accumulate (this
    /// project's own write-path/snapshotNow tests create new manifests), so a
    /// hard-coded "oldest" manifest ID can 404 ("snapshot not found") once
    /// enough such tests have run. The newest manifest is never thinned.
    /// Requires README.txt (or whatever `path` names) to be unchanged at that
    /// manifest relative to the live tip for callers doing an identical-content
    /// put-back — true for README.txt across every fixture edit (tools/README.md).
    static func newestManifestHistoricalID(_ session: DomainSession, path: String) throws -> String {
        let baseline = try session.snapshotBaseline()
        guard let newest = baseline.first else {
            throw XCTSkip("no snapshots in the fixture baseline")
        }

        // newest.id is encodeHistID(manifestID, "") = "snap:<manifestID>:" (see
        // gokopiafp/session/snapshots.go); folders sort newest-first.
        guard newest.id.hasPrefix("snap:"), newest.id.hasSuffix(":") else {
            throw XCTSkip("unexpected baseline folder id shape: \(newest.id)")
        }
        let manifestID = newest.id.dropFirst("snap:".count).dropLast()

        let base64Path = Data(path.utf8).base64EncodedString()
            .replacingOccurrences(of: "+", with: "-")
            .replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
        return "snap:\(manifestID):\(base64Path)"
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
