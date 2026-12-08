// Extension.swift (prompts/design.md §3, §6, §7) against the P0 fixture, via
// TestDomainHarness. An Extension is constructed exactly like the system
// would (`Extension(domain:)`) and its NSFileProviderReplicatedExtension
// methods are called directly with hand-rolled completion handlers captured
// via XCTestExpectation — nothing here requires the extension to actually be
// hosted by fileproviderd (baseVersion/requestedVersion parameters are unused
// by every method under test, so a placeholder NSFileProviderItemVersion
// always suffices; NSFileProviderRequest has no meaningful state needed here
// either, so a bare NSFileProviderRequest() stands in for it).
//
// Write-path tests always return the store to a clean (DirtyCount == 0)
// state via delete, EXCEPT testSnapshotNowFullRoundTripViaPerformAction,
// which is this file's one deliberately repo-mutating test (see
// DomainSessionTests.swift's header comment for why: session close / the
// debounce timer both flush pending dirty state into a real snapshot, so
// only a test that explicitly wants that is allowed to leave anything dirty).
// It commits to a private source (TestDomainHarness.makePrivateSourceDomain),
// never the fixture source, whose three snapshots the Go tests depend on.

import FileProvider
import XCTest
@testable import KopiaExtension

final class ExtensionTests: XCTestCase {
    private let dummyVersion = NSFileProviderItemVersion(contentVersion: Data(), metadataVersion: Data())

    private func template(name: String, type: String = "f", parent: String = "root") -> Item {
        Item(FFIItem(id: "template", parent: parent, name: name, type: type, size: 0,
                     modTime: Date(), dirty: nil, uploading: nil, version: "", underGit: nil,
                     symlinkTarget: nil, packageType: nil))
    }

    // MARK: init / session / invalidate

    func testInitCreatesTheLogDirectory() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        _ = Extension(domain: domain)

