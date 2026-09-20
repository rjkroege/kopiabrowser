// KeychainBackend against the REAL data-protection keychain (prompts/013).
// Hosted in the signed KopiaBrowser app (TEST_HOST/BUNDLE_LOADER) so the
// keychain-access-groups entitlement is in effect. Each test uses its own
// throwaway service and NEVER creates a synchronizable item, so it cannot
// touch or pollute the user's real iCloud-synced repository password.

import XCTest
@testable import KopiaExtension
@testable import KopiaBrowser

final class KeychainBackendTests: XCTestCase {
    private var backend: KeychainBackend!
    private let account = "/tmp/keychaintest/config"

    override func setUp() {
        super.setUp()
        backend = KeychainBackend(service: "org.liqui.kopiabrowser.test.\(UUID().uuidString)",
                                  synchronizable: false)
    }

    override func tearDown() {
        backend.remove(account: account)
        super.tearDown()
    }

    func testEntitlementIsInEffect() {
        // -34018 here means the app was not signed with keychain-access-groups.
        XCTAssertNotEqual(backend.read(account: account), .unavailable,
                          "keychain-access-groups entitlement missing (errSecMissingEntitlement)")
    }

    func testRoundTripUpdateAndRemove() {
        XCTAssertEqual(backend.read(account: account), .missing)
        XCTAssertEqual(backend.write("first", account: account), .stored)
        XCTAssertEqual(backend.read(account: account), .found("first"))
        XCTAssertEqual(backend.write("second", account: account), .stored, "update in place")
        XCTAssertEqual(backend.read(account: account), .found("second"))
        XCTAssertTrue(backend.remove(account: account))
        XCTAssertEqual(backend.read(account: account), .missing)
    }

