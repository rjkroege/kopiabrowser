// RepositoryStore (prompts/095, 096): the whole repository as one record, and the
// first-version provider policy. In-memory fake backend; the real Keychain is
// exercised by KeychainBackendTests (hosted in the signed app).

import XCTest
@testable import KopiaExtension

private final class MemoryBackend: CredentialBackend {
    var items: [String: String] = [:]
    var unavailable = false

    func read(account: String) -> CredentialLookup {
        if unavailable { return .unavailable }
        return items[account].map(CredentialLookup.found) ?? .missing
    }

    func write(_ password: String, account: String) -> CredentialWrite {
        if unavailable { return .unavailable }
        items[account] = password
        return .stored
    }

    @discardableResult
    func remove(account: String) -> Bool { items[account] = nil; return true }
}

private func cdnreadStorage(_ overrides: [String: Any] = [:]) -> [String: Any] {
    var config: [String: Any] = [
        "accessKeyID": "AKIDEXAMPLE", "secretAccessKey": "s3cr3t", "bucket": "b",
        "endpoint": "s3.example.com", "region": "us-west", "cdnURL": "https://cdn.example.com",
        "duration": 900, "sessionToken": "", "roleARN": "", "roleEndpoint": "",
        "roleRegion": "", "sessionName": "",
    ]
    for (k, v) in overrides { config[k] = v }
    return ["type": "cdnread", "config": config]
}

final class RepositoryPolicyTests: XCTestCase {
    func testTheProductionShapeIsSupported() {
        XCTAssertEqual(RepositoryPolicy.check(storage: cdnreadStorage()), .supported)
    }

    func testPlainS3WithStaticKeysIsSupported() {
        XCTAssertEqual(RepositoryPolicy.check(storage: ["type": "s3", "config": ["accessKeyID": "a", "secretAccessKey": "b", "bucket": "x"]]), .supported)
    }

    func testOtherProvidersAreRefused() {
        for type in ["b2", "azure", "sftp", "gcs", "gdrive", "filesystem", "rclone", "webdav", "storj"] {
            guard case .unsupported(let why) = RepositoryPolicy.check(storage: ["type": type, "config": [:]]) else {
                return XCTFail("\(type) should be refused")
            }
            XCTAssertTrue(why.contains(type), why)
        }
    }

    func testRoleSessionAndDeviceSpecificFieldsAreRefused() {
        for field in RepositoryPolicy.unsupportedWhenSet {
            guard case .unsupported(let why) = RepositoryPolicy.check(storage: cdnreadStorage([field: "x"])) else {
                return XCTFail("\(field) should be refused")
            }
            XCTAssertTrue(why.contains(field), why)
            XCTAssertFalse(why.contains("s3cr3t"), "the message must never contain a credential")
        }
    }

    func testMissingTypeIsRefused() {
        XCTAssertNotEqual(RepositoryPolicy.check(storage: [:]), .supported)
    }
}

final class RepositoryStorageTests: XCTestCase {
    func testSaveLoadRoundTrip() {
        let store = RepositoryStorage(backend: MemoryBackend())
        XCTAssertTrue(store.save(RepositoryConnection(storage: cdnreadStorage(), password: "kopia-pw")))

        guard case .found(let c) = store.load() else { return XCTFail("not found") }
        XCTAssertEqual(c.password, "kopia-pw")
        XCTAssertEqual((c.storage["config"] as? [String: Any])?["bucket"] as? String, "b")
        XCTAssertEqual(c.storage["type"] as? String, "cdnread")
    }

    func testTheRecordHoldsNeitherHostnameNorUsername() throws {
        let backend = MemoryBackend()
        RepositoryStorage(backend: backend).save(RepositoryConnection(storage: cdnreadStorage(), password: "pw"))

        let text = try XCTUnwrap(backend.items[RepositoryStorage.account])
        let obj = try XCTUnwrap(JSONSerialization.jsonObject(with: Data(text.utf8)) as? [String: Any])
        XCTAssertEqual(Set(obj.keys), ["version", "storage", "password"])
        XCTAssertNil(obj["hostname"]); XCTAssertNil(obj["username"])
    }

    func testMissingCorruptAndUnavailable() {
        let backend = MemoryBackend()
        let store = RepositoryStorage(backend: backend)

        guard case .missing = store.load() else { return XCTFail("expected missing") }

        for bad in ["not json", "{}", "{\"version\":2,\"storage\":{},\"password\":\"x\"}",
                    "{\"version\":1,\"storage\":{},\"password\":\"\"}"] {
            backend.items[RepositoryStorage.account] = bad
            guard case .corrupt = store.load() else { return XCTFail("expected corrupt for \(bad)") }
        }

        backend.unavailable = true
        guard case .unavailable = store.load() else { return XCTFail("expected unavailable") }
    }

    func testAnUnsupportedConfigurationIsNeverStored() {
        let backend = MemoryBackend()
        let store = RepositoryStorage(backend: backend)

        XCTAssertFalse(store.save(RepositoryConnection(storage: cdnreadStorage(["roleARN": "arn:x"]), password: "pw")))
        XCTAssertTrue(backend.items.isEmpty, "nothing half-stored")
    }

    func testCorruptItemIsNotOverwrittenByLoad() {
        let backend = MemoryBackend()
        backend.items[RepositoryStorage.account] = "garbage"
        _ = RepositoryStorage(backend: backend).load()
        XCTAssertEqual(backend.items[RepositoryStorage.account], "garbage")
    }

    func testRemove() {
        let store = RepositoryStorage(backend: MemoryBackend())
        store.save(RepositoryConnection(storage: cdnreadStorage(), password: "pw"))
        store.remove()
        guard case .missing = store.load() else { return XCTFail("expected missing") }
    }
}
