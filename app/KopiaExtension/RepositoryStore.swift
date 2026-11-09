// The repository connection as one Keychain item (prompts/095, 096).
//
// Everything needed to reconnect to the repository — the storage connection
// parameters (kopia's `storage` section, including the cloud credentials) and the
// kopia password — is one JSON record in the data-protection keychain. It is
// synchronised through iCloud Keychain by default (the same toggle as the old
// password-only item), so a new Mac gets the repository from the Keychain and needs
// no token pasted and no config file. There is deliberately no config file on disk:
// the Go side opens the repository from this record in memory (kopia's
// OpenWithLocalConfig).
//
// hostname / username are NOT part of the record: they default per device, so two
// Macs never write snapshots under one identity. The hosted mounts and per-domain
// choices are not in it either: a new Mac attaches the repository only.

import Foundation

// MARK: what the first version can hold

/// The first version supports only storage configurations that are fully portable
/// and static: `cdnread` and plain S3 with static access keys (prompts/096
/// decision). A configuration with a role, session token, web-identity token or
/// path-valued field is refused rather than half-synced. The list grows as needed.
public enum RepositoryPolicy {
    /// `filesystem` is a development/test type: allowed in Debug builds (the
    /// fixture repository, `--add-test-domain`) and never in a Release build.
    public static var supportedTypes: Set<String> {
        #if DEBUG
        return ["cdnread", "s3", "filesystem"]
        #else
        return ["cdnread", "s3"]
        #endif
    }

    /// Fields that make a configuration unsupported when set: short-lived
    /// credentials, role/OIDC flows, and a path that only means something on the
    /// Mac it was written on.
    static let unsupportedWhenSet = [
        "sessionToken", "roleARN", "roleEndpoint", "roleRegion", "sessionName",
        "webIdentityToken", "webIdentityTokenFile",
    ]

    public enum Verdict: Equatable {
        case supported
        /// A user-facing reason. Never contains a credential value.
        case unsupported(String)
    }

    public static func check(storage: [String: Any]) -> Verdict {
        guard let type = storage["type"] as? String, !type.isEmpty else {
            return .unsupported("the repository configuration has no storage type")
        }

        guard supportedTypes.contains(type) else {
            return .unsupported("storage type “\(type)” is not supported yet (supported: \(supportedTypes.sorted().joined(separator: ", ")))")
        }

        let config = storage["config"] as? [String: Any] ?? [:]

        for field in unsupportedWhenSet where Self.isSet(config[field]) {
            return .unsupported("the configuration sets “\(field)”, which is not supported yet (short-lived, role-based or device-specific credentials)")
        }

        return .supported
    }

    private static func isSet(_ v: Any?) -> Bool {
        switch v {
        case nil: return false
        case let s as String: return !s.isEmpty
        case let n as NSNumber: return n.intValue != 0
        default: return true
        }
    }
}

// MARK: the record

/// The portable content of a repository connection.
public struct RepositoryConnection {
    /// kopia's `storage` section: {"type": …, "config": {…}}.
    public var storage: [String: Any]
    public var password: String

    public init(storage: [String: Any], password: String) {
        self.storage = storage
        self.password = password
    }
}

extension RepositoryConnection {
    /// A cache with a zero/absent size makes kopia build a content cache whose
    /// persistent backing is nil, then crash (SIGSEGV) on the first blob fetch, so
    /// default the sizes. 5 GB matches kopia's own defaults. Pure: touches only the
    /// two size keys, never cacheDirectory.
    public static func withDefaultedCacheSizes(_ caching: [String: Any]) -> [String: Any] {
        var caching = caching
        let defaultCacheBytes = 5_242_880_000

        if (caching["maxCacheSize"] as? Int ?? 0) <= 0 {
            caching["maxCacheSize"] = defaultCacheBytes
        }
        if (caching["maxMetadataCacheSize"] as? Int ?? 0) <= 0 {
            caching["maxMetadataCacheSize"] = defaultCacheBytes
        }

        return caching
    }

    /// This device's kopia config, in memory: the synced storage section plus a
    /// device-local caching section. No hostname/username (they default per
    /// device). Handed to the Go side as `config`; never written to disk.
    public func inMemoryConfig(cacheDirectory: String) -> JSONValue {
        let caching = Self.withDefaultedCacheSizes(["cacheDirectory": cacheDirectory])
        return JSONValue(any: ["storage": storage, "caching": caching])
    }
}

/// Everything an FFI call needs to open the repository from memory.
public struct RepositoryOpenSpec {
    public let config: JSONValue
    public let password: String
}

struct RepositoryRecord {
    static let currentVersion = 1

    var connection: RepositoryConnection

    func encoded() throws -> String {
        let obj: [String: Any] = [
            "version": Self.currentVersion,
            "storage": connection.storage,
            "password": connection.password,
        ]
        let data = try JSONSerialization.data(withJSONObject: obj, options: [.sortedKeys])
        return String(decoding: data, as: UTF8.self)
    }

    /// nil for anything that is not a version-1 record with a storage section and a
    /// non-empty password.
    static func decode(_ text: String) -> RepositoryRecord? {
        guard let obj = try? JSONSerialization.jsonObject(with: Data(text.utf8)) as? [String: Any],
              (obj["version"] as? Int) == currentVersion,
              let storage = obj["storage"] as? [String: Any],
              let password = obj["password"] as? String, !password.isEmpty
        else { return nil }

        return RepositoryRecord(connection: RepositoryConnection(storage: storage, password: password))
    }
}

// MARK: the store

