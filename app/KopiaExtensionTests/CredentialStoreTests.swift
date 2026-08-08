// CredentialStore.swift (documents/design.md §8): password storage in the App Group
// container. Tests use synthetic account strings (never a real kopia config
// path) so they can never collide with or disturb the password stored for an
// actual attached repository, and clean up the file they write.

import XCTest
@testable import KopiaExtension

final class CredentialStoreTests: XCTestCase {
    private var accountsToClean: [String] = []

    private func syntheticAccount() -> String {
        let account = "/tmp/swifttest-credential-\(UUID().uuidString)/config"
        accountsToClean.append(account)
        return account
    }

    override func tearDown() {
        // CredentialStore has no delete API; remove the file directly via the
        // same base64(account) naming scheme it uses internally, keyed off
        // the App Group container so a leftover synthetic account never
        // accumulates across test runs.
        guard let dir = FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: Shared.appGroupID)?
            .appendingPathComponent("credentials", isDirectory: true)
        else { super.tearDown(); return }

        for account in accountsToClean {
            let name = Data(account.utf8).base64EncodedString().replacingOccurrences(of: "/", with: "_")
            try? FileManager.default.removeItem(at: dir.appendingPathComponent(name))
        }
        super.tearDown()
    }

    func testSetThenGetPasswordRoundTrips() {
        let account = syntheticAccount()
        XCTAssertTrue(CredentialStore.setPassword("s3cr3t", account: account))
        XCTAssertEqual(CredentialStore.password(account: account), "s3cr3t")
    }

    func testGetPasswordForUnknownAccountReturnsNil() {
        XCTAssertNil(CredentialStore.password(account: syntheticAccount()))
    }

    func testSetPasswordOverwritesPreviousValue() {
        let account = syntheticAccount()
        XCTAssertTrue(CredentialStore.setPassword("first", account: account))
        XCTAssertTrue(CredentialStore.setPassword("second", account: account))
        XCTAssertEqual(CredentialStore.password(account: account), "second")
    }
}
