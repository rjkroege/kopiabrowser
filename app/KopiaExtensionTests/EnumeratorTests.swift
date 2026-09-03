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

    func testEnumerationPagingSlicesAndComputesNextPage() {
        let items = Array(0..<(DirectoryEnumerator.maxPageSize * 2 + 5))

        let (page1, next1) = EnumerationPaging.page(items, from: NSFileProviderPage(Data()), pageSize: DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(page1.count, DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(Array(page1), Array(0..<DirectoryEnumerator.maxPageSize))
        guard let next1 else { return XCTFail("expected a next page after the first full page") }

        let (page2, next2) = EnumerationPaging.page(items, from: next1, pageSize: DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(page2.count, DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(Array(page2), Array(DirectoryEnumerator.maxPageSize..<(DirectoryEnumerator.maxPageSize * 2)))
        guard let next2 else { return XCTFail("expected a next page after the second full page") }

        let (page3, next3) = EnumerationPaging.page(items, from: next2, pageSize: DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(Array(page3), Array((DirectoryEnumerator.maxPageSize * 2)..<items.count))
        XCTAssertNil(next3, "the final, partial page must report no further continuation")
    }

    func testEnumerationPagingSmallerThanOnePageReturnsEverythingWithNilNextPage() {
        let items = Array(0..<10)
        let (chunk, next) = EnumerationPaging.page(items, from: NSFileProviderPage(Data()), pageSize: DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(Array(chunk), items)
        XCTAssertNil(next)
    }

    func testEnumerationPagingUnrecognizedPageStartsFromZero() {
        let items = Array(0..<10)
        // A page that isn't one of our own 8-byte offsets (e.g. the system's
        // initial-page sentinels) must be treated as "start at 0", not crash
        // or skip items.
        let (chunk, _) = EnumerationPaging.page(items, from: NSFileProviderPage.initialPageSortedByName as NSFileProviderPage, pageSize: DirectoryEnumerator.maxPageSize)
        XCTAssertEqual(Array(chunk), items)
    }

    func testDirectoryEnumeratorPagesLargeDirectoryAcrossMultipleCalls() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let session = try ext.session()

        let dir = try session.createItem(.init(parentID: "root", name: "swifttest-paged-\(UUID().uuidString)", type: "d"))
        defer { try? session.deleteItem(dir.id, recursive: true) }

        let childCount = DirectoryEnumerator.maxPageSize + 5
        for i in 0..<childCount {
            _ = try session.createItem(.init(parentID: dir.id, name: "d\(i)", type: "d"))
        }

        let enumerator = DirectoryEnumerator(ext: ext, container: DomainSession.fpID(dir.id))

        let exp1 = expectation(description: "enumerateItems page 1")
        let spy1 = EnumerationObserverSpy(exp1)
        enumerator.enumerateItems(for: spy1, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp1], timeout: 30)

        XCTAssertNil(spy1.error)
        XCTAssertEqual(spy1.enumerated.count, DirectoryEnumerator.maxPageSize, "one didEnumerate call must never exceed the fixed page size")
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

    func testDirectoryEnumeratorUnknownContainerFinishesWithError() throws {
        let ext = try makeExtension()
        defer { TestDomainHarness.teardown(ext.domain) }
        let enumerator = DirectoryEnumerator(ext: ext, container: NSFileProviderItemIdentifier("no-such-container"))

        let exp = expectation(description: "enumerateItems")
        let spy = EnumerationObserverSpy(exp)
        enumerator.enumerateItems(for: spy, startingAt: NSFileProviderPage(Data()))
        wait(for: [exp], timeout: 5)

        XCTAssertNotNil(spy.error)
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

    func testWorkingSetEnumeratorCurrentSyncAnchorFallsBackToZeroWhenSessionUnavailable() throws {
        let domain = try TestDomainHarness.makeDomain()
        TestDomainHarness.teardown(domain) // remove the DomainConfig before Extension ever opens a session
        let ext = Extension(domain: domain)
        let enumerator = WorkingSetEnumerator(ext: ext)

        let exp = expectation(description: "currentSyncAnchor")
        var received: NSFileProviderSyncAnchor?
        enumerator.currentSyncAnchor { anchor in
            received = anchor
            exp.fulfill()
        }
        wait(for: [exp], timeout: 5)

        XCTAssertEqual(received, NSFileProviderSyncAnchor(Data("0".utf8)))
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
}