    func testItemIsNotSynchronizableInTests() {
        XCTAssertEqual(backend.write("x", account: account), .stored)
        let q: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: backend.service,
            kSecAttrAccount as String: account,
            kSecAttrAccessGroup as String: KeychainBackend.accessGroup,
            kSecUseDataProtectionKeychain as String: true,
            kSecAttrSynchronizable as String: kSecAttrSynchronizableAny,
            kSecReturnAttributes as String: true,
        ]
        var out: CFTypeRef?
        XCTAssertEqual(SecItemCopyMatching(q as CFDictionary, &out), errSecSuccess)
        let attrs = out as? [String: Any]
        XCTAssertEqual(attrs?[kSecAttrSynchronizable as String] as? Bool ?? false, false)
        XCTAssertEqual(attrs?[kSecAttrAccessible as String] as? String,
                       kSecAttrAccessibleAfterFirstUnlock as String)
    }

    @MainActor
    func testModelRecordsTheSyncPreference() {
        let key = Shared.syncCredentialsKey
        let before = Shared.defaults.object(forKey: key)
        defer { Shared.defaults.set(before, forKey: key) }

        let model = DomainModel()
        Shared.syncCredentialsViaICloud = true
        model.syncCredentialsViaICloud = true
        model.setCredentialSync(false)
        XCTAssertFalse(model.syncCredentialsViaICloud)
        XCTAssertFalse(Shared.syncCredentialsViaICloud)
        model.setCredentialSync(true)
        XCTAssertTrue(Shared.syncCredentialsViaICloud)
    }

    func testRepositoryRecordRoundTripsOnTheRealKeychain() {
        let backend = KeychainBackend(service: "org.liqui.kopiabrowser.repository.test.\(UUID().uuidString)",
                                      synchronizable: false)
        defer { backend.remove(account: RepositoryStorage.account) }

        let store = RepositoryStorage(backend: backend)
        let storage: [String: Any] = ["type": "cdnread", "config": ["bucket": "b", "accessKeyID": "a", "secretAccessKey": "s"]]

        XCTAssertTrue(store.save(RepositoryConnection(storage: storage, password: "pw")))
        guard case .found(let c) = store.load() else { return XCTFail("not found") }
        XCTAssertEqual(c.password, "pw")
        XCTAssertEqual((c.storage["config"] as? [String: Any])?["bucket"] as? String, "b")
    }

    // MARK: repository attach / reconnect / wipe (prompts/095)

    private func token(storage: [String: Any], password: String = "pw") throws -> String {
        let obj: [String: Any] = ["version": "1", "storage": storage, "password": password]
        let data = try JSONSerialization.data(withJSONObject: obj)
        return data.base64EncodedString()
            .replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }

    @MainActor
    func testTokenImportAttachesTheRepositoryAndReconnectFindsIt() throws {
        RepositoryStore.remove()
        defer { RepositoryStore.remove() }

        let model = DomainModel()
        XCTAssertFalse(model.hasRepository)
        XCTAssertFalse(model.reconnectFromKeychain(), "nothing in the keychain yet")

        let t = try token(storage: ["type": "cdnread", "config": ["bucket": "b", "accessKeyID": "a", "secretAccessKey": "s"]])
        XCTAssertTrue(model.importTokenRepoOnly(t))
        XCTAssertTrue(model.hasRepository)
        XCTAssertTrue(RepositoryStore.isAttached())

        // a second DomainModel (a "new launch") finds it with no token
        let relaunched = DomainModel()
        XCTAssertTrue(relaunched.hasRepository)
        XCTAssertTrue(relaunched.reconnectFromKeychain())
        XCTAssertTrue(relaunched.statusMessage.contains("iCloud Keychain"))
    }

    @MainActor
    func testUnsupportedConfigurationIsRefusedAndNothingIsStored() throws {
        RepositoryStore.remove()
        defer { RepositoryStore.remove() }

        let model = DomainModel()
        let t = try token(storage: ["type": "cdnread", "config": ["bucket": "b", "roleARN": "arn:aws:iam::1:role/x"]])

        XCTAssertFalse(model.importTokenRepoOnly(t))
        XCTAssertTrue(model.statusMessage.contains("roleARN"), model.statusMessage)
        XCTAssertFalse(model.statusMessage.contains("arn:aws"), "never echo a value")
        XCTAssertFalse(RepositoryStore.isAttached())
    }

    @MainActor
    func testWipeAllRemovesTheRepositoryAndTheAnnouncementMarker() throws {
        let model = DomainModel()
        XCTAssertTrue(model.importTokenRepoOnly(try token(storage: ["type": "filesystem", "config": ["path": "/tmp/x"]])))
        XCTAssertTrue(RepositoryStore.isAttached())

        RepositoryStore.wipeAll()

        XCTAssertFalse(RepositoryStore.isAttached())
        XCTAssertFalse(Shared.defaults.bool(forKey: Shared.repositoryAnnouncedKey))
    }

    func testRepositoryRewriteOnTheRealKeychain() {
        let backend = KeychainBackend(service: "org.liqui.kopiabrowser.repository.test.\(UUID().uuidString)",
                                      synchronizable: false)
        defer { backend.remove(account: RepositoryStorage.account) }

        let store = RepositoryStorage(backend: backend)
        XCTAssertTrue(store.rewrite(), "nothing stored: a no-op")

        let storage: [String: Any] = ["type": "cdnread", "config": ["bucket": "b"]]
        XCTAssertTrue(store.save(RepositoryConnection(storage: storage, password: "keep-me")))
        XCTAssertTrue(store.rewrite())

        guard case .found(let c) = store.load() else { return XCTFail("record lost") }
        XCTAssertEqual(c.password, "keep-me")
    }

    /// Tests must never write to the production repository service: its item syncs
    /// through iCloud Keychain by default.
    func testRepositoryStoreUnderTestDoesNotTouchTheProductionService() {
        defer { RepositoryStore.remove() }

        let storage: [String: Any] = ["type": "cdnread", "config": ["bucket": "b"]]
        XCTAssertTrue(RepositoryStore.save(RepositoryConnection(storage: storage, password: "isolated")))
        XCTAssertTrue(RepositoryStore.isAttached())

        // Read-only look at the production item (it may hold the user's real
        // repository): whatever it holds, it must not be what this test just saved.
        let production = KeychainBackend(service: KeychainBackend.repositoryService)
        if case .found(let text) = production.read(account: RepositoryStorage.account) {
            XCTAssertFalse(text.contains("isolated"), "the test wrote to the production service")
        }
    }
}