        let logDir = try XCTUnwrap(Shared.logDir)
        XCTAssertTrue(FileManager.default.fileExists(atPath: logDir.path))
    }

    func testSessionCachesAcrossCalls() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let first = try ext.session()
        let second = try ext.session()
        XCTAssertEqual(first.handle, second.handle)
    }

    func testInvalidateClosesAndClearsTheCachedSession() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let first = try ext.session()
        ext.invalidate() // safe here: this domain was never mutated, so close()'s flush is a no-op
        let second = try ext.session()
        XCTAssertNotEqual(first.handle, second.handle)
    }

    /// A KopiaWriter stand-in: runs every call in this process, filling in
    /// repo.open's connection as KopiaWriter's injectConnection does, and
    /// records the ops it was sent.
    private final class InProcessWriter: KopiaTransport {
        private let lock = NSLock()
        private var sent: [String] = []
        var ops: [String] { lock.lock(); defer { lock.unlock() }; return sent }

        func call(_ requestJSON: String) throws -> String {
            guard var req = try JSONSerialization.jsonObject(with: Data(requestJSON.utf8)) as? [String: Any] else {
                throw KopiaFFI.FFIError(code: "test", message: "bad request")
            }
            let op = req["op"] as? String ?? ""
            lock.lock(); sent.append(op); lock.unlock()

            if op == "repo.open" {
                let spec = try XCTUnwrap(RepositoryStore.openSpec())
                var args = req["args"] as? [String: Any] ?? [:]
                args["config"] = try JSONSerialization.jsonObject(with: JSONEncoder().encode(spec.config))
                args["password"] = spec.password
                req["args"] = args
                let d = try JSONSerialization.data(withJSONObject: req)
                return KopiaFFI.callInProcess(String(decoding: d, as: UTF8.self))
            }
            return KopiaFFI.callInProcess(requestJSON)
        }

        func read(handle: UInt64, itemID: String, offset: Int64, into buffer: UnsafeMutableRawBufferPointer) throws -> Int {
            Int(KopiaFFI.readInProcess(handle: handle, itemID: itemID, offset: offset, into: buffer))
        }
    }

    /// prompts/156: invalidate() lets go of a KopiaWriter session without
    /// closing it (repo.detach, no repo.close), and the next Provider adopts
    /// the still-open session.
    func testInvalidateDetachesAWriterSessionAndTheNextProviderAdoptsIt() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        let writer = InProcessWriter()
        KopiaFFI.transport = writer
        defer { KopiaFFI.transport = nil }

        let ext = Extension(domain: domain)
        let first = try ext.session()
        XCTAssertTrue(first.viaWriter)

        ext.invalidate()
        XCTAssertTrue(writer.ops.contains("repo.detach"), "ops: \(writer.ops)")
        XCTAssertFalse(writer.ops.contains("repo.close"), "invalidate closed the writer session; ops: \(writer.ops)")

        let next = Extension(domain: domain)
        let second = try next.session()
        XCTAssertEqual(second.handle, first.handle, "the next Provider should adopt the open session")

        second.close() // as domain removal does (repo.closeDomain)
    }

    /// prompts/167: KopiaWriter closed the session under the Provider (as
    /// repo.closeDomain does). The next call answers bad-handle, which maps to
    /// .serverUnreachable, and the Provider drops the stale handle, so the
    /// request after it opens a fresh session.
    func testBadHandleDropsTheStaleSessionAndTheNextRequestReopens167() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        let writer = InProcessWriter()
        KopiaFFI.transport = writer
        defer { KopiaFFI.transport = nil }

        let ext = Extension(domain: domain)
        let first = try ext.session()
        XCTAssertTrue(first.viaWriter)
        first.close() // the writer closes it; the Provider still caches the handle

        XCTAssertThrowsError(try ext.session().item(identifier: .rootContainer)) { error in
            XCTAssertEqual((error as? KopiaFFI.FFIError)?.code, "bad-handle")
            let mapped = Extension.mapError(error) as NSError
            XCTAssertEqual(mapped.domain, NSFileProviderErrorDomain)
            XCTAssertEqual(mapped.code, NSFileProviderError.serverUnreachable.rawValue)
        }

        let second = try ext.session()
        XCTAssertNotEqual(second.handle, first.handle, "the stale handle was kept")
        XCTAssertNoThrow(try second.item(identifier: .rootContainer))
        second.close()
    }

    /// prompts/167: a bad-handle from another transport (a late in-process
    /// request after reopenThroughWriter) never drops the writer session,
    /// even with the same handle number.
    func testBadHandleFromAnotherTransportKeepsTheSession167() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }

        let writer = InProcessWriter()
        KopiaFFI.transport = writer
        defer { KopiaFFI.transport = nil }

        let ext = Extension(domain: domain)
        let first = try ext.session()
        ext.sessionClosedUnderUs(handle: first.handle, transport: nil)
        XCTAssertEqual(try ext.session().handle, first.handle)

        ext.sessionClosedUnderUs(handle: first.handle &+ 1, transport: writer)
        XCTAssertEqual(try ext.session().handle, first.handle)
        first.close()
    }

    /// prompts/160: an edit committed by the close-time flush is reported
    /// after the reopen. The open reply says pendingChanges, and the first
    /// working-set feed carries the item, now clean.
    func testCloseFlushCommitIsReportedAfterReopen() throws {
        let domain = try TestDomainHarness.makePrivateSourceDomain()
        defer { TestDomainHarness.teardown(domain) }

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let s1 = try DomainSession.open(domain: domain)
        let created = try s1.createItem(.init(parentID: "root", name: "swifttest-160-\(UUID().uuidString).txt",
                                              type: "f", contentPath: scratch.path, modTime: Date()))
        XCTAssertEqual(created.dirty, true)
        s1.close() // the close-time flush commits it

        let s2 = try DomainSession.open(domain: domain)
        defer { s2.close() }
        XCTAssertTrue(s2.pendingChanges, "reopen after a close with a pending clean transition")

        let ch = try s2.workingSetChanges(batchSize: 200)
        let item = try XCTUnwrap(ch.added?.first { $0.id == created.id }, "feed after reopen lacks \(created.id)")
        XCTAssertEqual(item.dirty ?? false, false)
    }

    /// prompts/188: repo.open's answer sets and clears the picker's backing
    /// flags, whose events go to no one while no Provider holds the session.
    /// An answer without the fields leaves them alone.
    func testOpenAnswerSetsBackingFlags188() throws {
        let id = "test-188-\(UUID().uuidString)"
        defer {
            Shared.setSubpathMissing(id, false)
            Shared.setCommitsBlocked(id, false)
        }

        DomainSession.applyBackingState(domainID: id, subpathMissing: true, commitsBlocked: true)
        XCTAssertTrue(Shared.subpathMissingDomainIDs.contains(id))
        XCTAssertTrue(Shared.commitsBlockedDomainIDs.contains(id))

        DomainSession.applyBackingState(domainID: id, subpathMissing: nil, commitsBlocked: nil)
        XCTAssertTrue(Shared.subpathMissingDomainIDs.contains(id), "absent field cleared the flag")
        XCTAssertTrue(Shared.commitsBlockedDomainIDs.contains(id), "absent field cleared the flag")

        DomainSession.applyBackingState(domainID: id, subpathMissing: false, commitsBlocked: false)
        XCTAssertFalse(Shared.subpathMissingDomainIDs.contains(id))
        XCTAssertFalse(Shared.commitsBlockedDomainIDs.contains(id))
    }

    /// prompts/188 through the real open: a healthy domain's open clears
    /// flags left set by a transition the Provider never saw.
    func testOpenClearsStaleBackingFlags188() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let id = domain.identifier.rawValue
        defer {
            Shared.setSubpathMissing(id, false)
            Shared.setCommitsBlocked(id, false)
        }

        Shared.setSubpathMissing(id, true)
        Shared.setCommitsBlocked(id, true)

        let s = try DomainSession.open(domain: domain)
        defer { s.close() }
        XCTAssertFalse(Shared.subpathMissingDomainIDs.contains(id), "open of a healthy domain left subpathMissing set")
        XCTAssertFalse(Shared.commitsBlockedDomainIDs.contains(id), "open of a healthy domain left commitsBlocked set")
    }

    /// prompts/191: Go's commit events set and clear the app's upload flags,
    /// and repo.open's commitFailing does too; a healthy open clears it.
    func testUploadEventsSetAppFlags191() throws {
        let id = "test-191-\(UUID().uuidString)"
        defer { Shared.clearUploadState(for: id) }

        // A retry is coming: no warning yet.
        Shared.applyUploadEvent(domainID: id, ["kind": "snapshot.failed", "attempts": 1, "gaveUp": false,
                                               "since": "2026-12-08T09:36:35Z", "error": "no such host"])
        XCTAssertNil(Shared.commitFailingDomains[id])

        // Gave up: warning, with Go's time.
        Shared.applyUploadEvent(domainID: id, ["kind": "snapshot.failed", "attempts": 4, "gaveUp": true,
                                               "since": "2026-12-08T09:36:35Z", "error": "no such host"])
        let f = try XCTUnwrap(Shared.commitFailingDomains[id])
        XCTAssertEqual(f.error, "no such host")
        XCTAssertEqual(f.since, Date(timeIntervalSince1970: 1_796_722_595))

        // An error with its own recovery (no gaveUp) leaves it alone.
        Shared.applyUploadEvent(domainID: id, ["kind": "snapshot.failed", "error": "commits blocked"])
        XCTAssertNotNil(Shared.commitFailingDomains[id])

        Shared.applyUploadEvent(domainID: id, ["kind": "snapshot.waiting", "reason": "offline"])
        XCTAssertTrue(Shared.waitingOfflineDomainIDs.contains(id))

        XCTAssertNil(Shared.lastSaved(id))
        let beforeSave = Date()
        Shared.applyUploadEvent(domainID: id, ["kind": "snapshot.completed"])
        XCTAssertNil(Shared.commitFailingDomains[id])
        XCTAssertFalse(Shared.waitingOfflineDomainIDs.contains(id))
        let saved = try XCTUnwrap(Shared.lastSaved(id), "snapshot.completed recorded no lastSaved")
        XCTAssertGreaterThanOrEqual(saved, beforeSave)
        Shared.clearUploadState(for: id)
        XCTAssertNil(Shared.lastSaved(id))

        // repo.open's answer: fractional seconds, as Go's JSON writes them.
        let answer = try JSONDecoder().decode(CommitFailureOut.self, from: Data(
            #"{"since":"2026-12-08T09:36:35.421698Z","lastAt":"2026-12-08T09:44:35Z","attempts":4,"error":"x","gaveUp":true}"#.utf8))
        DomainSession.applyCommitFailing(domainID: id, answer)
        XCTAssertNotNil(Shared.commitFailingDomains[id]?.since)
        DomainSession.applyCommitFailing(domainID: id, nil)
        XCTAssertNil(Shared.commitFailingDomains[id])

        // The network coming back forgets which domains waited for it.
        Shared.setWaitingOffline(id, true)
        Shared.networkUnavailable = true
        Shared.networkUnavailable = false
        XCTAssertFalse(Shared.waitingOfflineDomainIDs.contains(id))
    }

    /// prompts/191 through the real open: a healthy domain's open clears a
    /// failing-commits warning left from before.
    func testOpenClearsStaleCommitFailing191() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let id = domain.identifier.rawValue
        defer { Shared.clearUploadState(for: id) }

        Shared.setCommitFailing(id, since: "2026-12-08T09:36:35Z", error: "x")

        let s = try DomainSession.open(domain: domain)
        defer { s.close() }
        XCTAssertNil(Shared.commitFailingDomains[id], "open of a healthy domain left commitFailing set")
    }

    // MARK: item(for:)

    func testItemForTrashContainerReturnsNoSuchItemWithoutTouchingFFI() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "item")
        _ = ext.item(for: .trashContainer, request: NSFileProviderRequest()) { item, error in
            XCTAssertNil(item)
            XCTAssertEqual((error as NSError?)?.code, NSFileProviderError.noSuchItem.rawValue)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
    }

    func testItemForRootReturnsTheMappedRootItem() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "item")
        _ = ext.item(for: .rootContainer, request: NSFileProviderRequest()) { item, error in
            XCTAssertNil(error)
            XCTAssertEqual(item?.itemIdentifier, .rootContainer)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
    }

    func testItemForBogusIdentifierMapsToNoSuchItem() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "item")
        _ = ext.item(for: NSFileProviderItemIdentifier("no-such-item"), request: NSFileProviderRequest()) { item, error in
            XCTAssertNil(item)
            XCTAssertEqual((error as NSError?)?.code, NSFileProviderError.noSuchItem.rawValue)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
    }

    // MARK: fetchContents

    func testFetchContentsByteComparesReadmeAgainstFixtureDisk() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let itemID = try TestDomainHarness.resolveItemID(try ext.session(), path: "README.txt")

        let exp = expectation(description: "fetchContents")
        var resultURL: URL?
        _ = ext.fetchContents(for: NSFileProviderItemIdentifier(itemID), version: nil,
                              request: NSFileProviderRequest()) { url, item, error in
            XCTAssertNil(error)
            resultURL = url
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)

        let expected = try Data(contentsOf: URL(fileURLWithPath: "/tmp/kopiabrowser-testrepo/source/README.txt"))
        XCTAssertEqual(try Data(contentsOf: XCTUnwrap(resultURL)), expected)
    }

    func testFetchContentsEmptyFileCompletesWithZeroBytes() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let itemID = try TestDomainHarness.resolveItemID(try ext.session(), path: "empty.txt")

        let exp = expectation(description: "fetchContents")
        var resultURL: URL?
        _ = ext.fetchContents(for: NSFileProviderItemIdentifier(itemID), version: nil,
                              request: NSFileProviderRequest()) { url, item, error in
            XCTAssertNil(error)
            resultURL = url
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)

        XCTAssertEqual(try Data(contentsOf: XCTUnwrap(resultURL)).count, 0)
    }

    // MARK: fetchPartialContents

    // prompts/136: a partial fetch of a 0-byte file must return an existing,
    // empty file and the range [0,0). It used to fail with "no such file".
    func testFetchPartialContentsEmptyFileReturnsExistingEmptyFile() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let itemID = try TestDomainHarness.resolveItemID(try ext.session(), path: "empty.txt")

        for alignment in [4096, 1] {
            let exp = expectation(description: "fetchPartialContents align=\(alignment)")
            var resultURL: URL?
            var resultRange = NSRange(location: -1, length: -1)
            _ = ext.fetchPartialContents(for: NSFileProviderItemIdentifier(itemID), version: dummyVersion,
                                         request: NSFileProviderRequest(),
                                         minimalRange: NSRange(location: 0, length: 4096),
                                         aligningTo: alignment, options: []) { url, _, range, _, error in
                XCTAssertNil(error)
                resultURL = url
                resultRange = range
                exp.fulfill()
            }
            wait(for: [exp], timeout: 10)

            let url = try XCTUnwrap(resultURL)
            XCTAssertTrue(FileManager.default.fileExists(atPath: url.path))
            XCTAssertEqual(try Data(contentsOf: url).count, 0)
            XCTAssertEqual(resultRange, NSRange(location: 0, length: 0))
        }
    }

    // MARK: fetchPartialContents (alignment math)

    func testFetchPartialContentsAlignmentMath() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()
        let itemID = try TestDomainHarness.resolveItemID(session, path: "media/bigasset.bin")
        let size = try session.item(identifier: NSFileProviderItemIdentifier(itemID)).size

        func fetch(_ range: NSRange, alignment: Int) throws -> NSRange {
            let exp = expectation(description: "fetchPartialContents")
            var got = NSRange(location: -1, length: -1)
            _ = ext.fetchPartialContents(for: NSFileProviderItemIdentifier(itemID), version: dummyVersion,
                                         request: NSFileProviderRequest(), minimalRange: range,
                                         aligningTo: alignment, options: []) { _, _, actual, _, error in
                XCTAssertNil(error)
                got = actual
                exp.fulfill()
            }
            wait(for: [exp], timeout: 10)
            return got
        }

        // The returned range is the *covering* region for the aligned request,
        // not necessarily the aligned request itself: prompts/018-prefetch-cache.md's
        // prefetch cache deliberately reports more than was asked whenever more
        // is already resident. bigasset.bin is 32 MiB, under the default 64 MiB
        // growth window, so the very first request below materializes — and
        // reports — the whole file; every subsequent request in this test is a
        // cache hit against that same full-file region. Assert containment of
        // the aligned math (what this test is actually checking), not exact
        // equality against it.
        func assertContains(_ got: NSRange, _ aligned: NSRange, file: StaticString = #filePath, line: UInt = #line) {
            XCTAssertLessThanOrEqual(got.location, aligned.location, file: file, line: line)
            XCTAssertGreaterThanOrEqual(got.location + got.length, aligned.location + aligned.length, file: file, line: line)
        }

        // already aligned: no rounding needed
        assertContains(try fetch(NSRange(location: 0, length: 4096), alignment: 4096),
                        NSRange(location: 0, length: 4096))

        // rounds outward on both ends
        assertContains(try fetch(NSRange(location: 100, length: 200), alignment: 4096),
                        NSRange(location: 0, length: 4096))

        // rounding the end up would exceed EOF: the covering region's end is
        // clamped to the file size exactly, same as the aligned math's would be
        let nearEnd = try fetch(NSRange(location: Int(size) - 100, length: 200), alignment: 65536)
        XCTAssertEqual(nearEnd.location + nearEnd.length, Int(size))

        // alignment of 1 is a no-op for the aligned math itself; the covering
        // region here is still (correctly) the whole already-materialized file
        assertContains(try fetch(NSRange(location: 12345, length: 678), alignment: 1),
                        NSRange(location: 12345, length: 678))
    }

    // MARK: fetch fidelity (prompts/149, invariant I8)

    /// Creates a dirty file holding `content`, runs `body` with its item,
    /// then deletes it again so the store ends clean.
    private func withDirtyFile(_ ext: Extension, content: Data, _ body: (Item) throws -> Void) throws {
        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try content.write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let exp = expectation(description: "createItem")
        var created: NSFileProviderItem?
        _ = ext.createItem(basedOn: template(name: "swifttest-fetch-\(UUID().uuidString).bin"),
                           fields: [], contents: scratch, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            created = item
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
        let item = try XCTUnwrap(created as? Item)

        defer {
            let del = expectation(description: "deleteItem")
            _ = ext.deleteItem(identifier: item.itemIdentifier, baseVersion: dummyVersion,
                               request: NSFileProviderRequest()) { error in
                XCTAssertNil(error)
                del.fulfill()
            }
            wait(for: [del], timeout: 5)
        }

        try body(item)
    }

    /// Makes the next fetch's read see an edit that landed right after its
    /// item.get: what fileproviderd's modifyItem racing a fetch does.
    private func editOnceBeforeRead(_ ext: Extension, to content: Data) throws {
        let edit = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try content.write(to: edit)
        let session = try ext.session()

        ext.fetchHookBeforeRead = { [weak ext] ffi in
            ext?.fetchHookBeforeRead = nil
            do {
                _ = try session.modifyItem(.init(itemID: ffi.id, contentPath: edit.path))
            } catch {
                XCTFail("editing \(ffi.id) mid-fetch: \(error)")
            }
            try? FileManager.default.removeItem(at: edit)
        }
    }

    func testFetchContentsReturnsTheItemOfTheBytesWhenEditedMidFetch() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let v1 = Data(repeating: 0x31, count: 1000)
        let v2 = Data(repeating: 0x32, count: 5000)

        try withDirtyFile(ext, content: v1) { item in
            try editOnceBeforeRead(ext, to: v2)

            let exp = expectation(description: "fetchContents")
            var resultURL: URL?
            var resultItem: Item?
            _ = ext.fetchContents(for: item.itemIdentifier, version: nil, request: NSFileProviderRequest()) { url, item, error in
                XCTAssertNil(error)
                resultURL = url
                resultItem = item as? Item
                exp.fulfill()
            }
            wait(for: [exp], timeout: 10)

            let bytes = try Data(contentsOf: XCTUnwrap(resultURL))
            let returned = try XCTUnwrap(resultItem)
            let current = try ext.session().item(identifier: item.itemIdentifier)

            XCTAssertEqual(bytes, v2, "the fetch read the edited content")
            XCTAssertEqual(returned.documentSize?.int64Value, Int64(bytes.count), "documentSize must match the bytes")
            XCTAssertEqual(returned.ffi.version, current.version, "contentVersion must be the version of the bytes")
        }
    }

    func testFetchPartialContentsReturnsTheItemOfTheBytesWhenEditedMidFetch() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let v1 = Data(repeating: 0x31, count: 1000)
        let v2 = Data(repeating: 0x32, count: 10000)

        try withDirtyFile(ext, content: v1) { item in
            try editOnceBeforeRead(ext, to: v2)

            let exp = expectation(description: "fetchPartialContents")
            var resultURL: URL?
            var resultItem: Item?
            var resultRange = NSRange(location: -1, length: -1)
            _ = ext.fetchPartialContents(for: item.itemIdentifier, version: dummyVersion, request: NSFileProviderRequest(),
                                         minimalRange: NSRange(location: 0, length: 4096),
                                         aligningTo: 4096, options: []) { url, item, range, _, error in
                XCTAssertNil(error)
                resultURL = url
                resultItem = item as? Item
                resultRange = range
                exp.fulfill()
            }
            wait(for: [exp], timeout: 10)

            let bytes = try Data(contentsOf: XCTUnwrap(resultURL))
            let returned = try XCTUnwrap(resultItem)
            let current = try ext.session().item(identifier: item.itemIdentifier)

            XCTAssertEqual(returned.ffi.version, current.version, "contentVersion must be the version of the bytes")
            XCTAssertEqual(returned.documentSize?.int64Value, Int64(v2.count))
            // A dirty item's partial fetch replies with the whole file (prompts/187).
            XCTAssertEqual(resultRange, NSRange(location: 0, length: v2.count))
            XCTAssertEqual(bytes, v2)
        }
    }

    /// A request at or past EOF (fileproviderd holding an older, larger
    /// size) must still get a legal range: aligned, within [0, size],
    /// reaching EOF. The dirty path used to report a negative length.
    func testFetchPartialContentsPastEOFReturnsALegalRange() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        func check(_ identifier: NSFileProviderItemIdentifier, size: Int, _ what: String) {
            for (location, alignment) in [(size, 4096), (size + 10000, 4096), (size + 3, 1)] {
                let exp = expectation(description: "fetchPartialContents \(what) at \(location)")
                var got = NSRange(location: -1, length: -1)
                _ = ext.fetchPartialContents(for: identifier, version: dummyVersion, request: NSFileProviderRequest(),
                                             minimalRange: NSRange(location: location, length: 100),
                                             aligningTo: alignment, options: []) { _, _, range, _, error in
                    XCTAssertNil(error, "\(what) at \(location)")
                    got = range
                    exp.fulfill()
                }
                wait(for: [exp], timeout: 10)

                XCTAssertGreaterThanOrEqual(got.length, 0, "\(what) at \(location)")
                XCTAssertEqual(got.location % alignment, 0, "\(what) at \(location)")
                XCTAssertEqual(got.location + got.length, size, "\(what) at \(location) must reach EOF")
            }
        }

        let readme = NSFileProviderItemIdentifier(try TestDomainHarness.resolveItemID(session, path: "README.txt"))
        check(readme, size: Int(try session.item(identifier: readme).size), "clean")

        try withDirtyFile(ext, content: Data(repeating: 0x33, count: 1000)) { item in
            check(item.itemIdentifier, size: 1000, "dirty")
        }
    }

    // MARK: fetch versions and flags (prompts/163, decisions 9-11)

    private struct PartialResult {
        let url: URL?
        let item: Item?
        let range: NSRange
        let flags: NSFileProviderMaterializationFlags
        let error: Error?
    }

    private func fetchPartial(_ ext: Extension, _ identifier: NSFileProviderItemIdentifier,
                              version: NSFileProviderItemVersion, range: NSRange, alignment: Int = 4096,
                              options: NSFileProviderFetchContentsOptions = []) -> PartialResult {
        let exp = expectation(description: "fetchPartialContents")
        var result = PartialResult(url: nil, item: nil, range: NSRange(location: -1, length: -1), flags: [], error: nil)
        _ = ext.fetchPartialContents(for: identifier, version: version, request: NSFileProviderRequest(),
                                     minimalRange: range, aligningTo: alignment,
                                     options: options) { url, item, range, flags, error in
            result = PartialResult(url: url, item: item as? Item, range: range, flags: flags, error: error)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)
        return result
    }

    private func isVersionNoLongerAvailable(_ error: Error?) -> Bool {
        guard let error = error as NSError? else { return false }
        return error.domain == NSFileProviderErrorDomain
            && error.code == NSFileProviderError.versionNoLongerAvailable.rawValue
    }

    /// Decision 9: with .strictVersioning, a partial fetch whose item is no
    /// longer at the requested content version fails with
    /// .versionNoLongerAvailable ("any other content version than the
    /// requested one will be discarded"), instead of serving other bytes.
    /// The requested version itself, or no flag, still serves.
    func testFetchPartialContentsStrictVersioningRefusesAnotherVersion() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()
        let readme = NSFileProviderItemIdentifier(try TestDomainHarness.resolveItemID(session, path: "README.txt"))
        let current = ext.makeItem(try session.item(identifier: readme), from: session).itemVersion
        let whole = NSRange(location: 0, length: 4096)

        let stale = fetchPartial(ext, readme, version: dummyVersion, range: whole, options: .strictVersioning)
        XCTAssertTrue(isVersionNoLongerAvailable(stale.error), "stale strict fetch: \(String(describing: stale.error))")
        XCTAssertNil(stale.url)
        XCTAssertNil(stale.item)

        let same = fetchPartial(ext, readme, version: current, range: whole, options: .strictVersioning)
        XCTAssertNil(same.error)
        XCTAssertEqual(same.item?.itemVersion.contentVersion, current.contentVersion)

        // Without the flag (the first materialization of a dataless file),
        // the current version is served.
        let lax = fetchPartial(ext, readme, version: dummyVersion, range: whole)
        XCTAssertNil(lax.error)
        XCTAssertEqual(lax.item?.itemVersion.contentVersion, current.contentVersion)

        // An edit landing during the read: the requested version was current
        // when the fetch began, but the bytes on offer are now another
        // version's.
        try withDirtyFile(ext, content: Data(repeating: 0x31, count: 1000)) { item in
            let requested = ext.makeItem(try session.item(identifier: item.itemIdentifier), from: session).itemVersion
            try editOnceBeforeRead(ext, to: Data(repeating: 0x32, count: 10000))

            let raced = fetchPartial(ext, item.itemIdentifier, version: requested, range: whole, options: .strictVersioning)
            XCTAssertTrue(isVersionNoLongerAvailable(raced.error), "edited strict fetch: \(String(describing: raced.error))")
            XCTAssertNil(raced.url)
        }
    }

    /// Decision 10: fetchContents never answers .versionNoLongerAvailable.
    /// Its requestedVersion is advisory (nullable, no strict option); we hold
    /// only the current version and return it with its matching item.
    func testFetchContentsServesTheCurrentVersionWhateverWasRequested() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        func fetch(_ identifier: NSFileProviderItemIdentifier, _ version: NSFileProviderItemVersion?) -> (URL?, Item?, Error?) {
            let exp = expectation(description: "fetchContents")
            var got: (URL?, Item?, Error?) = (nil, nil, nil)
            _ = ext.fetchContents(for: identifier, version: version, request: NSFileProviderRequest()) { url, item, error in
                got = (url, item as? Item, error)
                exp.fulfill()
            }
            wait(for: [exp], timeout: 10)
            return got
        }

        let readme = NSFileProviderItemIdentifier(try TestDomainHarness.resolveItemID(session, path: "README.txt"))
        let current = ext.makeItem(try session.item(identifier: readme), from: session).itemVersion
        for version in [nil, dummyVersion, current] {
            let (url, item, error) = fetch(readme, version)
            XCTAssertNil(error)
            XCTAssertFalse(isVersionNoLongerAvailable(error))
            XCTAssertNotNil(url)
            XCTAssertEqual(item?.itemVersion.contentVersion, current.contentVersion)
        }

        try withDirtyFile(ext, content: Data(repeating: 0x31, count: 1000)) { item in
            let requested = ext.makeItem(try session.item(identifier: item.itemIdentifier), from: session).itemVersion
            let v2 = Data(repeating: 0x32, count: 5000)
            try editOnceBeforeRead(ext, to: v2)

            let (url, returned, error) = fetch(item.itemIdentifier, requested)
            XCTAssertNil(error)
            XCTAssertEqual(try Data(contentsOf: XCTUnwrap(url)), v2)
            XCTAssertNotEqual(returned?.itemVersion.contentVersion, requested.contentVersion)
        }
    }

    /// Decision 11: .knownSparseRanges exactly when the reported range is
    /// [0, size): the header ignores it otherwise, and with it the whole
    /// file is marked materialized.
    func testFetchPartialContentsKnownSparseRangesOnlyForTheWholeFile() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        // clean: README.txt is far under the prefetch window, so its region
        // is the whole file
        let readme = NSFileProviderItemIdentifier(try TestDomainHarness.resolveItemID(session, path: "README.txt"))
        let size = Int(try session.item(identifier: readme).size)
        let clean = fetchPartial(ext, readme, version: dummyVersion, range: NSRange(location: 0, length: 1))
        XCTAssertNil(clean.error)
        XCTAssertEqual(clean.range, NSRange(location: 0, length: size))
        XCTAssertEqual(clean.flags, .knownSparseRanges)

        // dirty: always the whole file (prompts/187: fileproviderd rejects a
        // partial reply under 32 MiB for good, and the prefetch cache's
        // reply rule doesn't cover dirty items)
        try withDirtyFile(ext, content: Data(repeating: 0x33, count: 10000)) { item in
            for range in [NSRange(location: 0, length: 4096), NSRange(location: 8192, length: 100),
                          NSRange(location: 0, length: 10000)] {
                let got = fetchPartial(ext, item.itemIdentifier, version: dummyVersion, range: range)
                XCTAssertNil(got.error)
                XCTAssertEqual(got.range, NSRange(location: 0, length: 10000), "request \(range)")
                XCTAssertEqual(got.flags, .knownSparseRanges, "request \(range)")
                XCTAssertEqual(try Data(contentsOf: XCTUnwrap(got.url)), Data(repeating: 0x33, count: 10000))
            }
        }
    }

    // prompts/187: an item's fetches run one at a time; locks for other
    // items don't wait, and a lock goes away when no one holds it.
    func testItemLocksSerializePerItem() throws {
        let locks = ItemLocks()
        let a = locks.acquire("a")
        let b = locks.acquire("b") // another item: doesn't block
        XCTAssertEqual(locks.count, 2)

        let second = expectation(description: "second holder of a")
        var order: [String] = []
        let orderLock = NSLock()
        DispatchQueue.global().async {
            let h = locks.acquire("a")
            orderLock.lock(); order.append("second"); orderLock.unlock()
            locks.release(h)
            second.fulfill()
        }

        Thread.sleep(forTimeInterval: 0.2)
        orderLock.lock(); order.append("first"); orderLock.unlock()
        locks.release(a)
        wait(for: [second], timeout: 5)

        XCTAssertEqual(order, ["first", "second"])
        locks.release(b)
        XCTAssertEqual(locks.count, 0)
    }

    // MARK: makeItem

    func testMakeItemReflectsDomainReadOnlyFlag() throws {
        let rw = try TestDomainHarness.makeDomain(readOnly: false)
        defer { TestDomainHarness.teardown(rw) }
        let extRW = Extension(domain: rw)
        let sessionRW = try extRW.session()
        let rootRW = try sessionRW.item(identifier: .rootContainer)
        XCTAssertFalse(extRW.makeItem(rootRW, from: sessionRW).readOnlyDomain)

        let ro = try TestDomainHarness.makeDomain(readOnly: true)
        defer { TestDomainHarness.teardown(ro) }
        let extRO = Extension(domain: ro)
        let sessionRO = try extRO.session()
        let rootRO = try sessionRO.item(identifier: .rootContainer)
        XCTAssertTrue(extRO.makeItem(rootRO, from: sessionRO).readOnlyDomain)
    }

    /// prompts/121 item 12, 146: an item gets the capabilities of the session
    /// it came from. makeItem used to call session() again and answer
    /// read-only when that failed; since 135 that call can wait ~30 s for
    /// the writer, and capsMode never records the fallback, so 135's
    /// re-report never corrected it.
    func testMakeItemKeepsTheSessionsModeWhenTheSessionCannotReopen() throws {
        let rw = try TestDomainHarness.makeDomain(readOnly: false)
        defer { TestDomainHarness.teardown(rw) }
        let ext = Extension(domain: rw)
        let session = try ext.session()
        XCTAssertFalse(session.isReadOnly)
        let root = try session.item(identifier: .rootContainer)

        // The next session() fails: nothing cached, and no DomainConfig.
        ext.invalidate()
        DomainConfig.saveAll(DomainConfig.loadAll().filter { $0.id != rw.identifier.rawValue })
        XCTAssertThrowsError(try ext.session())

        XCTAssertFalse(ext.makeItem(root, from: session).readOnlyDomain)
    }

    /// The r/o refusal of a delete carries the item with the refusing
    /// session's (r/o) capabilities, read from that session (prompts/146).
    func testMapDeleteErrorUsesTheRefusingSession() throws {
        let ro = try TestDomainHarness.makeDomain(readOnly: true)
        defer { TestDomainHarness.teardown(ro) }
        let ext = Extension(domain: ro)
        let session = try ext.session()

        let refusal = KopiaFFI.FFIError(code: "read-only", message: "domain is read-only")
        let mapped = ext.mapDeleteError(refusal, itemIdentifier: .rootContainer, session: session) as NSError
        XCTAssertEqual(mapped.domain, NSFileProviderErrorDomain)
        XCTAssertEqual(mapped.code, NSFileProviderError.deletionRejected.rawValue)
        // The header doesn't name the userInfo key the item rides under.
        let item = try XCTUnwrap(mapped.userInfo.values.lazy.compactMap { $0 as? Item }.first)
        XCTAssertTrue(item.readOnlyDomain)

        // No session: no item to read, so the plain code.
        let bare = ext.mapDeleteError(refusal, itemIdentifier: .rootContainer, session: nil) as NSError
        XCTAssertEqual(bare.code, NSFileProviderError.deletionRejected.rawValue)
    }

    // MARK: createItem type detection (prompts/074)

    /// Reproduces the live fault: a real on-disk directory whose UTType
    /// inference goes wrong (macOS has no registered UTType for the
    /// old-style Cocoa nib-bundle extension `.nib`, so `contentType` here
    /// stands in for any contentType that fails to conform to `.folder` —
    /// `.data`, deliberately generic, covers that whole class rather than
    /// depending on `.nib`'s specific dynamic-UTType behavior). Before the
    /// prompts/074 fix, `Extension.isDirectory` only looked at `contentType`
    /// and returned `false` here — asking the store to create a *file* from
    /// a directory's worth of content, which fails permanently downstream
    /// (EISDIR) and got retried forever live.
    func testIsDirectoryTrustsRealDirectoryOverMisleadingContentType() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }

        XCTAssertTrue(Extension.isDirectory(contentType: .data, url: dir),
                       "a real on-disk directory must be detected as a directory even when contentType wrongly says otherwise")
    }

    func testIsDirectoryTrustsRealFileOverAnyContentType() throws {
        let file = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("x".utf8).write(to: file)
        defer { try? FileManager.default.removeItem(at: file) }

        XCTAssertFalse(Extension.isDirectory(contentType: .folder, url: file),
                        "a real on-disk file must not be treated as a directory even when contentType wrongly says .folder")
    }

    func testIsDirectoryFallsBackToContentTypeWhenNoURL() {
        // No backing content to stat (e.g. a bare "New Folder" with no
        // source) — contentType is the only signal available.
        XCTAssertTrue(Extension.isDirectory(contentType: .folder, url: nil))
        XCTAssertFalse(Extension.isDirectory(contentType: .data, url: nil))
        XCTAssertFalse(Extension.isDirectory(contentType: nil, url: nil))
    }

    // MARK: createItem / modifyItem / deleteItem (safe: always ends clean via delete)

    func testCreateModifyRenameReparentDeleteRoundTrip() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        // create
        let createExp = expectation(description: "createItem")
        var created: NSFileProviderItem?
        _ = ext.createItem(basedOn: template(name: "swifttest-ext-\(UUID().uuidString).txt"),
                           fields: [], contents: scratch, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            created = item
            createExp.fulfill()
        }
        wait(for: [createExp], timeout: 5)
        let createdItem = try XCTUnwrap(created as? Item)
        XCTAssertFalse(createdItem.isUploaded, "a freshly created item is not yet uploaded")

        // create a destination directory to reparent into
        let mkdirExp = expectation(description: "createDir")
        var createdDir: NSFileProviderItem?
        _ = ext.createItem(basedOn: template(name: "swifttest-ext-dir-\(UUID().uuidString)", type: "d"),
                           fields: [], contents: nil, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            createdDir = item
            mkdirExp.fulfill()
        }
        wait(for: [mkdirExp], timeout: 5)
        let dirItem = try XCTUnwrap(createdDir as? Item)

        // modify: rename only (changedFields does not include .contents). Must
        // carry createdItem's own id — Extension.modifyItem resolves the
        // target store row via item.itemIdentifier, not by name.
        let newName = "renamed-\(UUID().uuidString).txt"
        let renameTemplate = Item(FFIItem(id: createdItem.ffi.id, parent: "root", name: newName, type: "f", size: 0,
                                          modTime: Date(), dirty: nil, uploading: nil, version: "", underGit: nil,
                                          symlinkTarget: nil, packageType: nil))
        let renameExp = expectation(description: "rename")
        _ = ext.modifyItem(renameTemplate, baseVersion: dummyVersion,
                           changedFields: [.filename], contents: nil, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            XCTAssertEqual(item?.filename, newName)
            renameExp.fulfill()
        }
        wait(for: [renameExp], timeout: 5)

        // modify: reparent only, addressed via the ITEM's own identifier so
        // Extension.modifyItem resolves the right store row (createdItem.itemIdentifier).
        let reparentTemplate = Item(FFIItem(id: createdItem.ffi.id, parent: dirItem.ffi.id, name: newName,
                                            type: "f", size: 0, modTime: Date(), dirty: nil, uploading: nil,
                                            version: "", underGit: nil, symlinkTarget: nil, packageType: nil))
        let reparentExp = expectation(description: "reparent")
        _ = ext.modifyItem(reparentTemplate, baseVersion: dummyVersion, changedFields: [.parentItemIdentifier],
                           contents: nil, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            XCTAssertEqual(item?.parentItemIdentifier, dirItem.itemIdentifier)
            reparentExp.fulfill()
        }
        wait(for: [reparentExp], timeout: 5)

        // cleanup: delete file then directory — both local-only, so DirtyCount returns to 0
        let deleteExp = expectation(description: "delete")
        _ = ext.deleteItem(identifier: createdItem.itemIdentifier, baseVersion: dummyVersion,
                           request: NSFileProviderRequest()) { error in
            XCTAssertNil(error)
            deleteExp.fulfill()
        }
        wait(for: [deleteExp], timeout: 5)

        let deleteDirExp = expectation(description: "deleteDir")
        _ = ext.deleteItem(identifier: dirItem.itemIdentifier, baseVersion: dummyVersion,
                           request: NSFileProviderRequest()) { error in
            XCTAssertNil(error)
            deleteDirExp.fulfill()
        }
        wait(for: [deleteDirExp], timeout: 5)
    }

    // MARK: mutation answers (prompts/148; 120 sub-prompts H, I, J)

    private func delete(_ ext: Extension, _ id: NSFileProviderItemIdentifier, recursive: Bool = false) -> Error? {
        let exp = expectation(description: "deleteItem \(id.rawValue)")
        var result: Error?
        _ = ext.deleteItem(identifier: id, baseVersion: dummyVersion,
                           options: recursive ? [.recursive] : [],
                           request: NSFileProviderRequest()) { error in
            result = error
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
        return result
    }

    private func create(_ ext: Extension, _ template: Item, fields: NSFileProviderItemFields,
                        contents: URL?) throws -> (Item, NSFileProviderItemFields) {
        let exp = expectation(description: "createItem \(template.filename)")
        var created: NSFileProviderItem?
        var pending: NSFileProviderItemFields = []
        _ = ext.createItem(basedOn: template, fields: fields, contents: contents,
                           request: NSFileProviderRequest()) { item, stillPending, _, error in
            XCTAssertNil(error)
            created = item
            pending = stillPending
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
        return (try XCTUnwrap(created as? Item), pending)
    }

    private func modify(_ ext: Extension, _ template: Item, changedFields: NSFileProviderItemFields,
                        contents: URL? = nil) throws -> (Item, NSFileProviderItemFields) {
        let exp = expectation(description: "modifyItem \(template.filename)")
        var modified: NSFileProviderItem?
        var pending: NSFileProviderItemFields = []
        _ = ext.modifyItem(template, baseVersion: dummyVersion, changedFields: changedFields,
                           contents: contents, request: NSFileProviderRequest()) { item, stillPending, _, error in
            XCTAssertNil(error)
            modified = item
            pending = stillPending
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
        return (try XCTUnwrap(modified as? Item), pending)
    }

    /// Invariant I6 (prompts/120): every field fileproviderd sent that is not
    /// in stillPendingFields comes back with the value it sent
    /// (NSFileProviderReplicatedExtension.h: "If a field in the returned item
    /// does not match the itemTemplate, and is not in the list of
    /// stillPendingFields, the value from the item will be propagated to the
    /// disk"). Covers the fields the extension stores.
    private func assertI6(_ sent: Item, _ got: Item, fields: NSFileProviderItemFields,
                          pending: NSFileProviderItemFields, file: StaticString = #filePath, line: UInt = #line) {
        let checked = fields.subtracting(pending)
        if checked.contains(.filename) {
            XCTAssertEqual(got.filename, sent.filename, "filename", file: file, line: line)
        }
        if checked.contains(.parentItemIdentifier) {
            XCTAssertEqual(got.parentItemIdentifier, sent.parentItemIdentifier, "parentItemIdentifier", file: file, line: line)
        }
        if checked.contains(.contentModificationDate) {
            XCTAssertEqual(got.contentModificationDate?.timeIntervalSince1970 ?? -1,
                           sent.contentModificationDate?.timeIntervalSince1970 ?? -2, accuracy: 0.001,
                           "contentModificationDate", file: file, line: line)
        }
        if checked.contains(.fileSystemFlags) {
            XCTAssertEqual(got.fileSystemFlags, sent.fileSystemFlags, "fileSystemFlags", file: file, line: line)
        }
        if checked.contains(.tagData) {
            XCTAssertEqual(got.tagData, sent.tagData, "tagData", file: file, line: line)
        }
        if checked.contains(.extendedAttributes) {
            XCTAssertEqual(got.extendedAttributes, sent.extendedAttributes, "extendedAttributes", file: file, line: line)
        }
    }

    private func fileTemplate(id: String = "template", name: String, mode: UInt32, modTime: Date,
                              xattrs: [String: Data]? = nil) -> Item {
        Item(FFIItem(id: id, parent: "root", name: name, type: "f", size: 0,
                     modTime: modTime, dirty: nil, uploading: nil, version: "", underGit: nil,
                     symlinkTarget: nil, packageType: nil, mode: mode, xattrs: xattrs))
    }

    /// deleteItem, "Error cases": "If the deletion targets an item that is
    /// unknown from the extension because that item may have already been
    /// deleted remotely, then the extension should report a success."
    /// Before 148 this was .serverUnreachable (retried forever, 121 item 1).
    func testDeleteUnknownItemReportsSuccess() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        XCTAssertNil(delete(ext, NSFileProviderItemIdentifier("i-never-allocated-148")))
        XCTAssertNil(delete(ext, NSFileProviderItemIdentifier("i-never-allocated-148"), recursive: true))

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("x".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let (created, _) = try create(ext, template(name: "swifttest-148-gone-\(UUID().uuidString).txt"),
                                      fields: [], contents: scratch)
        XCTAssertNil(delete(ext, created.itemIdentifier))
        XCTAssertNil(delete(ext, created.itemIdentifier), "a second delete of the same item must also succeed")
    }

    /// I6 for createItem (120 sub-prompt H step 1): filename, parent,
    /// contentModificationDate, the owner's permission bits and Finder tags
    /// come back as sent, with nothing pending.
    func testCreateItemAnswersTheTemplate() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("created by 148".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let when = Date(timeIntervalSince1970: 1_600_000_000)
        let tags = Data("bplist00-tag-148".utf8)
        let fields: NSFileProviderItemFields = [.filename, .parentItemIdentifier, .contents,
                                                .contentModificationDate, .fileSystemFlags, .tagData]

        for mode: UInt32 in [0o700, 0o600, 0o500, 0o400] {
            let sent = fileTemplate(name: "swifttest-148-create-\(UUID().uuidString).sh", mode: mode, modTime: when,
                                    xattrs: [Item.userTagsXattr: tags])
            let (got, pending) = try create(ext, sent, fields: fields, contents: scratch)
            XCTAssertEqual(pending, [], "createItem leaves nothing pending")
            assertI6(sent, got, fields: fields, pending: pending)
            XCTAssertEqual(got.documentSize?.intValue, "created by 148".utf8.count)
            XCTAssertNil(delete(ext, got.itemIdentifier))
        }
    }

    /// I6 for modifyItem (120 sub-prompt I steps 1, 2): a chmod comes back
    /// with the owner bits it asked for (prompts/117), a tag change with the
    /// tag, a content change with its date, a rename with the name.
    func testModifyItemAnswersTheRequest() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        let scratch2 = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("version two".utf8).write(to: scratch2)
        defer {
            try? FileManager.default.removeItem(at: scratch)
            try? FileManager.default.removeItem(at: scratch2)
        }

        let name = "swifttest-148-modify-\(UUID().uuidString).sh"
        let (created, _) = try create(ext, fileTemplate(name: name, mode: 0o600, modTime: Date(timeIntervalSince1970: 1_600_000_000)),
                                      fields: [.filename, .parentItemIdentifier, .contents, .fileSystemFlags],
                                      contents: scratch)
        defer { XCTAssertNil(delete(ext, created.itemIdentifier)) }
        let id = created.ffi.id

        // chmod: owner rwx, r-x, r--, -w- (prompts/170), rw-.
        for mode: UInt32 in [0o700, 0o500, 0o400, 0o200, 0o600] {
            let sent = fileTemplate(id: id, name: name, mode: mode, modTime: created.ffi.modTime)
            let (got, pending) = try modify(ext, sent, changedFields: [.fileSystemFlags])
            assertI6(sent, got, fields: [.fileSystemFlags], pending: pending)
        }

        // Finder tag.
        let tags = Data("bplist00-tag-148".utf8)
        let tagged = fileTemplate(id: id, name: name, mode: 0o600, modTime: created.ffi.modTime,
                                  xattrs: [Item.userTagsXattr: tags])
        let (gotTag, tagPending) = try modify(ext, tagged, changedFields: [.tagData])
        assertI6(tagged, gotTag, fields: [.tagData], pending: tagPending)

        // New contents with their date.
        let when = Date(timeIntervalSince1970: 1_650_000_000)
        let edited = fileTemplate(id: id, name: name, mode: 0o600, modTime: when, xattrs: [Item.userTagsXattr: tags])
        let (gotEdit, editPending) = try modify(ext, edited, changedFields: [.contents, .contentModificationDate], contents: scratch2)
        assertI6(edited, gotEdit, fields: [.contents, .contentModificationDate], pending: editPending)
        XCTAssertEqual(gotEdit.documentSize?.intValue, "version two".utf8.count)

        // Rename.
        let newName = "swifttest-148-renamed-\(UUID().uuidString).sh"
        let renamed = fileTemplate(id: id, name: newName, mode: 0o600, modTime: when, xattrs: [Item.userTagsXattr: tags])
        let (gotName, namePending) = try modify(ext, renamed, changedFields: [.filename])
        assertI6(renamed, gotName, fields: [.filename], pending: namePending)
    }

    /// prompts/159: modifyItem tagData arrives as fileproviderd's archive
    /// (not the xattr's bytes). It must be stored as the
    /// com.apple.metadata:_kMDItemUserTags xattr Finder writes, so a snapshot
    /// restored outside the mount carries a tag Finder can read, and the
    /// answer carries the same tags.
    func testModifyItemStoresArchivedTagDataAsFinderXattr() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("tag me".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let name = "swifttest-159-tag-\(UUID().uuidString).txt"
        let (created, _) = try create(ext, fileTemplate(name: name, mode: 0o600, modTime: Date(timeIntervalSince1970: 1_600_000_000)),
                                      fields: [.filename, .parentItemIdentifier, .contents], contents: scratch)
        defer { XCTAssertNil(delete(ext, created.itemIdentifier)) }

        let sent = TagTemplate(created.itemIdentifier, parent: created.parentItemIdentifier, name: name,
                               tagData: TagFixtures.archivedRed)
        let exp = expectation(description: "modifyItem tagData")
        var answered: NSFileProviderItem?
        _ = ext.modifyItem(sent, baseVersion: dummyVersion, changedFields: [.tagData], contents: nil,
                           request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            answered = item
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)

        let stored = try ext.session().item(identifier: created.itemIdentifier).xattrs?[Item.userTagsXattr]
        let storedTags = stored.flatMap { try? PropertyListSerialization.propertyList(from: $0, format: nil) } as? [String]
        XCTAssertEqual(storedTags, ["Red\n6"], "stored tag xattr: \(stored?.prefix(40).base64EncodedString() ?? "nil")")

        let answeredTagData = try XCTUnwrap(answered?.tagData ?? nil)
        let answeredTags = (try? PropertyListSerialization.propertyList(from: answeredTagData, format: nil)) as? [String]
        XCTAssertEqual(answeredTags, ["Red\n6"])
    }

    /// prompts/143 (121 item 5, 164 decision 5): a modification date on its
    /// own (`touch -t`) is stored and answered with nothing pending. Before
    /// the fix it was dropped and answered as stored, so fileproviderd put
    /// the old date back on disk.
    func testModifyDateAloneIsStored143() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let name = "swifttest-148-touch-\(UUID().uuidString).txt"
        let (created, _) = try create(ext, fileTemplate(name: name, mode: 0o600, modTime: Date(timeIntervalSince1970: 1_600_000_000)),
                                      fields: [.filename, .parentItemIdentifier, .contents], contents: scratch)
        defer { XCTAssertNil(delete(ext, created.itemIdentifier)) }

        let touched = fileTemplate(id: created.ffi.id, name: name, mode: 0o600,
                                   modTime: Date(timeIntervalSince1970: 1_577_836_800))
        let (got, pending) = try modify(ext, touched, changedFields: [.contentModificationDate])
        XCTAssertEqual(pending, [], "never a partial pending set (164 decision 5)")
        assertI6(touched, got, fields: [.contentModificationDate], pending: pending)

        // fields=192 as fileproviderd sends it for `touch -t`: creationDate is
        // not stored, and still nothing is pending.
        let touchedAgain = fileTemplate(id: created.ffi.id, name: name, mode: 0o600,
                                        modTime: Date(timeIntervalSince1970: 1_500_000_000))
        let (again, pending192) = try modify(ext, touchedAgain, changedFields: [.creationDate, .contentModificationDate])
        XCTAssertEqual(pending192, [])
        assertI6(touchedAgain, again, fields: [.contentModificationDate], pending: pending192)
    }

    // MARK: reimport and deletion answers (prompts/154, 164 decisions 6, 7, 8)

    /// createItem with options; returns the completion's item and error.
    private func createWithOptions(_ ext: Extension, _ template: Item, fields: NSFileProviderItemFields = [],
                                   contents: URL?, options: NSFileProviderCreateItemOptions) -> (NSFileProviderItem?, Error?) {
        let exp = expectation(description: "createItem \(template.filename)")
        var created: NSFileProviderItem?
        var failure: Error?
        _ = ext.createItem(basedOn: template, fields: fields, contents: contents, options: options,
                           request: NSFileProviderRequest()) { item, _, _, error in
            created = item
            failure = error
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
        return (created, failure)
    }

    /// prompts/154: createItem, "In case the NSFileProviderCreateItemMayAlreadyExist
    /// option is passed, the content may be nil if the item is found by the
    /// system without any associated content. In that case, you should return
    /// a nil item if you are not able to match the created item with an
    /// existing item from the provider." Before the fix Go opened "" and the
    /// answer was .serverUnreachable: retried forever.
    func testReimportDatalessFileWithNoMatchAnswersNilItem154() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let name = "swifttest-154-dataless-\(UUID().uuidString).txt"
        let (item, error) = createWithOptions(ext, template(name: name), fields: [.filename, .parentItemIdentifier],
                                              contents: nil, options: [.mayAlreadyExist])
        XCTAssertNil(error)
        XCTAssertNil(item, "an unmatched dataless reimport answers no item")
        XCTAssertThrowsError(try TestDomainHarness.resolveItemID(try ext.session(), path: name), "nothing was stored")
    }

    /// 164 decision 6: a reimport that is a clean record (same parent, name,
    /// type, size and mtime to the second) answers that record: its ID and
    /// version, nothing stored. A directory matches on name and type.
    func testReimportMatchesTheExistingItem() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        let readmeID = try TestDomainHarness.resolveItemID(session, path: "README.txt")
        let readme = try session.item(identifier: NSFileProviderItemIdentifier(readmeID))

        let sent = Item(FFIItem(id: "template-reimport", parent: "root", name: "README.txt", type: "f", size: readme.size,
                                modTime: readme.modTime.addingTimeInterval(0.25), dirty: nil, uploading: nil, version: "",
                                underGit: nil, symlinkTarget: nil, packageType: nil))
        let (item, error) = createWithOptions(ext, sent, fields: [.filename, .parentItemIdentifier, .contentModificationDate],
                                              contents: nil, options: [.mayAlreadyExist])
        XCTAssertNil(error)
        let got = try XCTUnwrap(item as? Item)
        XCTAssertEqual(got.itemIdentifier.rawValue, readmeID)
        XCTAssertEqual(got.itemVersion.contentVersion, Data(readme.version.utf8))

        let docsID = try TestDomainHarness.resolveItemID(session, path: "docs")
        let (dir, dirError) = createWithOptions(ext, template(name: "docs", type: "d"), contents: nil, options: [.mayAlreadyExist])
        XCTAssertNil(dirError)
        XCTAssertEqual(dir?.itemIdentifier.rawValue, docsID)

        let after = try session.item(identifier: NSFileProviderItemIdentifier(readmeID))
        XCTAssertNotEqual(after.dirty, true, "a matched reimport stores nothing")
    }

    /// prompts/154 live check (guest, 2026-11-15): a reimported symlink never
    /// matched and was answered already-exists on every retry. It matches a
    /// clean record with the same target; another target still collides.
    func testReimportMatchesTheExistingSymlink154() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        let linkID = try TestDomainHarness.resolveItemID(session, path: "link-to-readme")
        let link = try session.item(identifier: NSFileProviderItemIdentifier(linkID))
        let target = try XCTUnwrap(link.symlinkTarget, "the fixture's link-to-readme has a target")

        func sent(_ target: String) -> Item {
            Item(FFIItem(id: "template-reimport-link", parent: "root", name: "link-to-readme", type: "s", size: 0,
                         modTime: link.modTime, dirty: nil, uploading: nil, version: "",
                         underGit: nil, symlinkTarget: target, packageType: nil))
        }

        let (item, error) = createWithOptions(ext, sent(target), fields: [.filename, .parentItemIdentifier],
                                              contents: nil, options: [.mayAlreadyExist])
        XCTAssertNil(error)
        XCTAssertEqual(item?.itemIdentifier.rawValue, linkID)

        let (other, otherError) = createWithOptions(ext, sent("elsewhere"), fields: [.filename, .parentItemIdentifier],
                                                    contents: nil, options: [.mayAlreadyExist])
        XCTAssertNil(other)
        XCTAssertNotNil(otherError, "another target is a name collision, not a match")
    }

    /// 164 decision 7: an item re-created with .deletionConflicted carries the
    /// deleted item's ID in its template; it gets a new ID. Item IDs are never
    /// reused.
    func testDeletionConflictedCreateGetsANewID() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("edited locally".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let name = "swifttest-d7-\(UUID().uuidString).txt"
        let (first, _) = try create(ext, template(name: name), fields: [], contents: scratch)
        XCTAssertNil(delete(ext, first.itemIdentifier))

        let recreated = Item(FFIItem(id: first.ffi.id, parent: "root", name: name, type: "f", size: 14,
                                     modTime: Date(), dirty: nil, uploading: nil, version: "", underGit: nil,
                                     symlinkTarget: nil, packageType: nil))
        let (item, error) = createWithOptions(ext, recreated, fields: [.filename, .parentItemIdentifier, .contents],
                                              contents: scratch, options: [.deletionConflicted])
        XCTAssertNil(error)
        let got = try XCTUnwrap(item)
        XCTAssertNotEqual(got.itemIdentifier, first.itemIdentifier, "a deleted item's ID must not be reused")
        XCTAssertNil(delete(ext, got.itemIdentifier))
    }

    /// 164 decision 8: deleteItem, "Error cases": fail "because the
    /// baseVersion is out of date [...] with the NSFileProviderErrorDeletionRejected
    /// error code which will cause the system to re-create the deleted item".
    /// A clean file whose version is not the one fileproviderd deletes (a
    /// rebase changed it) is refused, carrying the current item; the current
    /// version deletes. On a private source: a missed refusal would commit.
    func testDeleteWithOutOfDateBaseVersionIsRejected() throws {
        let domain = try TestDomainHarness.makePrivateSourceDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        let seedID = try TestDomainHarness.resolveItemID(session, path: "seed.txt")
        let seed = try session.item(identifier: NSFileProviderItemIdentifier(seedID))

        func deleteAt(_ version: String) -> Error? {
            let exp = expectation(description: "deleteItem at \(version)")
            var result: Error?
            _ = ext.deleteItem(identifier: NSFileProviderItemIdentifier(seedID),
                               baseVersion: NSFileProviderItemVersion(contentVersion: Data(version.utf8), metadataVersion: Data()),
                               options: [], request: NSFileProviderRequest()) { error in
                result = error
                exp.fulfill()
            }
            wait(for: [exp], timeout: 5)
            return result
        }

        let stale = deleteAt("k0123456789abcdef-an-older-version") as NSError?
        XCTAssertEqual(stale?.domain, NSFileProviderErrorDomain)
        XCTAssertEqual(stale?.code, NSFileProviderError.deletionRejected.rawValue)
        let carried = stale?.userInfo.values.lazy.compactMap { $0 as? Item }.first
        XCTAssertEqual(carried?.itemIdentifier.rawValue, seedID, "the rejection carries the current item")
        let kept = try session.item(identifier: NSFileProviderItemIdentifier(seedID))
        XCTAssertNotEqual(kept.dirty, true, "the refused delete stored nothing")

        XCTAssertNil(deleteAt(seed.version))
    }

    // MARK: performAction

    func testPerformActionFetchNow() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "performAction")
        _ = ext.performAction(identifier: NSFileProviderExtensionActionIdentifier("org.liqui.kopiabrowser.action.FetchNow"),
                              onItemsWithIdentifiers: []) { error in
            XCTAssertNil(error)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)
    }

    // NOTE (prompts/064 direction 7): performAction PutBack's cross-domain
    // half now goes through NSFileProviderManager(for:).getService(named:for:)
    // and a real NSXPCConnection to the sibling domain's own process — but
    // TestDomainHarness deliberately never registers its throwaway domains
    // with the real fileproviderd via NSFileProviderManager.add (see its own
    // doc comment: "nothing here needs the domain to be added"), so there is
    // no real extension process on the other end for getService to reach.
    // A full performAction-level test of the graft can therefore only run
    // live, against two actually-mounted domains (prompts/064's own
    // acceptance criteria say the same) — exactly the gap this issue's
    // Concern 1 exists to flag, not something this XCTest target can close.
    // What the two tests below verify instead: the service is correctly
    // advertised (testSupportedServiceSourcesReturnsPutBackService), the
    // graft logic itself is correct when driven the same way XPC would
    // (testPutBackReceiverAcceptsGraftOfUnchangedFile, calling
    // PutBackReceiver directly rather than through NSXPCConnection), and the
    // Swift-side "no sibling configured" gate that runs BEFORE any of this
    // (testPerformActionPutBackFailsCleanlyWithNoSibling).

    func testSupportedServiceSourcesReturnsPutBackService() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "supportedServiceSources")
        _ = ext.supportedServiceSources(for: .rootContainer) { sources, error in
            XCTAssertNil(error)
            XCTAssertEqual(sources?.map(\.serviceName), [NSFileProviderServiceName(rawValue: Shared.putBackServiceName)])
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
    }

    func testPutBackReceiverAcceptsGraftOfUnchangedFile() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain) // the r/w sibling
        let session = try ext.session()

        // README.txt is unchanged across the fixture's snapshots (see
        // DomainSessionTests' putback test), so this can never dirty the
        // destination. Uses the NEWEST manifest (never thinned by retention),
        // not a hard-coded oldest one — see
        // TestDomainHarness.makePinnedDomainAtNewestManifest.
        let pinnedDomain = try TestDomainHarness.makePinnedDomainAtNewestManifest(sourceSession: session)
        defer { TestDomainHarness.teardown(pinnedDomain) }

        let pinnedExt = Extension(domain: pinnedDomain)
        let pinnedSession = try pinnedExt.session()
        let itemID = try TestDomainHarness.resolveItemID(pinnedSession, path: "README.txt")

        let resolved = try pinnedSession.putBackResolve(itemID)

        // Drive PutBackReceiver directly, the same request/reply shape
        // NSXPCConnection would use, without needing a real XPC connection.
        let receiver = PutBackReceiver(ext: ext)
        let exp = expectation(description: "acceptPutBack")
        receiver.acceptPutBack(dirPath: resolved.dirPath, dirEntryJSON: resolved.dirEntry) { itemJSON, code, message in
            XCTAssertNil(code, message ?? "")
            XCTAssertNotNil(itemJSON)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)
    }

    // prompts/063: PutBackReceiver.resolvePutBack is the XPC entry point
    // app/PutBackUI's FPUIActionExtensionViewController calls against the
    // *pinned* domain's own process (the counterpart to acceptPutBack above,
    // which runs against the *destination*). Same rationale as the test
    // above for why this drives PutBackReceiver directly rather than
    // through a real NSXPCConnection.
    func testPutBackReceiverResolvesUnchangedFile() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)
        let session = try ext.session()

        // history.putback.resolve only runs against a read-only, pinned
        // session (opPutBackResolve's own gate) — same pinned-domain setup
        // testPutBackReceiverAcceptsGraftOfUnchangedFile uses, just calling
        // resolvePutBack instead of acceptPutBack on it.
        let pinnedDomain = try TestDomainHarness.makePinnedDomainAtNewestManifest(sourceSession: session)
        defer { TestDomainHarness.teardown(pinnedDomain) }

        let pinnedExt = Extension(domain: pinnedDomain)
        let pinnedSession = try pinnedExt.session()
        let itemID = try TestDomainHarness.resolveItemID(pinnedSession, path: "README.txt")

        let receiver = PutBackReceiver(ext: pinnedExt)
        let exp = expectation(description: "resolvePutBack")
        receiver.resolvePutBack(itemIdentifier: itemID) { dirPath, dirEntryJSON, code, message in
            XCTAssertNil(code, message ?? "")
            XCTAssertEqual(dirPath, "")
            XCTAssertNotNil(dirEntryJSON)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)
    }

    func testPerformActionPutBackFailsCleanlyWithNoSibling() throws {
        // Open a r/w session only long enough to read a real manifest ID,
        // then close and tear it down BEFORE creating the pinned domain
        // below — so by the time performAction runs, DomainConfig has no r/w
        // entry at all for the fixture source, exercising the Swift-side
        // gate (prompts/064 direction 7) rather than a Go-level failure.
        let domain = try TestDomainHarness.makeDomain()
        let session = try DomainSession.open(domain: domain)
        let manifests = try session.listSnapshots()
        guard let newest = manifests.max(by: { $0.startTime < $1.startTime }) else {
            throw XCTSkip("no snapshots for the fixture source")
        }
        session.close()
        TestDomainHarness.teardown(domain)

        let pinnedDomain = try TestDomainHarness.makeDomain(readOnly: true, manifestID: newest.id)
        defer { TestDomainHarness.teardown(pinnedDomain) }
        let pinnedExt = Extension(domain: pinnedDomain)

        let exp = expectation(description: "performAction")
        _ = pinnedExt.performAction(identifier: NSFileProviderExtensionActionIdentifier("org.liqui.kopiabrowser.action.PutBack"),
                              onItemsWithIdentifiers: [NSFileProviderItemIdentifier("root")]) { error in
            let nsError = error as NSError?
            XCTAssertEqual(nsError?.domain, NSFileProviderErrorDomain)
            XCTAssertEqual(nsError?.code, NSFileProviderError.noSuchItem.rawValue)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 10)
    }

    // prompts/063 (2026-08-28 tweak): with exactly one r/w domain
    // configured, PutBack goes there unconditionally and grafts at its
    // root; with two or more, it falls back to the original same-source
    // lookup and path-preserving graft. A pure function specifically so
    // this selection logic is unit-testable without a live session/XPC.

    func testResolvePutBackDestinationSingleRWDomainIgnoresSourceMatch() {
        let onlyDomain = DomainConfig(displayName: "Archive", source: "user@host:/a", readOnly: false)

        let result = Extension.resolvePutBackDestination(
            rwDomains: [onlyDomain], matchingSource: "user@host:/totally-different-source")

        XCTAssertEqual(result?.domain.id, onlyDomain.id)
        XCTAssertEqual(result?.graftAtRoot, true)
    }

    func testResolvePutBackDestinationMultipleRWDomainsRequiresSourceMatch() {
        let matching = DomainConfig(displayName: "Archive", source: "user@host:/a", readOnly: false)
        let other = DomainConfig(displayName: "Other", source: "user@host:/b", readOnly: false)

        let result = Extension.resolvePutBackDestination(
            rwDomains: [other, matching], matchingSource: "user@host:/a")

        XCTAssertEqual(result?.domain.id, matching.id)
        XCTAssertEqual(result?.graftAtRoot, false)
    }

    func testResolvePutBackDestinationMultipleRWDomainsNoMatchReturnsNil() {
        let a = DomainConfig(displayName: "A", source: "user@host:/a", readOnly: false)
        let b = DomainConfig(displayName: "B", source: "user@host:/b", readOnly: false)

        let result = Extension.resolvePutBackDestination(
            rwDomains: [a, b], matchingSource: "user@host:/c")

        XCTAssertNil(result)
    }

    func testResolvePutBackDestinationNoRWDomainsReturnsNil() {
        let result = Extension.resolvePutBackDestination(rwDomains: [], matchingSource: "user@host:/a")
        XCTAssertNil(result)
    }

    func testPerformActionUnknownIdentifierIsUnsupported() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let exp = expectation(description: "performAction")
        _ = ext.performAction(identifier: NSFileProviderExtensionActionIdentifier("org.liqui.kopiabrowser.action.Bogus"),
                              onItemsWithIdentifiers: []) { error in
            let nsError = error as NSError?
            XCTAssertEqual(nsError?.domain, NSCocoaErrorDomain)
            XCTAssertEqual(nsError?.code, NSFeatureUnsupportedError)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)
    }

    /// Commits a real manifest, to a private source. See this file's header
    /// comment.
    func testSnapshotNowFullRoundTripViaPerformAction() throws {
        let domain = try TestDomainHarness.makePrivateSourceDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        let scratch = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try Data("v1".utf8).write(to: scratch)
        defer { try? FileManager.default.removeItem(at: scratch) }

        let createExp = expectation(description: "createItem")
        var created: NSFileProviderItem?
        _ = ext.createItem(basedOn: template(name: "swifttest-ext-snapshot-\(UUID().uuidString).txt"),
                           fields: [], contents: scratch, request: NSFileProviderRequest()) { item, _, _, error in
            XCTAssertNil(error)
            created = item
            createExp.fulfill()
        }
        wait(for: [createExp], timeout: 5)
        let createdItem = try XCTUnwrap(created as? Item)

        let snapExp = expectation(description: "performAction SnapshotNow")
        _ = ext.performAction(identifier: NSFileProviderExtensionActionIdentifier("org.liqui.kopiabrowser.action.SnapshotNow"),
                              onItemsWithIdentifiers: []) { error in
            XCTAssertNil(error)
            snapExp.fulfill()
        }
        wait(for: [snapExp], timeout: 15)

        let itemExp = expectation(description: "item after snapshot")
        _ = ext.item(for: createdItem.itemIdentifier, request: NSFileProviderRequest()) { item, error in
            XCTAssertNil(error)
            XCTAssertTrue((item as? Item)?.isUploaded ?? false, "the item must be clean once its snapshot commits")
            itemExp.fulfill()
        }
        wait(for: [itemExp], timeout: 5)
    }

    // MARK: enumerator(for:) dispatch

    func testEnumeratorDispatchForWorkingSetTrashAndDirectory() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        XCTAssertTrue(try ext.enumerator(for: .workingSet, request: NSFileProviderRequest()) is WorkingSetEnumerator)
        XCTAssertTrue(try ext.enumerator(for: .trashContainer, request: NSFileProviderRequest()) is EmptyEnumerator)
        XCTAssertTrue(try ext.enumerator(for: .rootContainer, request: NSFileProviderRequest()) is DirectoryEnumerator)
    }

    // MARK: handleGoEvent

    func testHandleGoEventSnapshotCompletedSignalsWithoutThrowing() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        // The harness domain was never registered with NSFileProviderManager,
        // so signalEnumerator silently no-ops — this exercises the dispatch
        // and error-handling code, not Finder's actual signal delivery (that
        // stays tools/testsnap.sh's job).
        ext.handleGoEvent(#"{"kind":"snapshot.started"}"#)
        ext.handleGoEvent(#"{"kind":"snapshot.completed"}"#)
    }

    func testHandleGoEventConflictDetectedDoesNotThrow() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        ext.handleGoEvent(#"{"kind":"conflict.detected","note":"external snapshot advanced the source"}"#)
    }

    // prompts/158: logged at .error; must not throw or crash.
    func testHandleGoEventParkedUnresolvedDoesNotThrow() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        ext.handleGoEvent(#"{"kind":"rename.parked.unresolved","itemID":"i32","parentID":"root","name":".kopiabrowser-parked-i32-swapB.txt","parkedFrom":"swapB.txt"}"#)
    }

    func testHandleGoEventUnknownKindIsIgnored() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        ext.handleGoEvent(#"{"kind":"something.else"}"#)
    }

    func testHandleGoEventMalformedJSONIsIgnored() throws {
        let domain = try TestDomainHarness.makeDomain()
        defer { TestDomainHarness.teardown(domain) }
        let ext = Extension(domain: domain)

        ext.handleGoEvent("not json")
    }
}

/// A modifyItem template carrying tagData exactly as fileproviderd sends it
/// (Item can only carry the stored xattr; prompts/159).
private final class TagTemplate: NSObject, NSFileProviderItemProtocol {
    let itemIdentifier: NSFileProviderItemIdentifier
    let parentItemIdentifier: NSFileProviderItemIdentifier
    let filename: String
    let tagData: Data?

    init(_ id: NSFileProviderItemIdentifier, parent: NSFileProviderItemIdentifier, name: String, tagData: Data?) {
        itemIdentifier = id
        parentItemIdentifier = parent
        filename = name
        self.tagData = tagData
    }
}