public enum RepositoryLoad {
    case found(RepositoryConnection)
    case missing
    /// An item exists but is not a valid record. Never overwritten silently.
    case corrupt
    /// The Keychain cannot be used by this build (no entitlement).
    case unavailable
    case failed
}

/// The record in a CredentialBackend (the real Keychain, or a fake in tests).
final class RepositoryStorage {
    static let account = "repository"

    private let backend: CredentialBackend

    init(backend: CredentialBackend) {
        self.backend = backend
    }

    func load() -> RepositoryLoad {
        switch backend.read(account: Self.account) {
        case .found(let text):
            guard let record = RepositoryRecord.decode(text) else { return .corrupt }
            return .found(record.connection)
        case .missing: return .missing
        case .unavailable: return .unavailable
        case .failed: return .failed
        }
    }

    /// Refuses a configuration the policy does not support, so an unsupported one
    /// is never half-stored.
    @discardableResult
    func save(_ connection: RepositoryConnection) -> Bool {
        guard RepositoryPolicy.check(storage: connection.storage) == .supported,
              let text = try? RepositoryRecord(connection: connection).encoded()
        else { return false }

        return backend.write(text, account: Self.account) == .stored
    }

    @discardableResult
    func remove() -> Bool {
        backend.remove(account: Self.account)
    }

    /// Re-adds the item so attributes derived from settings (synchronizable) follow
    /// the current setting; they cannot be changed in place. Removing a
    /// synchronizable item also removes it from the user's other Macs. There is
    /// deliberately no plaintext fallback: if the re-add fails twice the record is
    /// lost and the token must be pasted again (the caller says so).
    func rewrite() -> Bool {
        guard case .found(let c) = load() else { return true } // nothing to rewrite

        backend.remove(account: Self.account)
        for _ in 0..<2 {
            if backend.write((try? RepositoryRecord(connection: c).encoded()) ?? "", account: Self.account) == .stored {
                return true
            }
        }

        return false
    }
}

/// The app-wide store. Under tests it uses an isolated, non-synchronizable
/// service, so a test can never touch or sync the
/// real repository item. Unhosted tests (no keychain entitlement) replace
/// `storage` with an in-memory backend.
public enum RepositoryStore {
    static var storage: RepositoryStorage = {
        if Shared.isRunningTests {
            return RepositoryStorage(backend: KeychainBackend(service: KeychainBackend.repositoryTestService,
                                                              synchronizable: false))
        }

        return RepositoryStorage(backend: KeychainBackend(service: KeychainBackend.repositoryService))
    }()

    public static func load() -> RepositoryLoad { storage.load() }

    @discardableResult
    public static func save(_ connection: RepositoryConnection) -> Bool { storage.save(connection) }

    @discardableResult
    public static func remove() -> Bool { storage.remove() }

    public static func isAttached() -> Bool {
        if case .found = load() { return true }
        return false
    }

    /// The connection plus this device's in-memory config, ready for an FFI call;
    /// nil when no repository is attached (or the Keychain cannot be read). Also
    /// makes sure kopia's cache directory exists and holds no old flat-layout
    /// cache. The Go side opens kopia on a folder under it named after the
    /// repository's unique ID (prompts/137, gokopiafp/repocache.go).
    public static func openSpec() -> RepositoryOpenSpec? {
        guard case .found(let c) = load(), let cache = Shared.kopiaCacheDirectory else { return nil }

        try? FileManager.default.createDirectory(at: cache, withIntermediateDirectories: true)
        removeLegacyFlatCache(in: cache)
        return RepositoryOpenSpec(config: c.inMemoryConfig(cacheDirectory: cache.path), password: c.password)
    }

    /// Whether `name` is a per-repository cache folder name: the hex of kopia's
    /// 32-byte repository unique ID (gokopiafp isRepoCacheDirName).
    static func isRepoCacheFolderName(_ name: String) -> Bool {
        name.count == 64 && name.allSatisfy(\.isHexDigit)
    }

    /// Removes everything in kopia's base cache directory that is not a
    /// per-repository folder: the flat layout earlier builds wrote, which may be
    /// another repository's blobs (prompts/137). The directory is ours alone, so
    /// nothing else lives there. A no-op once the old layout is gone.
    static func removeLegacyFlatCache(in base: URL) {
        let fm = FileManager.default
        guard let names = try? fm.contentsOfDirectory(atPath: base.path) else { return }

        for name in names where !isRepoCacheFolderName(name) {
            try? fm.removeItem(at: base.appendingPathComponent(name))
        }
    }

    /// Turn iCloud Keychain sync of the repository on or off and re-store the item
    /// to match. Returns false — and restores the previous setting — if the item
    /// could not be re-stored (its token then has to be pasted again).
    @discardableResult
    public static func setSyncEnabled(_ enabled: Bool) -> Bool {
        let previous = Shared.syncCredentialsViaICloud
        Shared.syncCredentialsViaICloud = enabled

        if storage.rewrite() { return true }

        Shared.syncCredentialsViaICloud = previous
        return false
    }

    /// Wipes the repository connection from this Mac: the Keychain record and kopia's
    /// cache directory (cached blobs, every repository's folder). Deleting a synchronizable item also deletes it
    /// on the user's other Macs. Used by `--reset-repository`.
    public static func wipeAll() {
        storage.remove()

        if let cache = Shared.kopiaCacheDirectory {
            try? FileManager.default.removeItem(at: cache)
        }

        Shared.defaults.removeObject(forKey: Shared.repositoryAnnouncedKey)
    }
}
