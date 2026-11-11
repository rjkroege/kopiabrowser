// DomainSession.swift against the P0 fixture repo (prompts/design.md §9.3), via
// TestDomainHarness. Read-path tests (open, item, enumerate, poll, snapshot
// history, read) never mutate the repo. Write-path tests are split in two:
//
// - "safe" mutation tests always return the store's dirty count to zero
//   before the test ends (create-then-delete of a local-only item, or a
//   put-back of an unchanged file from a pinned-manifest domain, which the Go
//   side no-ops before ever marking anything dirty — see putback.go's
//   identical-content short-circuit). Because DomainSession never closes these
//   sessions (see
//   TestDomainHarness.teardown), and doSnapshot() itself skips firing when
//   DirtyCount()==0 (gokopiafp/session/debounce.go), these tests can never
//   produce a real snapshot, no matter how long the eventual 30s/5min
//   debounce timer takes to fire.
// - testWritePathFullRoundTripCreatesRealSnapshot is the one test in this
//   file that deliberately calls snapshotNow() to flush deterministically.
//   It commits to a private source (TestDomainHarness.makePrivateSourceDomain),
//   never the fixture source, whose three snapshots the Go tests depend on.

import FileProvider
import XCTest
@testable import KopiaExtension

final class DomainSessionTests: XCTestCase {
    // MARK: open()

