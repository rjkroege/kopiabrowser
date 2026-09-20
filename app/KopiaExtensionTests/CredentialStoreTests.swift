// FileBackend + CredentialStorage round trips (prompts/design.md §8). Uses a
// temporary directory, never the App Group container: an unhosted xctest
// process is denied that container by macOS (TCC AppData), and tests must not
// be able to disturb the password stored for an actual attached repository.

import XCTest
@testable import KopiaExtension

final class CredentialStoreTests: XCTestCase {
    private var dir: URL!
    private var store: CredentialStorage!

    override func setUp() {
        super.setUp()
        dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("swifttest-credentials-\(UUID().uuidString)", isDirectory: true)
        store = CredentialStorage(primary: FileBackend(directory: dir), legacy: nil)
    }

    override func tearDown() {
        try? FileManager.default.removeItem(at: dir)
        super.tearDown()
    }

    private let account = "/tmp/swifttest/config"

    func testSetThenGetPasswordRoundTrips() {
        XCTAssertTrue(store.setPassword("s3cr3t", account: account))
        XCTAssertEqual(store.password(account: account), "s3cr3t")
    }

    func testGetPasswordForUnknownAccountReturnsNil() {
        XCTAssertNil(store.password(account: account))
    }

    func testSetPasswordOverwritesPreviousValue() {
        XCTAssertTrue(store.setPassword("first", account: account))
        XCTAssertTrue(store.setPassword("second", account: account))
        XCTAssertEqual(store.password(account: account), "second")
    }

    func testFileIsOwnerOnly() throws {
        XCTAssertTrue(store.setPassword("x", account: account))
        let name = Data(account.utf8).base64EncodedString().replacingOccurrences(of: "/", with: "_")
        let attrs = try FileManager.default.attributesOfItem(atPath: dir.appendingPathComponent(name).path)
        XCTAssertEqual(attrs[.posixPermissions] as? Int, 0o600)
    }

    func testRemoveDeletesTheFile() {
        XCTAssertTrue(store.setPassword("x", account: account))
        store.remove(account: account)
        XCTAssertNil(store.password(account: account))
    }
}
