// Tests must never write to the production keychain service (prompts/013):
// its items sync through iCloud Keychain by default. Hosted in the signed app.

import XCTest
@testable import KopiaExtension

final class CredentialIsolationTests: XCTestCase {
    private let account = "/tmp/isolation-test-\(UUID().uuidString)/config"

    override func tearDown() {
        CredentialStore.storage.remove(account: account)
        super.tearDown()
    }

    func testFacadeUsesAnIsolatedStoreUnderTest() {
        XCTAssertTrue(CredentialStore.setPassword("isolated", account: account))
        XCTAssertEqual(CredentialStore.password(account: account), "isolated")

        // The production service must not have received it.
        XCTAssertNotEqual(KeychainBackend().read(account: account), .found("isolated"))
    }
}
