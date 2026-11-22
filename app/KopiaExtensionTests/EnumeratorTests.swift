// Enumerator.swift (prompts/design.md §6) against the P0 fixture, via TestDomainHarness.
// NSFileProviderEnumerationObserver/NSFileProviderChangeObserver are plain
// NSObject-based protocols (FileProvider/NSFileProviderEnumerating.h), so two
// small spies suffice in place of a mocking framework. Swift's importer
// renames some of these methods (didEnumerateItems: -> didEnumerate(_:),
// didUpdateItems: -> didUpdate(_:)) — the signatures below match exactly what
// Enumerator.swift itself already calls.

import FileProvider
import XCTest
@testable import KopiaExtension

private final class EnumerationObserverSpy: NSObject, NSFileProviderEnumerationObserver {
    var enumerated: [NSFileProviderItem] = []
    var finishedPage: NSFileProviderPage??
    var error: Error?
    let expectation: XCTestExpectation

    init(_ expectation: XCTestExpectation) { self.expectation = expectation }

    func didEnumerate(_ updatedItems: [NSFileProviderItem]) { enumerated += updatedItems }

    func finishEnumerating(upTo nextPage: NSFileProviderPage?) {
        finishedPage = .some(nextPage)
        expectation.fulfill()
    }

    func finishEnumeratingWithError(_ error: Error) {
        self.error = error
        expectation.fulfill()
    }
}

/// Distinct from `EnumerationObserverSpy` rather than a settable property on
/// it: an `@objc optional` protocol member's presence is fixed by whether the
/// concrete class implements it at all (`respondsToSelector`), not by any
/// runtime flag — `EnumerationObserverSpy` deliberately omits
/// `suggestedPageSize` so existing tests keep exercising the "observer
/// doesn't implement it" fallback path (prompts/073's `defaultPageSize`).
/// This subclass exists only for the "honors a real suggestedPageSize" test.
private final class PagedEnumerationObserverSpy: NSObject, NSFileProviderEnumerationObserver {
    var enumerated: [NSFileProviderItem] = []
    var finishedPage: NSFileProviderPage??
    var error: Error?
    var didEnumerateCallCounts: [Int] = []
    let suggestedPageSize: Int
    let expectation: XCTestExpectation

    init(_ expectation: XCTestExpectation, suggestedPageSize: Int) {
        self.expectation = expectation
        self.suggestedPageSize = suggestedPageSize
    }

    func didEnumerate(_ updatedItems: [NSFileProviderItem]) {
        enumerated += updatedItems
        didEnumerateCallCounts.append(updatedItems.count)
    }

    func finishEnumerating(upTo nextPage: NSFileProviderPage?) {
        finishedPage = .some(nextPage)
        expectation.fulfill()
    }

    func finishEnumeratingWithError(_ error: Error) {
        self.error = error
        expectation.fulfill()
    }
}

private final class ChangeObserverSpy: NSObject, NSFileProviderChangeObserver {
    var updated: [NSFileProviderItem] = []
    var deletedIdentifiers: [NSFileProviderItemIdentifier] = []
    var finishedAnchor: NSFileProviderSyncAnchor?
    var moreComing: Bool?
    var error: Error?
    let expectation: XCTestExpectation

    init(_ expectation: XCTestExpectation) { self.expectation = expectation }

    func didUpdate(_ updatedItems: [NSFileProviderItem]) { updated += updatedItems }

    func didDeleteItems(withIdentifiers deletedItemIdentifiers: [NSFileProviderItemIdentifier]) {
        self.deletedIdentifiers += deletedItemIdentifiers
    }

    func finishEnumeratingChanges(upTo anchor: NSFileProviderSyncAnchor, moreComing: Bool) {
        finishedAnchor = anchor
        self.moreComing = moreComing
        expectation.fulfill()
    }

    func finishEnumeratingWithError(_ error: Error) {
        self.error = error
        expectation.fulfill()
    }
}

/// Analogous to `PagedEnumerationObserverSpy` but for the change-feed
/// protocol (`suggestedBatchSize`, not `suggestedPageSize`) — for the
/// prompts/078 "honors a small batch size" test.
private final class PagedChangeObserverSpy: NSObject, NSFileProviderChangeObserver {
    var updated: [NSFileProviderItem] = []
    var didUpdateCallCounts: [Int] = []
    var deletedIdentifiers: [NSFileProviderItemIdentifier] = []
    var finishedAnchor: NSFileProviderSyncAnchor?
    var moreComing: Bool?
    var error: Error?
    let suggestedBatchSize: Int
    let expectation: XCTestExpectation

    init(_ expectation: XCTestExpectation, suggestedBatchSize: Int) {
        self.expectation = expectation
        self.suggestedBatchSize = suggestedBatchSize
    }

    func didUpdate(_ updatedItems: [NSFileProviderItem]) {
        updated += updatedItems
        didUpdateCallCounts.append(updatedItems.count)
    }

    func didDeleteItems(withIdentifiers deletedItemIdentifiers: [NSFileProviderItemIdentifier]) {
        self.deletedIdentifiers += deletedItemIdentifiers
    }

    func finishEnumeratingChanges(upTo anchor: NSFileProviderSyncAnchor, moreComing: Bool) {
        finishedAnchor = anchor
        self.moreComing = moreComing
        expectation.fulfill()
    }

