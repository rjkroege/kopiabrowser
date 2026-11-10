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
            XCTAssertEqual(resultRange, NSRange(location: 0, length: 4096))
            XCTAssertGreaterThanOrEqual(bytes.count, 4096)
            XCTAssertEqual(bytes.prefix(4096), v2.prefix(4096))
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

    // MARK: makeItem

    func testMakeItemReflectsDomainReadOnlyFlag() throws {
        let rw = try TestDomainHarness.makeDomain(readOnly: false)
        defer { TestDomainHarness.teardown(rw) }
        let extRW = Extension(domain: rw)
        let rootRW = try extRW.session().item(identifier: .rootContainer)
        XCTAssertFalse(extRW.makeItem(rootRW).readOnlyDomain)

        let ro = try TestDomainHarness.makeDomain(readOnly: true)
        defer { TestDomainHarness.teardown(ro) }
        let extRO = Extension(domain: ro)
        let rootRO = try extRO.session().item(identifier: .rootContainer)
        XCTAssertTrue(extRO.makeItem(rootRO).readOnlyDomain)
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