    func testOpenSucceedsWithHandleAndBaseManifest() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        let session = try DomainSession.open(domain: domain)
        XCTAssertGreaterThan(session.handle, 0)
        XCTAssertFalse(session.baseManifest.isEmpty)
        XCTAssertFalse(session.isReadOnly)
    }

    func testOpenReflectsReadOnlyFlag() throws {
        let domain = try TestDomainHarness.makeDomain(readOnly: true)
        defer { TestDomainHarness.teardown(domain) }

        let session = try DomainSession.open(domain: domain)
        XCTAssertTrue(session.isReadOnly)
    }

    // prompts/135: a subdomain that opens in the other mode than its items
    // were last reported in says so, so the Extension re-reports them.
    func testCapsResyncAfterModeChange() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        let first = try DomainSession.open(domain: domain)
        XCTAssertFalse(first.capsResync, "fresh store: nothing reported yet")
        first.close()

        let same = try DomainSession.open(domain: domain)
        XCTAssertFalse(same.capsResync, "same mode again")
        same.close()

        var all = DomainConfig.loadAll()
        guard let i = all.firstIndex(where: { $0.id == domain.identifier.rawValue }) else {
            return XCTFail("no DomainConfig for the test domain")
        }
        all[i].readOnly = true
        DomainConfig.saveAll(all)

        let ro = try DomainSession.open(domain: domain)
        XCTAssertTrue(ro.isReadOnly)
        XCTAssertTrue(ro.capsResync, "r/w store opened r/o")
        ro.close()
    }

    func testOpenThrowsWithoutMatchingDomainConfig() {
        // A domain whose config was never registered (or already torn down).
        let ghost = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: "swifttest-ghost-\(UUID().uuidString)"),
            displayName: "Ghost")

        XCTAssertThrowsError(try DomainSession.open(domain: ghost)) { error in
            XCTAssertEqual((error as NSError).domain, NSFileProviderErrorDomain)
        }
    }

    // MARK: storeID / fpID

    func testStoreIDMapsRootContainerToRootString() {
        XCTAssertEqual(DomainSession.storeID(.rootContainer), "root")
    }

    func testStoreIDPassesThroughOtherIdentifiers() {
        XCTAssertEqual(DomainSession.storeID(NSFileProviderItemIdentifier("abc")), "abc")
    }

    func testFpIDMapsRootStringToRootContainer() {
        XCTAssertEqual(DomainSession.fpID("root"), .rootContainer)
    }

    func testFpIDPassesThroughOtherIDs() {
        XCTAssertEqual(DomainSession.fpID("abc"), NSFileProviderItemIdentifier("abc"))
    }

    // MARK: item / enumerate

    func testItemForRootReturnsRootItem() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let root = try session.item(identifier: .rootContainer)
        XCTAssertEqual(root.id, "root")
        XCTAssertEqual(root.type, "d")
    }

    func testItemForUnknownIdentifierThrowsNotFound() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        XCTAssertThrowsError(try session.item(identifier: NSFileProviderItemIdentifier("no-such-item"))) { error in
            guard let ffi = error as? KopiaFFI.FFIError else { return XCTFail("expected FFIError, got \(error)") }
            XCTAssertEqual(ffi.code, "not-found")
        }
    }

    func testEnumerateRootListsFixtureChildren() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let items = try session.enumerate(container: .rootContainer)
        let names = Set(items.map(\.name))

        // Fixture tree per tools/README.md. A superset check (not equality)
        // because tools/testsnap.sh leaves extra manifests/files in the shared
        // fixture until the next tools/mkrepo.sh reset.
        let expected: Set<String> = ["README.txt", "empty.txt", "link-to-readme", "media", "docs", "code"]
        XCTAssertTrue(expected.isSubset(of: names), "missing: \(expected.subtracting(names))")
    }

    // MARK: hierarchy.evictable (prompts/076)

    /// Exercises the real Swift->Go round trip for
    /// `evictableDescendants(of:)` — the Go side's classification logic
    /// (clean vs. dirty vs. tombstoned/directory) is pinned in detail by
    /// `gokopiafp/session/hierarchy_evict_test.go`; this just confirms the
    /// Swift decode/dispatch wiring works end to end. Kept in the "safe
    /// mutation" bucket (create-then-delete, no `snapshotNow()`) per this
    /// file's own convention — every created file here stays dirty, which
    /// is exactly what this test needs anyway (skippedDirty is the only
    /// non-trivial bucket reachable without adding a real manifest to the
    /// shared fixture).
    func testEvictableDescendantsAgainstFixture() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("never snapshotted".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-evict-\(UUID().uuidString)", type: "d"))
        let dirty = try session.createItem(.init(parentID: dir.id, name: "dirty.txt", type: "f",
                                                  contentPath: scratch.path, modTime: Date()))

        let result = try session.evictableDescendants(of: NSFileProviderItemIdentifier(dir.id))
        XCTAssertEqual(result.candidates, [])
        XCTAssertEqual(result.skippedDirty, [dirty.id])

        // Same call directly on the file itself (the custom action's
        // TRUEPREDICATE activation rule can target a plain file, not just
        // a directory) — degenerates to classifying that one item.
        let singleFile = try session.evictableDescendants(of: NSFileProviderItemIdentifier(dirty.id))
        XCTAssertEqual(singleFile.candidates, [])
        XCTAssertEqual(singleFile.skippedDirty, [dirty.id])

        try session.deleteItem(dirty.id, recursive: false)

        let afterDelete = try session.evictableDescendants(of: NSFileProviderItemIdentifier(dir.id))
        XCTAssertEqual(afterDelete.candidates, [])
        XCTAssertEqual(afterDelete.skippedDirty, [], "a deleted (tombstoned) item has nothing to evict")

        try session.deleteItem(dir.id, recursive: false)
    }

    func testEvictableDescendantsUnknownItemThrowsNotFound() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        XCTAssertThrowsError(try session.evictableDescendants(of: NSFileProviderItemIdentifier("no-such-item"))) { error in
            guard let ffi = error as? KopiaFFI.FFIError else { return XCTFail("expected FFIError, got \(error)") }
            XCTAssertEqual(ffi.code, "not-found")
        }
    }

    // MARK: debug.subtree (prompts/151, the Audit Subtree action)

    /// The Swift↔Go round trip for `subtree(of:)`: paths relative to the
    /// root, items as `item(identifier:)` returns them. The Go side's walk
    /// (packages, sentinels, tombstones) is pinned by
    /// gokopiafp/session/subtree_test.go. Safe-mutation bucket:
    /// create-then-delete, never snapshotted.
    func testSubtreeListsItemsAsItemGet() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("audit me".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let name = "swifttest-audit-\(UUID().uuidString)"
        let dir = try session.createItem(.init(parentID: "root", name: name, type: "d"))
        let file = try session.createItem(.init(parentID: dir.id, name: "a.txt", type: "f",
                                                contentPath: scratch.path, modTime: Date()))

        let tree = try session.subtree(of: NSFileProviderItemIdentifier(dir.id))
        XCTAssertEqual(tree.rootPath, name)
        XCTAssertFalse(tree.truncated)
        XCTAssertEqual(tree.items.map(\.path), [".", "a.txt"])
        XCTAssertEqual(tree.items.last?.item.id, file.id)
        XCTAssertEqual(tree.items.last?.item.version, try session.item(identifier: NSFileProviderItemIdentifier(file.id)).version)

        XCTAssertThrowsError(try session.subtree(of: NSFileProviderItemIdentifier("no-such-item"))) { error in
            XCTAssertEqual((error as? KopiaFFI.FFIError)?.code, "not-found")
        }

        try session.deleteItem(file.id, recursive: false)
        try session.deleteItem(dir.id, recursive: false)
    }

    // MARK: poll

    func testPollAgainstUnchangedFixtureReportsNoChange() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        // poll() diffs against a "previous manifest set" meta key that starts
        // empty for a freshly hydrated store, so the very FIRST poll always
        // reports every current manifest as "added" (session.go's poll()) —
        // that isn't a signal of external change, just the initial baseline
        // being recorded. The second poll, with nothing having changed in
        // between, is the one that must report no change.
        _ = try session.poll()
        let result = try session.poll()

        XCTAssertFalse(result.changed)
        XCTAssertTrue(result.added.isEmpty)
        XCTAssertTrue(result.removed.isEmpty)
    }

    func testPollResultDecodesAbsentAddedAndRemovedAsEmpty() throws {
        let json = #"{"count":0,"changed":false}"#.data(using: .utf8)!
        let result = try KopiaFFI.decoder.decode(PollResult.self, from: json)
        XCTAssertEqual(result.added, [])
        XCTAssertEqual(result.removed, [])
    }

    // MARK: working set / snapshot listing

    func testWorkingSetAnchorAndChangesAgainstFixture() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        XCTAssertFalse(try session.workingSetAnchor().isEmpty)

        // No `.snapshots` folder set any more (prompts/054): the baseline is
        // always empty and, absent any pending item churn, so is the feed.
        let baseline = try session.workingSetBaseline()
        XCTAssertTrue(baseline.isEmpty)

        let changes = try session.workingSetChanges(batchSize: 1000)
        XCTAssertTrue(changes.added?.isEmpty ?? true)
        XCTAssertTrue(changes.removed?.isEmpty ?? true)
    }

    func testListSnapshotsReturnsFixtureManifests() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let manifests = try session.listSnapshots()
        XCTAssertGreaterThanOrEqual(manifests.count, 3, "the fixture carries at least 3 snapshots")
        XCTAssertTrue(manifests.allSatisfy { $0.source == TestDomainHarness.fixtureSource })
    }

    // MARK: put-back (safe: an unchanged file no-ops before dirtying anything)

    func testPutBackOfUnchangedFileIsANoOp() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        // README.txt is never edited across the fixture's snapshots (see
        // tools/README.md's snapshot history table), so its ObjectID at any
        // manifest is identical to the live tip: putback.go's identical-content
        // branch returns the current record unchanged, never calling
        // s.deb.schedule() — this can never dirty the destination.
        let pinnedDomain = try TestDomainHarness.makePinnedDomainAtNewestManifest(sourceSession: session)
        defer { TestDomainHarness.teardown(pinnedDomain) }
        let pinnedSession = try DomainSession.open(domain: pinnedDomain)

        let itemID = try TestDomainHarness.resolveItemID(pinnedSession, path: "README.txt")

        // Two-call flow (prompts/064 direction 7): resolve against the
        // pinned session, accept against the sibling — both DomainSession
        // instances happen to live in this one test process, unlike
        // production, where the accept half runs in the sibling's own
        // process reached over NSFileProviderServicing/getService
        // (PutBackService.swift).
        let resolved = try pinnedSession.putBackResolve(itemID)
        let grafted = try session.putBackAccept(dirPath: resolved.dirPath, dirEntry: resolved.dirEntry)
        XCTAssertEqual(grafted.name, "README.txt")

        let live = try session.item(identifier: .rootContainer)
        XCTAssertEqual(live.id, "root") // sanity: the sibling session is still usable afterward
        XCTAssertEqual(grafted.dirty ?? false, false, "an identical put-back must not dirty the item")
    }

    // MARK: create / delete (safe: fully removes the local-only record, DirtyCount returns to 0)

    func testCreateThenDeleteLeavesNoResidualDirtyState() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("hello".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let created = try session.createItem(.init(parentID: "root", name: "swifttest-\(UUID().uuidString).txt",
                                                    type: "f", contentPath: scratch.path, modTime: Date()))
        XCTAssertEqual(created.dirty, true, "a freshly created item is not yet uploaded")

        try session.deleteItem(created.id, recursive: false)
        XCTAssertThrowsError(try session.item(identifier: NSFileProviderItemIdentifier(created.id))) { error in
            guard let ffi = error as? KopiaFFI.FFIError else { return XCTFail("expected FFIError, got \(error)") }
            XCTAssertEqual(ffi.code, "not-found")
        }
    }

    // MARK: the one deliberately repo-mutating test

    /// Commits a real manifest, to a private source.
    func testWritePathFullRoundTripCreatesRealSnapshot() throws {
        let domain = try TestDomainHarness.makePrivateSourceDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let name = "swifttest-writepath-\(UUID().uuidString).txt"
        let created = try session.createItem(.init(parentID: "root", name: name, type: "f",
                                                    contentPath: scratch.path, modTime: Date()))
        XCTAssertEqual(created.dirty, true)

        try Data("v2".utf8).write(to: scratch)
        let modified = try session.modifyItem(.init(itemID: created.id, contentPath: scratch.path, modTime: Date()))
        XCTAssertEqual(modified.dirty, true)

        let manifestID = try session.snapshotNow()
        XCTAssertFalse(manifestID.isEmpty)

        let afterSnapshot = try session.item(identifier: NSFileProviderItemIdentifier(created.id))
        XCTAssertEqual(afterSnapshot.dirty ?? false, false, "the item must be clean once its snapshot commits")
    }

    /// prompts/162 (W2): a re-ask from the anchor before a reply that never
    /// reached fileproviderd comes back with a gap naming the lost reply. A
    /// private source, committed once (the clean transition is the reply).
    func testWorkingSetChangesReportsGapOnReAskFromOldAnchor() throws {
        let domain = try TestDomainHarness.makePrivateSourceDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)
        defer { session.close() }

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("w2".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        _ = try session.createItem(.init(parentID: "root", name: "swifttest-162-\(UUID().uuidString).txt", type: "f",
                                         contentPath: scratch.path, modTime: Date()))
        _ = try session.workingSetChanges(batchSize: 1000) // whatever the open owed
        let from = try session.workingSetAnchor()
        _ = try session.snapshotNow()

        let lost = try session.workingSetChanges(batchSize: 1000, from: from)
        XCTAssertNil(lost.gap)
        let n = lost.added?.count ?? 0
        XCTAssertGreaterThan(n, 0, "the commit's clean transition")

        let again = try session.workingSetChanges(batchSize: 1000, from: from)
        let gap = try XCTUnwrap(again.gap, "re-ask from \(from) after reply \(lost.anchor) was lost")
        XCTAssertEqual(gap, FeedGap(from: from, built: lost.anchor, ahead: nil, updated: n, removed: 0, fromRebase: 0))
        XCTAssertEqual(FeedLog.gap(gap), "FEED GAP W2 from=\(from) built=\(lost.anchor) lost +\(n) -0 fromRebase=0")

        XCTAssertNil(try session.workingSetChanges(batchSize: 1000, from: again.anchor).gap)
    }

    // MARK: read()

    func testReadFullFileByteComparesAgainstFixtureDisk() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let itemID = try TestDomainHarness.resolveItemID(session, path: "README.txt")
        let expected = try Data(contentsOf: URL(fileURLWithPath: "/tmp/kopiabrowser-testrepo/source/README.txt"))

        let dest = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        FileManager.default.createFile(atPath: dest.path, contents: nil)
        defer { try? FileManager.default.removeItem(at: dest) }

        let progress = Progress(totalUnitCount: Int64(expected.count))
        let n = try session.read(itemID: itemID, offset: 0, length: Int64(expected.count), into: dest, progress: progress)

        XCTAssertEqual(n, Int64(expected.count))
        XCTAssertEqual(try Data(contentsOf: dest), expected)
    }

    func testReadEmptyFileReturnsZeroBytes() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let itemID = try TestDomainHarness.resolveItemID(session, path: "empty.txt")
        let dest = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        FileManager.default.createFile(atPath: dest.path, contents: nil)
        defer { try? FileManager.default.removeItem(at: dest) }

        let progress = Progress(totalUnitCount: 1)
        let n = try session.read(itemID: itemID, offset: 0, length: 0, into: dest, progress: progress)
        XCTAssertEqual(n, 0)
    }

    func testReadThrowsWhenAlreadyCancelled() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        let itemID = try TestDomainHarness.resolveItemID(session, path: "media/bigasset.bin")
        let dest = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        FileManager.default.createFile(atPath: dest.path, contents: nil)
        defer { try? FileManager.default.removeItem(at: dest) }

        let progress = Progress(totalUnitCount: 1)
        progress.cancel() // set before the first loop iteration: deterministic, no timing race

        XCTAssertThrowsError(try session.read(itemID: itemID, offset: 0, length: 4 << 20, into: dest, progress: progress)) { error in
            XCTAssertEqual((error as NSError).code, CocoaError.userCancelled.rawValue)
        }
    }

    // MARK: makeScratchFile

    func testMakeScratchFileFallsBackToTemporaryDirectoryForAnUnregisteredDomain() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let session = try DomainSession.open(domain: domain)

        // The harness domain was never registered with NSFileProviderManager,
        // so NSFileProviderManager(for:) returns nil here by construction —
        // this exercises the FileManager.default.temporaryDirectory fallback
        // specifically (see prompts/026-swift-test-coverage-70-percent.md P2: the manager-present half
        // stays covered by tools/testsnap.sh, not XCTest).
        let url = try session.makeScratchFile(domain: domain)
        defer { try? FileManager.default.removeItem(at: url) }

        XCTAssertEqual(url.deletingLastPathComponent().resolvingSymlinksInPath().path,
                       FileManager.default.temporaryDirectory.resolvingSymlinksInPath().path)
        XCTAssertTrue(FileManager.default.fileExists(atPath: url.path))
    }

    // MARK: transport per session (prompts/135)

    /// A transport that must never be used.
    private final class RefusingTransport: KopiaTransport {
        var calls = 0
        func call(_ requestJSON: String) throws -> String {
            calls += 1
            throw KopiaFFI.FFIError(code: "test-refused", message: "routed to the wrong transport")
        }
        func read(handle: UInt64, itemID: String, offset: Int64, into buffer: UnsafeMutableRawBufferPointer) throws -> Int {
            calls += 1
            throw KopiaFFI.FFIError(code: "test-refused", message: "routed to the wrong transport")
        }
    }

    /// A session opened in-process keeps calling in-process after the
    /// Provider switches KopiaFFI.transport to the writer, so it never splits
    /// across processes before reopenThroughWriter closes it.
    func testSessionKeepsItsTransportAfterTransportChanges() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        XCTAssertNil(KopiaFFI.transport)
        let s = try DomainSession.open(domain: domain)
        XCTAssertFalse(s.viaWriter)

        let other = RefusingTransport()
        KopiaFFI.transport = other
        defer { KopiaFFI.transport = nil }

        XCTAssertEqual(try s.item(identifier: .rootContainer).id, "root")
        _ = try s.enumerate(container: .rootContainer)
        _ = try s.workingSetChanges(batchSize: 10)
        s.close()
        XCTAssertEqual(other.calls, 0, "an in-process session's calls went to the new transport")
    }

    func testIsForcedReadOnly() {
        // Configured r/w, r/o because the writer didn't answer: forced.
        XCTAssertTrue(DomainSession.isForcedReadOnly(configReadOnly: false, pinned: false, readOnly: true, viaWriter: false))
        // Configured r/o, or pinned: r/o anyway, nothing to move.
        XCTAssertFalse(DomainSession.isForcedReadOnly(configReadOnly: true, pinned: false, readOnly: true, viaWriter: false))
        XCTAssertFalse(DomainSession.isForcedReadOnly(configReadOnly: false, pinned: true, readOnly: true, viaWriter: false))
        // r/w, or already through the writer.
        XCTAssertFalse(DomainSession.isForcedReadOnly(configReadOnly: false, pinned: false, readOnly: false, viaWriter: false))
        XCTAssertFalse(DomainSession.isForcedReadOnly(configReadOnly: false, pinned: false, readOnly: true, viaWriter: true))
    }

    func testOpenedSessionInTestsIsNotForced() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let s = try DomainSession.open(domain: domain)
        defer { s.close() }
        XCTAssertFalse(s.isForcedReadOnly, "unit tests open r/w in-process")
    }
}