    func finishEnumeratingWithError(_ error: Error) {
        self.error = error
        expectation.fulfill()
    }
}

final class EnumeratorTests: XCTestCase {
    private func makeExtension() throws -> Extension {
        Extension(domain: try TestDomainHarness.makeDomain())
    }

    // MARK: DirectoryEnumerator

    func testDirectoryEnumeratorListsRootChildren() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = DirectoryEnumerator(ext: ext, container: .rootContainer)

        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNil(spy.error)
        XCTAssertTrue(spy.enumerated.contains { $0.filename == "README.txt" })
    }

    func testDirectoryEnumeratorEmptyDirectoryNeverCallsDidEnumerate() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        // Go through ext.session() (not a separate DomainSession.open call):
        // Extension caches one session per instance, and a second independent
        // open against the same per-domain bbolt store blocks on its file lock
        // until bbolt's own open timeout — the enumerator below reaches the
        // store via this same cached session, not a new one.
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-empty-\(UUID().uuidString)",
                                                type: "d"))
        defer { try? session.deleteItem(dir.id, recursive: false) } // safe: removes the local-only record outright

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))
        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNil(spy.error)
        XCTAssertTrue(spy.enumerated.isEmpty, "the code special-cases !items.isEmpty before calling didEnumerate")
    }

    // MARK: Pagination (prompts/073)

    /// Sorted names n00000, n00001, …
    private static func names(_ count: Int) -> [String] {
        (0..<count).map { String(format: "n%05d", $0) }
    }

    private static func page(_ items: [String], from page: NSFileProviderPage, pageSize: Int) -> (chunk: ArraySlice<String>, nextPage: NSFileProviderPage?) {
        EnumerationPaging.page(items, name: { $0 }, from: page, pageSize: pageSize)
    }

    func testEnumerationPagingSlicesAndComputesNextPage() {
        let size = DirectoryEnumerator.defaultPageSize
        let items = Self.names(size * 2 + 5)

        let (page1, next1) = Self.page(items, from: NSFileProviderPage(Data()), pageSize: size)
        XCTAssertEqual(Array(page1), Array(items[0..<size]))
        guard let next1 else { return XCTFail("expected a next page after the first full page") }

        let (page2, next2) = Self.page(items, from: next1, pageSize: size)
        XCTAssertEqual(Array(page2), Array(items[size..<(size * 2)]))
        guard let next2 else { return XCTFail("expected a next page after the second full page") }

        let (page3, next3) = Self.page(items, from: next2, pageSize: size)
        XCTAssertEqual(Array(page3), Array(items[(size * 2)...]))
        XCTAssertNil(next3, "the final, partial page must report no further continuation")
    }

    func testEnumerationPagingSmallerThanOnePageReturnsEverythingWithNilNextPage() {
        let items = Self.names(10)
        let (chunk, next) = Self.page(items, from: NSFileProviderPage(Data()), pageSize: DirectoryEnumerator.defaultPageSize)
        XCTAssertEqual(Array(chunk), items)
        XCTAssertNil(next)
    }

    func testEnumerationPagingUnrecognizedPageStartsFromZero() {
        let items = Self.names(10)
        // A page that isn't one of our own (the system's initial-page
        // sentinels, an empty page, an offset page from a build before
        // prompts/164 decision 16) starts at the beginning: it may repeat
        // children, never skip one.
        for page in [NSFileProviderPage.initialPageSortedByName as NSFileProviderPage,
                     NSFileProviderPage.initialPageSortedByDate as NSFileProviderPage,
                     NSFileProviderPage(Data()),
                     NSFileProviderPage(withUnsafeBytes(of: Int64(3)) { Data($0) })] {
            let (chunk, _) = Self.page(items, from: page, pageSize: DirectoryEnumerator.defaultPageSize)
            XCTAssertEqual(Array(chunk), items, "page \(page.rawValue as NSData)")
        }
    }

    /// prompts/164 decision 16: the page is the last name sent, so a list
    /// that changed between pages resumes after that name. Before, the page
    /// was an offset: a delete before it skipped a child, a create repeated
    /// one.
    func testEnumerationPagingResumesAfterTheLastNameSent() {
        let items = ["a", "b", "c", "d", "e", "f"]
        let (first, next) = Self.page(items, from: NSFileProviderPage(Data()), pageSize: 3)
        XCTAssertEqual(Array(first), ["a", "b", "c"])
        guard let next else { return XCTFail("expected a second page") }
        XCTAssertLessThanOrEqual(next.rawValue.count, 500, "NSFileProviderEnumerating.h: a page should not exceed 500 bytes")

        let cases: [(label: String, list: [String], want: [String])] = [
            ("unchanged", items, ["d", "e", "f"]),
            ("delete before the page", ["b", "c", "d", "e", "f"], ["d", "e", "f"]),
            ("create before the page", ["0", "a", "b", "c", "d", "e", "f"], ["d", "e", "f"]),
            ("the last name sent deleted", ["a", "b", "d", "e", "f"], ["d", "e", "f"]),
            ("create after the page", ["a", "b", "c", "c2", "d", "e", "f"], ["c2", "d", "e"]),
            ("everything after it deleted", ["a", "b", "c"], []),
        ]
        for c in cases {
            XCTAssertEqual(Array(Self.page(c.list, from: next, pageSize: 3).chunk), c.want, c.label)
        }
    }

    /// The order is the names' UTF-8 bytes, the order Go sorts by
    /// (`opDirEnumerate`), not Swift's String order, so a resumed page agrees
    /// with the list it resumes.
    func testEnumerationPagingOrdersByUTF8Bytes() {
        let unsorted = ["ü", "z", "E", "e\u{301}", ".metadata_never_index", "Z", "a"]
        let sorted = unsorted.sorted(by: EnumerationPaging.byteOrder)
        XCTAssertEqual(sorted, [".metadata_never_index", "E", "Z", "a", "e\u{301}", "z", "ü"])

        let (first, next) = Self.page(sorted, from: NSFileProviderPage(Data()), pageSize: 4)
        XCTAssertEqual(Array(first), [".metadata_never_index", "E", "Z", "a"])
        guard let next else { return XCTFail("expected a second page") }
        XCTAssertEqual(Array(Self.page(sorted, from: next, pageSize: 4).chunk), ["e\u{301}", "z", "ü"])
    }

    // MARK: EnumerationPaging.chunks (prompts/078)

    func testChunksSplitsIntoBoundedGroupsCoveringEveryItemExactlyOnce() {
        let items = Array(0..<10_003)
        let chunked = EnumerationPaging.chunks(items, size: 2000)

        XCTAssertEqual(chunked.count, 6, "10,003 items at 2,000/chunk needs 6 chunks (5 full + 1 remainder)")
        XCTAssertEqual(chunked.map(\.count), [2000, 2000, 2000, 2000, 2000, 3])
        XCTAssertEqual(Array(chunked.joined()), items, "every item covered exactly once, in order")
    }

    func testChunksSmallerThanSizeReturnsOneChunk() {
        let items = Array(0..<5)
        let chunked = EnumerationPaging.chunks(items, size: 2000)
        XCTAssertEqual(chunked.count, 1)
        XCTAssertEqual(Array(chunked[0]), items)
    }

    func testChunksEmptyInputReturnsNoChunks() {
        let chunked = EnumerationPaging.chunks([Int](), size: 2000)
        XCTAssertTrue(chunked.isEmpty)
    }

    func testDirectoryEnumeratorPagesLargeDirectoryAcrossMultipleCalls() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-paged-\(UUID().uuidString)", type: "d"))
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let childCount = DirectoryEnumerator.defaultPageSize + 5
        for i in 0..<childCount {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))

        let exp1 = expectation(description: "enumerateItems page 1")
        let spy1 = EnumerationObserverSpy(exp1)
        enumerator.enumerateItems(for: spy1, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp1], timeout: 30)

        XCTAssertNil(spy1.error)
        XCTAssertEqual(spy1.enumerated.count, DirectoryEnumerator.defaultPageSize, "one didEnumerate call must never exceed the fixed page size")
        guard case .some(.some(let nextPage)) = spy1.finishedPage else {
            return XCTFail("a directory larger than one page must report a non-nil next page")
        }

        let exp2 = expectation(description: "enumerateItems page 2")
        let spy2 = EnumerationObserverSpy(exp2)
        enumerator.enumerateItems(for: spy2, startingAt: nextPage)
        wait(for: [exp2], timeout: 30)

        XCTAssertNil(spy2.error)
        XCTAssertEqual(spy2.enumerated.count, 5, "the remainder must land on the second page")
        XCTAssertEqual(spy2.finishedPage, .some(.none), "the final page must finish with a nil next page")

        let allNames = Set((spy1.enumerated + spy2.enumerated).map { $0.filename })
        XCTAssertEqual(allNames.count, childCount, "every child must be enumerated exactly once across both pages")
    }

    func testDirectoryEnumeratorHonorsObserverSuggestedPageSize() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-suggested-\(UUID().uuidString)", type: "d"))
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let childCount = 10
        for i in 0..<childCount {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))
        let exp = expectation(description: "enumerateItems")
        let spy = PagedEnumerationObserverSpy(exp, suggestedPageSize: 3)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNil(spy.error)
        XCTAssertEqual(spy.didEnumerateCallCounts, [3], "a page of a 10-item directory must respect the observer's suggestedPageSize of 3, not the 2000 default")
        guard case .some(.some) = spy.finishedPage else {
            return XCTFail("a directory larger than the suggested page size must report a non-nil next page")
        }
    }

    func testDirectoryEnumeratorCachesItemsAcrossPagesWithinOneEnumeration() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-cached-\(UUID().uuidString)", type: "d"))
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let childCount = DirectoryEnumerator.defaultPageSize + 5
        for i in 0..<childCount {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))

        let exp1 = expectation(description: "enumerateItems page 1")
        let spy1 = EnumerationObserverSpy(exp1)
        enumerator.enumerateItems(for: spy1, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp1], timeout: 30)
        guard case .some(.some(let nextPage)) = spy1.finishedPage else {
            return XCTFail("a directory larger than one page must report a non-nil next page")
        }

        // Create a new child *after* page 1 was fetched but *before* page 2 is
        // requested, against the same (still-open) enumeration. "~" sorts
        // after every other character these fixtures use, so this item is
        // guaranteed to land last in a fresh fetch regardless of the store's
        // iteration order — if caching is working, page 2 must never see it
        // (it was fetched from Go before this item existed); if the cache
        // were bypassed and each page re-fetched from Go instead, this item
        // would appear in page 2's tail slice.
        let lateItem = try session.createItem(.init(parentID: dir.id, name: "~late", type: "d"))
        defer { try? session.deleteItem(lateItem.id, recursive: false) }

        let exp2 = expectation(description: "enumerateItems page 2")
        let spy2 = EnumerationObserverSpy(exp2)
        enumerator.enumerateItems(for: spy2, startingAt: nextPage)
        wait(for: [exp2], timeout: 30)

        XCTAssertNil(spy2.error)
        XCTAssertFalse(spy2.enumerated.contains { $0.filename == "~late" }, "a page fetched after this enumeration's item list was cached must not see a directory child created afterward")
        XCTAssertEqual(spy2.enumerated.count, 5, "the cached snapshot's remainder is unaffected by the later create")
    }

    func testDirectoryEnumeratorUnknownContainerFinishesWithError() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = DirectoryEnumerator(ext: ext, container: NSFileProviderItemIdentifier("no-such-container"))

        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNotNil(spy.error)
        // NSFileProviderReplicatedExtension.h, enumeratorForContainerItemIdentifier:
        // "If the item requested containerItemIdentifier does not exist in the
        // provider, the extension should fail with NSFileProviderErrorNoSuchItem."
        let error = spy.error as NSError?
        XCTAssertEqual(error?.domain, NSFileProviderErrorDomain)
        XCTAssertEqual(error?.code, NSFileProviderError.noSuchItem.rawValue)
    }

    /// prompts/150 (120 B step 3). The same header: "This is also used to
    /// subscribe to live updates for a single document." A file or symlink
    /// container is a document, not an error: it lists no children. Before,
    /// Go's invalid-request fell through mapError to .serverUnreachable, which
    /// makes fileproviderd show an error and back off.
    func testDirectoryEnumeratorNonDirectoryContainerListsNothing() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        for path in ["README.txt", "link-to-readme"] {
            let id = try TestDomainHarness.resolveItemID(session, path: path)
            let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(id))

            let exp = expectation(description: "enumerateItems \(path)")
            let spy = EnumerationObserverSpy(exp)
            enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
            wait(for: [exp], timeout: 5)

            XCTAssertNil(spy.error, "\(path): a document container must not fail")
            XCTAssertTrue(spy.enumerated.isEmpty, "\(path): a document has no children")
            XCTAssertEqual(spy.finishedPage, .some(.none), "\(path): one empty page")
        }
    }

    // MARK: Paging guarantee (prompts/150, 120 B step 2)
    //
    // A DirectoryEnumerator fetches the child list once, sorts it by name
    // (UTF-8 bytes) and keeps it for its lifetime. So within one instance
    // every child is listed exactly once, as of the first page, even if the
    // directory changes between pages. A page is the last name sent
    // (prompts/164 decision 16; before, an offset), so a new instance resumed
    // from a saved page fetches a fresh list and resumes after that name: a
    // create or delete sorting before it neither repeats nor skips a child.
    // The tests below pin both.

    /// A directory with children d0…d5.
    private func makeSixChildDir(_ session: DomainSession) throws -> FFIItem {
        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-page-\(UUID().uuidString)", type: "d"))
        for i in 0..<6 {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }
        return dir
    }

    private func childID(_ session: DomainSession, _ dir: FFIItem, _ name: String) throws -> String {
        guard let kid = try session.enumerate(container: DomainSession.fpID(dir.id)).first(where: { $0.name == name }) else {
            throw XCTSkip("\(name) missing from the test directory")
        }
        return kid.id
    }

    /// One page of three from `enumerator`.
    private func pageOfThree(_ enumerator: DirectoryEnumerator, from page: NSFileProviderPage) -> (names: [String], next: NSFileProviderPage?) {
        let exp = expectation(description: "enumerateItems")
        let spy = PagedEnumerationObserverSpy(exp, suggestedPageSize: 3)
        enumerator.enumerateItems(for: spy, startingAt: page)
        wait(for: [exp], timeout: 10)
        XCTAssertNil(spy.error)
        guard case .some(let next) = spy.finishedPage else {
            XCTFail("enumeration did not finish")
            return (spy.enumerated.map(\.filename), nil)
        }
        return (spy.enumerated.map(\.filename), next)
    }

    func testDirectoryEnumeratorOneInstanceListsItsFirstSnapshotAcrossPages() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let dir = try makeSixChildDir(session)
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))
        let first = pageOfThree(enumerator, from: NSFileProviderPage(Data()))
        XCTAssertEqual(first.names, ["d0", "d1", "d2"])
        guard let next = first.next else { return XCTFail("expected a second page") }

        // Deletes on both sides of the offset: the cached list still has them.
        try session.deleteItem(try childID(session, dir, "d0"), recursive: false)
        try session.deleteItem(try childID(session, dir, "d4"), recursive: false)

        let second = pageOfThree(enumerator, from: next)
        XCTAssertEqual(second.names, ["d3", "d4", "d5"],
                       "one instance pages its first list: no skip, no repeat, deleted children still listed")
        XCTAssertNil(second.next)
    }

    func testDirectoryEnumeratorRecreatedResumesExactlyWhenUnchanged() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let dir = try makeSixChildDir(session)
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let first = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)),
                                from: NSFileProviderPage(Data()))
        guard let next = first.next else { return XCTFail("expected a second page") }

        let second = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)), from: next)
        XCTAssertEqual(first.names + second.names, ["d0", "d1", "d2", "d3", "d4", "d5"])
        XCTAssertNil(second.next)
    }

    func testDirectoryEnumeratorRecreatedDoesNotSkipAChildAfterADeleteBeforeThePage() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let dir = try makeSixChildDir(session)
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let first = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)),
                                from: NSFileProviderPage(Data()))
        guard let next = first.next else { return XCTFail("expected a second page") }

        try session.deleteItem(try childID(session, dir, "d0"), recursive: false)

        let second = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)), from: next)
        XCTAssertEqual(second.names, ["d3", "d4", "d5"],
                       "resumed after d2 in the fresh list [d1…d5]: d3 not skipped (an offset page skipped it)")
        XCTAssertNil(second.next)
    }

    func testDirectoryEnumeratorRecreatedDoesNotRepeatAChildAfterACreateBeforeThePage() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let dir = try makeSixChildDir(session)
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let first = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)),
                                from: NSFileProviderPage(Data()))
        guard let next = first.next else { return XCTFail("expected a second page") }

        _ = try session.createItem(.init(parentID: dir.id, name: "a-early", type: "d"))

        let second = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id)), from: next)
        XCTAssertEqual(second.names, ["d3", "d4", "d5"],
                       "resumed after d2 in the fresh list [a-early, d0…d5]: d2 not repeated (an offset page repeated it)")
        XCTAssertNil(second.next)
    }

    /// Go appends a `.git` directory's `.metadata_never_index` sentinel after
    /// the sorted children; the enumerator sorts it into place, so name pages
    /// over a recreated instance list it, and every other child, once.
    func testDirectoryEnumeratorRecreatedPagesAGitDirectoryWithItsSentinelOnce() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let top = try session.createItem(.init(parentID: "root", name: "swifttest-gitpage-\(UUID().uuidString)", type: "d"))
        defer { try? session.deleteItem(top.id, recursive: true) }
        let git = try session.createItem(.init(parentID: top.id, name: ".git", type: "d"))
        for name in ["HEAD", "config", "hooks", "objects", "refs"] {
            _ = try session.createItem(.init(parentID: git.id, name: name, type: "d"))
        }

        var names: [String] = []
        var page = NSFileProviderPage(Data())
        for _ in 0..<5 {
            let got = pageOfThree(DirectoryEnumerator(ext: ext, container: DomainSession.fpID(git.id)), from: page)
            names += got.names
            guard let next = got.next else { break }
            page = next
        }

        XCTAssertEqual(names, [".metadata_never_index", "HEAD", "config", "hooks", "objects", "refs"])
    }

    func testDirectoryEnumeratorEnumerateChangesIsANoOpEchoingTheAnchor() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = DirectoryEnumerator(ext: ext, container: .rootContainer)

        let anchor = NSFileProviderSyncAnchor(Data("probe-anchor".utf8))
        let exp = expectation(description: "enumerateChanges")
        let spy = ChangeObserverSpy(exp)
        enumerator.enumerateChanges(for: spy, from: anchor)
        wait(for: [exp], timeout: 5)

        XCTAssertEqual(spy.finishedAnchor, anchor)
        XCTAssertEqual(spy.moreComing, false)
        XCTAssertTrue(spy.updated.isEmpty)
        XCTAssertTrue(spy.deletedIdentifiers.isEmpty)
    }

    /// prompts/164 decision 17: dir.enumerateChanges keeps answering "no
    /// changes, same anchor" (changes reach fileproviderd through the working
    /// set only), even when the directory did change, and never an error such
    /// as .syncAnchorExpired (prompts/144). Whether the directory was listed
    /// first or not, and for an anchor it never handed out.
    func testDirectoryEnumeratorEnumerateChangesAnswersNoChangesAfterAChange() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()
        let dir = try makeSixChildDir(session)
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))
        _ = pageOfThree(enumerator, from: NSFileProviderPage(Data()))

        _ = try session.createItem(.init(parentID: dir.id, name: "d-new", type: "d"))
        try session.deleteItem(try childID(session, dir, "d0"), recursive: false)

        for anchor in [NSFileProviderSyncAnchor(Data()), NSFileProviderSyncAnchor(Data("1".utf8))] {
            for e in [enumerator, DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))] {
                let exp = expectation(description: "enumerateChanges")
                let spy = ChangeObserverSpy(exp)
                e.enumerateChanges(for: spy, from: anchor)
                wait(for: [exp], timeout: 5)

                XCTAssertNil(spy.error)
                XCTAssertEqual(spy.finishedAnchor, anchor)
                XCTAssertEqual(spy.moreComing, false)
                XCTAssertTrue(spy.updated.isEmpty)
                XCTAssertTrue(spy.deletedIdentifiers.isEmpty)
            }
        }
    }

    // MARK: WorkingSetEnumerator

    func testWorkingSetEnumeratorBaselineIsEmpty() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        // The enumerator opens (and hydrates/seeds) its session lazily via
        // ext.session() on first use — no separate pre-open here, which would
        // otherwise contend for the same bbolt file lock (see the comment in
        // testDirectoryEnumeratorEmptyDirectoryNeverCallsDidEnumerate).
        let enumerator = WorkingSetEnumerator(ext: ext)

        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNil(spy.error)
        // No first-class items of its own since prompts/054 removed
        // `.snapshots` — the working set carries only the change feed.
        XCTAssertTrue(spy.enumerated.isEmpty)
    }

    func testWorkingSetEnumeratorEnumerateChangesReportsNoDeltaRightAfterOpen() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = WorkingSetEnumerator(ext: ext)

        let anchor = NSFileProviderSyncAnchor(Data())
        let exp = expectation(description: "enumerateChanges")
        let spy = ChangeObserverSpy(exp)
        enumerator.enumerateChanges(for: spy, from: anchor)
        wait(for: [exp], timeout: 5)

        XCTAssertNil(spy.error)
        XCTAssertTrue(spy.updated.isEmpty)
        XCTAssertTrue(spy.deletedIdentifiers.isEmpty)
    }

    /// Reproduces the live crash (prompts/078): `WorkingSetEnumerator
    /// .enumerateChanges` delivered `changes.added` in a single
    /// `didUpdate(_:)` call, which crashed live once a large reorganization
    /// pushed a poll's pending-change count past FileProvider's 20,000-item
    /// per-call cap — the same assertion prompts/073 fixed for
    /// `DirectoryEnumerator`, just on the change-feed delivery calls
    /// instead of the initial listing.
    ///
    /// Local creates only reach this feed once a snapshot commits them (they
    /// are deliberately not echoed per write, prompts/114), so the test commits
    /// one, to a private source.
    func testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize() throws {
        let ext = Extension(domain: try TestDomainHarness.makePrivateSourceDomain())
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-changes-\(UUID().uuidString)", type: "d"))

        let childCount = 10
        for i in 0..<childCount {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }

        try session.snapshotNow()

        // prompts/161: each reply (one finish) carries at most the batch
        // size and says moreComing until the pending changes are drained;
        // fileproviderd then asks again from the anchor it was handed.
        let enumerator = WorkingSetEnumerator(ext: ext)
        var anchor = NSFileProviderSyncAnchor(Data())
        var seen = Set<String>()
        var replies = 0
        var lastAnchor: Int64 = -1
        while true {
            replies += 1
            guard replies <= 100 else { return XCTFail("moreComing never ended") }
            let exp = expectation(description: "enumerateChanges \(replies)")
            let spy = PagedChangeObserverSpy(exp, suggestedBatchSize: 3)
            enumerator.enumerateChanges(for: spy, from: anchor)
            wait(for: [exp], timeout: 10)

            XCTAssertNil(spy.error)
            XCTAssertTrue(spy.didUpdateCallCounts.allSatisfy { $0 <= 3 },
                          "no single didUpdate call may exceed the observer's suggestedBatchSize of 3, got \(spy.didUpdateCallCounts)")
            XCTAssertLessThanOrEqual(spy.updated.count + spy.deletedIdentifiers.count, 3,
                                     "reply \(replies) exceeds the suggestedBatchSize of 3")
            for item in spy.updated { seen.insert(item.itemIdentifier.rawValue) }
            guard let finished = spy.finishedAnchor, let more = spy.moreComing else {
                return XCTFail("reply \(replies) didn't finish")
            }
            if !spy.updated.isEmpty || !spy.deletedIdentifiers.isEmpty {
                let a = Int64(String(decoding: finished.rawValue, as: UTF8.self)) ?? -1
                XCTAssertGreaterThan(a, lastAnchor, "reply \(replies)'s anchor must move forward")
                lastAnchor = a
            }
            anchor = finished
            if !more { break }
        }

        XCTAssertGreaterThan(replies, 1,
                             "more than 3 pending changes (created \(childCount) + their parent) must be delivered across several replies, not one")
        XCTAssertTrue(seen.contains(DomainSession.fpID(dir.id).rawValue), "the created directory was never reported")
        XCTAssertGreaterThanOrEqual(seen.count, childCount + 1, "every created item is reported: got \(seen.count)")
    }

    func testWorkingSetEnumeratorCurrentSyncAnchorMatchesSession() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = WorkingSetEnumerator(ext: ext)

        let exp = expectation(description: "currentSyncAnchor")
        var received: NSFileProviderSyncAnchor?
        enumerator.currentSyncAnchor { anchor in
            received = anchor
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)

        // Fetch the comparison value through ext.session() (the same cached
        // session the enumerator itself just opened), not a fresh
        // DomainSession.open — a second independent open would block on
        // bbolt's file lock.
        let expected = try ext.session().workingSetAnchor()
        XCTAssertEqual(received, NSFileProviderSyncAnchor(Data(expected.utf8)))
    }

    /// prompts/147 (121 item 3): no session and nothing handed out yet → nil,
    /// never the old "0", which is behind any anchor fileproviderd holds.
    func testWorkingSetEnumeratorCurrentSyncAnchorIsNilWhenSessionUnavailableAndNothingHandedOut() throws {
        let domain = try TestDomainHarness.makeDomain()
        TestDomainHarness.teardown(domain) // remove the DomainConfig before Extension ever opens a session
        let ext = Extension(domain: domain)
        let enumerator = WorkingSetEnumerator(ext: ext)

        let exp = expectation(description: "currentSyncAnchor")
        var received: NSFileProviderSyncAnchor?? = .none
        enumerator.currentSyncAnchor { anchor in
            received = .some(anchor)
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)

        XCTAssertNotNil(received, "completion handler not called")
        XCTAssertNil(received ?? nil)
    }

    /// prompts/147 (121 item 3): no session, but this process already handed
    /// out anchor 7 → answer 7, not something older.
    func testWorkingSetEnumeratorCurrentSyncAnchorFallsBackToHighestHandedOut() throws {
        let domain = try TestDomainHarness.makeDomain()
        TestDomainHarness.teardown(domain)
        let ext = Extension(domain: domain)
        let enumerator = WorkingSetEnumerator(ext: ext)
        let id = domain.identifier.rawValue
        WorkingSetAnchorWatermark.handOut("7", domain: id)
        WorkingSetAnchorWatermark.handOut("3", domain: id) // lower: doesn't lower the watermark

        let exp = expectation(description: "currentSyncAnchor")
        var received: NSFileProviderSyncAnchor?
        enumerator.currentSyncAnchor { anchor in
            received = anchor
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)

        XCTAssertEqual(received, NSFileProviderSyncAnchor(Data("7".utf8)))
    }

    /// The anchor a change reply finishes with counts as handed out.
    func testWorkingSetEnumeratorEnumerateChangesRecordsTheFinishedAnchor() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = WorkingSetEnumerator(ext: ext)

        let exp = expectation(description: "enumerateChanges")
        let spy = ChangeObserverSpy(exp)
        enumerator.enumerateChanges(for: spy, from: NSFileProviderSyncAnchor(Data()))
        wait(for: [exp], timeout: 10)

        XCTAssertNil(spy.error)
        let finished = spy.finishedAnchor.map { String(decoding: $0.rawValue, as: UTF8.self) }
        XCTAssertNotNil(finished)
        XCTAssertEqual(WorkingSetAnchorWatermark.last(domain: ext.domain.identifier.rawValue), finished)
    }

    // MARK: I1: enumerateItems and item(for:) agree (prompts/120 A, 146)

    /// Every NSFileProviderItem property we set, as text, so two items can be
    /// compared field by field.
    private static func properties(_ item: Item) -> [String: String] {
        let xattrs = item.extendedAttributes.keys.sorted()
            .map { "\($0)=\(item.extendedAttributes[$0]!.base64EncodedString())" }
            .joined(separator: ",")
        return [
            "itemIdentifier": item.itemIdentifier.rawValue,
            "parentItemIdentifier": item.parentItemIdentifier.rawValue,
            "filename": item.filename,
            "contentType": item.contentType.identifier,
            "documentSize": item.documentSize.map { "\($0)" } ?? "nil",
            "symlinkTargetPath": item.symlinkTargetPath ?? "nil",
            "contentModificationDate": item.contentModificationDate.map { "\($0.timeIntervalSince1970)" } ?? "nil",
            "isUploaded": "\(item.isUploaded)",
            "isUploading": "\(item.isUploading)",
            "contentVersion": item.itemVersion.contentVersion.base64EncodedString(),
            "metadataVersion": item.itemVersion.metadataVersion.base64EncodedString(),
            "capabilities": "\(item.capabilities.rawValue)",
            "fileSystemFlags": "\(item.fileSystemFlags.rawValue)",
            "extendedAttributes": xattrs,
            "tagData": item.tagData?.base64EncodedString() ?? "nil",
            "contentPolicy": "\(item.contentPolicy.rawValue)",
        ]
    }

    private func enumerateAll(_ ext: Extension, _ container: NSFileProviderItemIdentifier) -> [Item] {
        let enumerator = DirectoryEnumerator(ext: ext, container: container)
        let exp = expectation(description: "enumerate \(container.rawValue)")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 30)
        XCTAssertNil(spy.error, "enumerating \(container.rawValue)")
        XCTAssertEqual(spy.finishedPage, .some(nil), "\(container.rawValue) needs more than one page")
        return spy.enumerated.compactMap { $0 as? Item }
    }

    private func itemFor(_ ext: Extension, _ identifier: NSFileProviderItemIdentifier) -> Item? {
        let exp = expectation(description: "item(for: \(identifier.rawValue))")
        var got: Item?
        _ = ext.item(for: identifier, request: NSFileProviderRequest()) { item, error in
            XCTAssertNil(error, "item(for: \(identifier.rawValue))")
            got = item as? Item
            exp.fulfill()
        }
        wait(for: [exp], timeout: 30)
        return got
    }

    /// Walks the whole tree through DirectoryEnumerator, checks every listed
    /// item against item(for:), and returns the listed items' properties by
    /// path.
    private func walkConsistent(_ ext: Extension, label: String) -> [String: [String: String]] {
        var all: [String: [String: String]] = [:]

        func walk(_ container: NSFileProviderItemIdentifier, _ dirPath: String) {
            for listed in enumerateAll(ext, container) {
                let path = dirPath.isEmpty ? listed.filename : dirPath + "/" + listed.filename
                let props = Self.properties(listed)
                XCTAssertEqual(listed.parentItemIdentifier, container, "\(label): \(path) parent")
                if let got = itemFor(ext, listed.itemIdentifier) {
                    let other = Self.properties(got)
                    for key in props.keys.sorted() where props[key] != other[key] {
                        XCTFail("\(label): \(path): \(key): enumerateItems \(props[key]!) ≠ item(for:) \(other[key] ?? "missing")")
                    }
                } else {
                    XCTFail("\(label): \(path): item(for:) returned no Item")
                }
                all[path] = props
                if listed.contentType == .folder {
                    walk(listed.itemIdentifier, path)
                }
            }
        }

        walk(.rootContainer, "")
        return all
    }

    /// prompts/120 I1 through Item: on a fresh store (base children answered
    /// by Go's itemFromDirEntry) and after the session is reopened (records),
    /// every property of every fixture item is the same from
    /// DirectoryEnumerator and from item(for:), and the same in both passes.
    func testEnumeratedItemsMatchItemForOnFreshAndReopenedStore() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }

        let fresh = walkConsistent(ext, label: "fresh store")
        XCTAssertNotNil(fresh["meta/xattr.txt"])
        XCTAssertNotNil(fresh["link-to-readme"])
        let readWrite: NSFileProviderItemCapabilities = [.allowsReading, .allowsWriting, .allowsRenaming,
                                                         .allowsReparenting, .allowsDeleting, .allowsTrashing]
        XCTAssertEqual(fresh["README.txt"]?["capabilities"], "\(readWrite.rawValue)",
                       "a r/w domain's file must have r/w capabilities")

        ext.invalidate() // never mutated, so close()'s flush is a no-op
        let reopened = walkConsistent(ext, label: "reopened")

        for path in Set(fresh.keys).union(reopened.keys).sorted() {
            guard let a = fresh[path], let b = reopened[path] else {
                XCTFail("\(path) listed in only one pass")
                continue
            }
            for key in a.keys.sorted() where a[key] != b[key] {
                XCTFail("\(path): \(key) changed across reopen: \(a[key]!) → \(b[key] ?? "missing")")
            }
        }
    }

    // MARK: EmptyEnumerator

    func testEmptyEnumeratorFinishesWithNoItems() {
        let enumerator = EmptyEnumerator()
        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertTrue(spy.enumerated.isEmpty)
        XCTAssertNil(spy.error)
    }

    func testEmptyEnumeratorEnumerateChangesEchoesTheAnchor() {
        let enumerator = EmptyEnumerator()
        let anchor = NSFileProviderSyncAnchor(Data("probe".utf8))
        let exp = expectation(description: "enumerateChanges")
        let spy = ChangeObserverSpy(exp)
        enumerator.enumerateChanges(for: spy, from: anchor)
        wait(for: [exp], timeout: 5)

        XCTAssertEqual(spy.finishedAnchor, anchor)
        XCTAssertEqual(spy.moreComing, false)
    }

    // MARK: prompts/162 measurement lines

    /// The exact lines gokopiafp/cmd/feedloss parses (its testdata uses the
    /// same strings): change one, change both.
    func testFeedLogLineFormats() throws {
        let json = #"{"added":[],"removed":["i1","i2"],"anchor":"7","more":true,"rebaseMarked":3,"fromRebase":2}"#
        let c = try JSONDecoder().decode(DomainSession.WorkingSetChanges.self, from: Data(json.utf8))
        XCTAssertFalse(FeedLog.isEmpty(c))
        XCTAssertEqual(FeedLog.reply(c, batchSize: 200, from: "6"),
                       "workingSet.changes: +0 -2 (more) batch 200 anchor=7 from=6 fromRebase=2 rebaseMarked=3")
        XCTAssertEqual(FeedLog.finished("7"), "workingSet.finished anchor=7")
        XCTAssertEqual(FeedLog.gap(FeedGap(from: "5", built: "7", ahead: nil, updated: 0, removed: 2, fromRebase: 2)),
                       "FEED GAP W2 W3 from=5 built=7 lost +0 -2 fromRebase=2")
        XCTAssertEqual(FeedLog.gap(FeedGap(from: "9", built: "7", ahead: true, updated: 0, removed: 0, fromRebase: 0)),
                       "FEED GAP ahead from=9 built=7")
        XCTAssertEqual(FeedLog.lostAtCrash(FeedLoss(updated: 1, removed: 2, fromRebase: 2)),
                       "FEED LOST AT CRASH W3 +1 -2 fromRebase=2")
        XCTAssertEqual(FeedLog.lostAtCrash(FeedLoss(updated: 1, removed: 0, fromRebase: 0)),
                       "FEED LOST AT CRASH pending +1 -0 fromRebase=0")

        let empty = try JSONDecoder().decode(DomainSession.WorkingSetChanges.self, from: Data(#"{"anchor":"7"}"#.utf8))
        XCTAssertTrue(FeedLog.isEmpty(empty))
        XCTAssertEqual(FeedLog.reply(empty, batchSize: 200, from: nil),
                       "workingSet.changes: +0 -0 batch 200 anchor=7 from=- fromRebase=0 rebaseMarked=0")
    }
}
