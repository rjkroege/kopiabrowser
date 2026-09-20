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
    public static let supportedTypes: Set<String> = ["cdnread", "s3"]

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
}

/// The app-wide store. Under tests it uses an isolated, non-synchronizable
/// service, exactly like CredentialStore, so a test can never touch or sync the
/// real repository item.
public enum RepositoryStore {
    static let storage: RepositoryStorage = {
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
}