/// WriterRetryPolicy (prompts/135) against a fake clock.
final class WriterRetryPolicyTests: XCTestCase {
    /// A clock that only moves when the code under test sleeps or an
    /// attempt "waits".
    private final class FakeClock {
        var t = Date(timeIntervalSinceReferenceDate: 0)
        var elapsed: TimeInterval { t.timeIntervalSinceReferenceDate }
        func now() -> Date { t }
        func advance(_ d: TimeInterval) { t += d }
    }

    /// The writer never answers: every hello waits out its timeout.
    func testTimeoutsSpanTheWindow() {
        let clock = FakeClock()
        var timeouts: [TimeInterval] = []
        var slept: TimeInterval = 0
        let (r, n): (Int?, Int) = WriterRetryPolicy().run(
            now: clock.now, sleep: { slept += $0; clock.advance($0) },
            attempt: { timeouts.append($0); clock.advance($0); return nil })
        XCTAssertNil(r)
        XCTAssertEqual(n, 3)
        XCTAssertEqual(timeouts, [10, 10, 10])
        XCTAssertEqual(slept, 0, "a timeout already waited")
        XCTAssertEqual(clock.elapsed, 30, accuracy: 0.001)
    }

    /// Not registered: each hello fails at once; pauses double.
    func testFastFailuresBackOff() {
        let clock = FakeClock()
        var starts: [TimeInterval] = []
        let (r, n): (Int?, Int) = WriterRetryPolicy().run(
            now: clock.now, sleep: { clock.advance($0) },
            attempt: { _ in starts.append(clock.elapsed); return nil })
        XCTAssertNil(r)
        XCTAssertEqual(n, 4)
        XCTAssertEqual(starts, [0, 2, 6, 14])
        XCTAssertEqual(clock.elapsed, 30, accuracy: 0.001)
    }

