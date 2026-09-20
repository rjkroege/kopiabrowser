// CredentialStorage (prompts/013): backend selection, migration from the
// legacy file store, and the -34018 fallback, against in-memory fakes. No real
// Keychain or file is touched; real SecItem* calls are exercised separately by
// a test hosted in the signed app.

import XCTest
@testable import KopiaExtension

private final class FakeBackend: CredentialBackend {
    var items: [String: String] = [:]
    var unavailable = false
    var failWrites = false
    var writes = 0
    var removes = 0

    func read(account: String) -> CredentialLookup {
        if unavailable { return .unavailable }
        return items[account].map(CredentialLookup.found) ?? .missing
    }

    func write(_ password: String, account: String) -> CredentialWrite {
        writes += 1
        if unavailable { return .unavailable }
        if failWrites { return .failed }
        items[account] = password
        return .stored
    }

    @discardableResult
    func remove(account: String) -> Bool {
        removes += 1
        items[account] = nil
        return true
    }
}

final class CredentialStorageTests: XCTestCase {
    private let account = "/tmp/fake/config"

    func testSetWritesPrimaryAndRemovesLegacyCopy() {
        let kc = FakeBackend(), file = FakeBackend()
        file.items[account] = "old"
        let s = CredentialStorage(primary: kc, legacy: file)

        XCTAssertTrue(s.setPassword("new", account: account))
        XCTAssertEqual(kc.items[account], "new")
        XCTAssertNil(file.items[account], "no plaintext copy may linger")
    }

    func testReadPrefersPrimary() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.items[account] = "kc"; file.items[account] = "file"
        let s = CredentialStorage(primary: kc, legacy: file)
        XCTAssertEqual(s.password(account: account), "kc")
    }

    func testMigratesLegacyFileIntoPrimaryThenStopsReadingIt() {
        let kc = FakeBackend(), file = FakeBackend()
        file.items[account] = "legacy"
        let s = CredentialStorage(primary: kc, legacy: file)

        XCTAssertEqual(s.password(account: account), "legacy")
        XCTAssertEqual(kc.items[account], "legacy")
        XCTAssertNil(file.items[account], "legacy file deleted after verified migration")
        XCTAssertEqual(s.password(account: account), "legacy", "second read comes from the primary")
    }

    func testFailedMigrationWriteKeepsLegacyFile() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.failWrites = true
        file.items[account] = "legacy"
        let s = CredentialStorage(primary: kc, legacy: file)

        XCTAssertEqual(s.password(account: account), "legacy")
        XCTAssertEqual(file.items[account], "legacy", "never delete the only copy")
    }

    func testMissingEverywhereReturnsNil() {
        let s = CredentialStorage(primary: FakeBackend(), legacy: FakeBackend())
        XCTAssertNil(s.password(account: account))
    }

    func testUnavailablePrimaryFallsBackToFileForReadAndWrite() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.unavailable = true
        let s = CredentialStorage(primary: kc, legacy: file)

        XCTAssertTrue(s.setPassword("pw", account: account))
        XCTAssertEqual(file.items[account], "pw")
        XCTAssertEqual(s.password(account: account), "pw")
        XCTAssertTrue(kc.items.isEmpty)
    }

    func testFilePrimaryHasNoLegacy() {
        let file = FakeBackend()
        let s = CredentialStorage(primary: file, legacy: nil)
        XCTAssertTrue(s.setPassword("pw", account: account))
        XCTAssertEqual(s.password(account: account), "pw")
    }

    func testFailedPrimaryWriteReportsFailureWithoutFallback() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.failWrites = true
        let s = CredentialStorage(primary: kc, legacy: file)
        XCTAssertFalse(s.setPassword("pw", account: account))
        XCTAssertTrue(file.items.isEmpty)
    }

    func testTransientReadFailureDoesNotTouchLegacy() {
        // .failed (e.g. keychain locked before first unlock) must not fall
        // through to migration and must not delete anything.
        final class Failing: CredentialBackend {
            func read(account: String) -> CredentialLookup { .failed }
            func write(_ p: String, account: String) -> CredentialWrite { .failed }
            func remove(account: String) -> Bool { true }
        }
        let file = FakeBackend()
        file.items[account] = "legacy"
        let s = CredentialStorage(primary: Failing(), legacy: file)
        XCTAssertNil(s.password(account: account))
        XCTAssertEqual(file.items[account], "legacy")
        XCTAssertEqual(file.removes, 0)
    }

    // MARK: rewrite (sync setting changes)

    func testRewriteKeepsThePassword() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.items[account] = "pw"
        let s = CredentialStorage(primary: kc, legacy: file)
        XCTAssertEqual(s.rewrite(account: account), .rewritten)
        XCTAssertEqual(kc.items[account], "pw")
        XCTAssertGreaterThanOrEqual(kc.removes, 1, "re-added, not updated in place")
        XCTAssertTrue(file.items.isEmpty)
    }

    func testRewriteWithNothingStoredIsANoOp() {
        let kc = FakeBackend()
        let s = CredentialStorage(primary: kc, legacy: FakeBackend())
        XCTAssertEqual(s.rewrite(account: account), .nothingToRewrite)
        XCTAssertEqual(kc.removes, 0)
    }

    func testFailedRewriteParksPasswordAndNextReadMigratesItBack() {
        let kc = FakeBackend(), file = FakeBackend()
        kc.items[account] = "pw"
        let s = CredentialStorage(primary: kc, legacy: file)
        kc.failWrites = true

        XCTAssertEqual(s.rewrite(account: account), .failed)
        XCTAssertNil(kc.items[account])
        XCTAssertEqual(file.items[account], "pw", "never lose the only copy")

        kc.failWrites = false
        XCTAssertEqual(s.password(account: account), "pw")
        XCTAssertEqual(kc.items[account], "pw")
        XCTAssertNil(file.items[account])
    }

    func testSyncSettingDefaultsOnAndPersists() {
        let key = Shared.syncCredentialsKey
        let before = Shared.defaults.object(forKey: key)
        defer { Shared.defaults.set(before, forKey: key) }

        Shared.defaults.removeObject(forKey: key)
        XCTAssertTrue(Shared.syncCredentialsViaICloud, "on by default")
        Shared.syncCredentialsViaICloud = false
        XCTAssertFalse(Shared.syncCredentialsViaICloud)
    }
}

