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
        for type in ["b2", "azure", "sftp", "gcs", "gdrive", "rclone", "webdav", "storj"] {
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

    func testFilesystemIsADebugOnlyDevelopmentType() {
        let verdict = RepositoryPolicy.check(storage: ["type": "filesystem", "config": ["path": "/tmp/x"]])
        #if DEBUG
        XCTAssertEqual(verdict, .supported)
        #else
        XCTAssertNotEqual(verdict, .supported)
        #endif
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

final class RepositoryInMemoryConfigTests: XCTestCase {
    func testInMemoryConfigHasStorageAndDeviceLocalCachingOnly() throws {
        let c = RepositoryConnection(storage: cdnreadStorage(), password: "pw")
        guard case .object(let obj) = c.inMemoryConfig(cacheDirectory: "/cache/dir") else { return XCTFail("not an object") }

        XCTAssertEqual(Set(obj.keys), ["storage", "caching"], "no hostname/username, no password")

        guard case .object(let caching)? = obj["caching"] else { return XCTFail("no caching") }
        XCTAssertEqual(caching["cacheDirectory"], .string("/cache/dir"))
        XCTAssertEqual(caching["maxCacheSize"], .int(5_242_880_000))
        XCTAssertEqual(caching["maxMetadataCacheSize"], .int(5_242_880_000))
    }

    func testJSONValueRoundTripsBoolsIntsAndDoubles() throws {
        let any: [String: Any] = ["b": true, "i": 7, "d": 1.5, "s": "x", "n": NSNull(), "a": [1, "two"], "o": ["k": false]]
        let encoded = try JSONEncoder().encode(JSONValue(any: any))
        let back = try JSONDecoder().decode(JSONValue.self, from: encoded)

        guard case .object(let o) = back else { return XCTFail("not an object") }
        XCTAssertEqual(o["b"], .bool(true))
        XCTAssertEqual(o["i"], .int(7))
        XCTAssertEqual(o["d"], .double(1.5))
        XCTAssertEqual(o["s"], .string("x"))
        XCTAssertEqual(o["n"], .null)
        XCTAssertEqual(o["a"], .array([.int(1), .string("two")]))
        XCTAssertEqual(o["o"], .object(["k": .bool(false)]))
    }

    func testFFIArgsCarryEitherConfigPathOrConfigNeverBoth() throws {
        let inMem = try JSONEncoder().encode(RepoValidateArgs(config: .object(["storage": .null]), password: "pw", source: "s"))
        let objA = try XCTUnwrap(JSONSerialization.jsonObject(with: inMem) as? [String: Any])
        XCTAssertNotNil(objA["config"]); XCTAssertNil(objA["configPath"])

        let file = try JSONEncoder().encode(RepoValidateArgs(configPath: "/p/config", password: "pw", source: "s"))
        let objB = try XCTUnwrap(JSONSerialization.jsonObject(with: file) as? [String: Any])
        XCTAssertEqual(objB["configPath"] as? String, "/p/config"); XCTAssertNil(objB["config"])
    }
}

final class RepositoryRewriteTests: XCTestCase {
    func testRewriteKeepsTheRecord() {
        let backend = MemoryBackend()
        let store = RepositoryStorage(backend: backend)
        XCTAssertTrue(store.save(RepositoryConnection(storage: cdnreadStorage(), password: "pw")))

        XCTAssertTrue(store.rewrite())
        guard case .found(let c) = store.load() else { return XCTFail("record lost") }
        XCTAssertEqual(c.password, "pw")
    }

    func testRewriteWithNothingStoredIsANoOp() {
        XCTAssertTrue(RepositoryStorage(backend: MemoryBackend()).rewrite())
    }
}

// prompts/137: kopia caches per repository under <base>/<hex unique ID>; the
// flat layout earlier builds wrote directly in <base> is removed on open.
final class RepositoryCacheLayoutTests: XCTestCase {
    func testRepoCacheFolderNames() {
        XCTAssertTrue(RepositoryStore.isRepoCacheFolderName(String(repeating: "0f", count: 32)))
        XCTAssertFalse(RepositoryStore.isRepoCacheFolderName(String(repeating: "0f", count: 16)))
        XCTAssertFalse(RepositoryStore.isRepoCacheFolderName(String(repeating: "zz", count: 32)))
        XCTAssertFalse(RepositoryStore.isRepoCacheFolderName("indexes"))
    }

    func testRemoveLegacyFlatCacheKeepsOnlyPerRepositoryFolders() throws {
        let fm = FileManager.default
        let base = fm.temporaryDirectory.appendingPathComponent("legacy-cache-\(UUID().uuidString)")
        defer { try? fm.removeItem(at: base) }

        let repoFolder = base.appendingPathComponent(String(repeating: "ab", count: 32))
        try fm.createDirectory(at: repoFolder.appendingPathComponent("indexes"), withIntermediateDirectories: true)
        try fm.createDirectory(at: base.appendingPathComponent("contents"), withIntermediateDirectories: true)
        try Data("{}".utf8).write(to: base.appendingPathComponent("kopia.repository"))

        RepositoryStore.removeLegacyFlatCache(in: base)

        XCTAssertEqual(try fm.contentsOfDirectory(atPath: base.path), [repoFolder.lastPathComponent])
        XCTAssertTrue(fm.fileExists(atPath: repoFolder.appendingPathComponent("indexes").path))
    }
}