    /// A slow writer start: the first hello times out, the second answers.
    func testSlowWriterAnswersWithinTheWindow() {
        let clock = FakeClock()
        var n = 0
        let (r, attempts): (String?, Int) = WriterRetryPolicy().run(
            now: clock.now, sleep: { clock.advance($0) },
            attempt: { timeout in
                n += 1
                if n == 1 { clock.advance(timeout); return nil }
                clock.advance(3)
                return "writer"
            })
        XCTAssertEqual(r, "writer")
        XCTAssertEqual(attempts, 2)
        XCTAssertEqual(clock.elapsed, 13, accuracy: 0.001)
    }

    /// The last hello never waits less than minimumTimeout, nor past
    /// helloTimeout.
    func testTimeoutIsClampedToTheWindow() {
        var p = WriterRetryPolicy()
        p.window = 15
        let clock = FakeClock()
        var timeouts: [TimeInterval] = []
        _ = p.run(now: clock.now, sleep: { clock.advance($0) },
                  attempt: { (t: TimeInterval) -> Int? in timeouts.append(t); clock.advance(t); return nil })
        XCTAssertEqual(timeouts, [10, 5])
    }

    /// .single: one full hello, no retry (background retry, r/o domains).
    func testSingleIsOneFullHello() {
        let clock = FakeClock()
        var timeouts: [TimeInterval] = []
        var slept = false
        let (r, n): (Int?, Int) = WriterRetryPolicy.single.run(
            now: clock.now, sleep: { _ in slept = true },
            attempt: { timeouts.append($0); return nil })
        XCTAssertNil(r)
        XCTAssertEqual(n, 1)
        XCTAssertEqual(timeouts, [10])
        XCTAssertFalse(slept)
    }
}
