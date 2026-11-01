import KopiaExtension
import XCTest

@testable import KopiaBrowser

final class HardLinkAuditTests: XCTestCase {
    private var root: URL!

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: root.appendingPathComponent("sub"), withIntermediateDirectories: true)
    }

    override func tearDownWithError() throws {
        try FileManager.default.removeItem(at: root)
    }

    private func write(_ name: String) throws {
        try Data("x".utf8).write(to: root.appendingPathComponent(name))
    }

    private func link(_ from: String, _ to: String) throws {
        try FileManager.default.linkItem(at: root.appendingPathComponent(from), to: root.appendingPathComponent(to))
    }

    func testCleanTree() throws {
        try write("a")
        try write("sub/b")
        try FileManager.default.createSymbolicLink(
            at: root.appendingPathComponent("s"), withDestinationURL: root.appendingPathComponent("a"))

        let result = try XCTUnwrap(HardLinkAudit.run(root: root.path))

        XCTAssertTrue(result.isClean)
        XCTAssertEqual(result.entries, 4) // sub, a, s, sub/b
    }

    func testLinksInsideTheTreeAreReportedAcrossDirectories() throws {
        try write("a")
        try link("a", "sub/b")
        try write("c")

        let result = try XCTUnwrap(HardLinkAudit.run(root: root.path))

        XCTAssertFalse(result.isClean)
        XCTAssertEqual(result.linked.map(\.names), [["a", "sub/b"]])
    }

    func testAnOutsideNameAloneLosesNothing() throws {
        try write("a")
        let outside = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.linkItem(at: root.appendingPathComponent("a"), to: outside)
        defer { try? FileManager.default.removeItem(at: outside) }

        let result = try XCTUnwrap(HardLinkAudit.run(root: root.path))

        XCTAssertTrue(result.isClean)
    }

    func testUnreadableDirectoryIsNotClean() throws {
        let locked = root.appendingPathComponent("sub")
        try FileManager.default.setAttributes([.posixPermissions: 0], ofItemAtPath: locked.path)
        defer { try? FileManager.default.setAttributes([.posixPermissions: 0o755], ofItemAtPath: locked.path) }

        let result = try XCTUnwrap(HardLinkAudit.run(root: root.path))

        XCTAssertEqual(result.failures.map(\.path), ["sub"])
        XCTAssertFalse(result.isClean)
    }

    func testMissingRootIsNotClean() throws {
        let result = try XCTUnwrap(HardLinkAudit.run(root: root.appendingPathComponent("gone").path))

        XCTAssertFalse(result.isClean)
    }

    func testCancelledRunReturnsNil() {
        XCTAssertNil(HardLinkAudit.run(root: root.path, isCancelled: { true }))
    }
}

@MainActor
final class UnmountControllerTests: XCTestCase {
    private var root: URL!
    private let config = DomainConfig(id: "d1", displayName: "d", source: "u@h:/s", readOnly: false)

    override func setUpWithError() throws {
        root = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: root, withIntermediateDirectories: true)
        try Data("x".utf8).write(to: root.appendingPathComponent("a"))
    }

    override func tearDownWithError() throws {
        try FileManager.default.removeItem(at: root)
    }

    private func settle(_ controller: UnmountController) async {
        for _ in 0..<500 {
            if case .checking = controller.phase {
                try? await Task.sleep(nanoseconds: 10_000_000)
            } else {
                return
            }
        }
        XCTFail("the check did not finish")
    }

    func testCleanCheckUnmounts() async {
        let root = self.root!
        let controller = UnmountController(resolveRoot: { _ in root })
        var removed: [String] = []

        controller.request(config) { removed.append($0.id) }
        controller.checkAndUnmount(config)
        await settle(controller)

        XCTAssertEqual(removed, ["d1"])
        guard case .idle = controller.phase else { return XCTFail("\(controller.phase)") }
    }

    func testLinkedFilesReportAndDoNotUnmount() async throws {
        try FileManager.default.linkItem(at: root.appendingPathComponent("a"), to: root.appendingPathComponent("b"))
        let root = self.root!
        let controller = UnmountController(resolveRoot: { _ in root })
        var removed: [String] = []

        controller.request(config) { removed.append($0.id) }
        controller.checkAndUnmount(config)
        await settle(controller)

        XCTAssertEqual(removed, [])
        guard case .report(_, let result) = controller.phase else { return XCTFail("\(controller.phase)") }
        XCTAssertEqual(result.linked.map(\.names), [["a", "b"]])

        controller.force()
        XCTAssertEqual(removed, ["d1"])
    }

    func testRootFailureDoesNotUnmount() async {
        let controller = UnmountController(resolveRoot: { _ in throw CocoaError(.fileNoSuchFile) })
        var removed: [String] = []

        controller.request(config) { removed.append($0.id) }
        controller.checkAndUnmount(config)
        await settle(controller)

        XCTAssertEqual(removed, [])
        guard case .report(_, let result) = controller.phase else { return XCTFail("\(controller.phase)") }
        XCTAssertEqual(result.failures.map(\.path), ["d"])
    }

    func testRepositorySwitchChecksEveryDomain() async throws {
        let second = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: second, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: second) }
        try Data("x".utf8).write(to: second.appendingPathComponent("a"))
        try FileManager.default.linkItem(at: second.appendingPathComponent("a"), to: second.appendingPathComponent("b"))

        let root = self.root!
        let other = DomainConfig(id: "d2", displayName: "e", source: "u@h:/t", readOnly: false)
        let controller = UnmountController(resolveRoot: { $0.id == "d1" ? root : second })
        var switched = 0, cancelled = 0

        controller.check(.repositorySwitch([config, other]), proceed: { switched += 1 }, cancelled: { cancelled += 1 })
        await settle(controller)

        XCTAssertEqual(switched, 0)
        guard case .report(_, let result) = controller.phase else { return XCTFail("\(controller.phase)") }
        XCTAssertEqual(result.linked.map(\.names), [["e: a", "e: b"]])

        controller.cancel()
        XCTAssertEqual(cancelled, 1)
        XCTAssertEqual(switched, 0)
    }

    func testCleanRepositorySwitchProceeds() async {
        let root = self.root!
        let controller = UnmountController(resolveRoot: { _ in root })
        var switched = 0

        controller.check(.repositorySwitch([config]), proceed: { switched += 1 }, cancelled: {})
        await settle(controller)

        XCTAssertEqual(switched, 1)
    }

    func testCancelLeavesTheDomainMounted() {
        let root = self.root!
        let controller = UnmountController(resolveRoot: { _ in root })
        var removed: [String] = []

        controller.request(config) { removed.append($0.id) }
        controller.cancel()

        XCTAssertEqual(removed, [])
        guard case .idle = controller.phase else { return XCTFail("\(controller.phase)") }
    }
}
