// Repository password storage (prompts/design.md §8, prompts/013).
//
// Two backends behind one small facade:
//
//  - FileBackend: a 0600 file in the shared App Group container. Works with
//    just an Apple Development certificate; this is the legacy/dev store.
//  - KeychainBackend: a generic-password item in the data-protection keychain,
//    shared between the app and the FileProvider extension through a
//    `keychain-access-groups` entitlement (needs a provisioning profile), and
//    synchronised via iCloud Keychain by default.
//
// Backend selection is compile-time: the KEYCHAIN_SHARING condition (set with
// the entitlement) makes the Keychain the primary store and the file the
// legacy source. Without it the file is the only store, as before. At runtime
// a Keychain that reports errSecMissingEntitlement (-34018) — a build without
// the entitlement — degrades to the file store with one log line instead of
// failing.
//
// Migration: a Keychain miss with a legacy file present copies the password
// into the Keychain, verifies the read-back, then deletes the file, so a
// plaintext copy does not linger.
//
// The public surface (setPassword / password) is unchanged.

import Foundation
import Security
import os

// MARK: backend protocol

enum CredentialLookup: Equatable {
    case found(String)
    case missing
    /// The backend cannot be used at all in this build (e.g. -34018).
    case unavailable
    /// A transient or unexpected failure; the detail is already logged.
    case failed
}

enum CredentialWrite: Equatable {
    case stored
    case unavailable
    case failed
}

protocol CredentialBackend {
    func read(account: String) -> CredentialLookup
    func write(_ password: String, account: String) -> CredentialWrite
    @discardableResult func remove(account: String) -> Bool
}

// MARK: file backend

struct FileBackend: CredentialBackend {
    /// Tests pass a temporary directory: an unhosted xctest process is not in
    /// the app group and macOS denies it the group container (TCC
    /// kTCCServiceSystemPolicyAppData), and tests must not write into the real
    /// container anyway.
    private let directoryOverride: URL?

    init(directory: URL? = nil) {
        self.directoryOverride = directory
    }

    /// Directory holding credential files: the group container's credentials/.
    private var dir: URL? {
        directoryOverride ?? FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: Shared.appGroupID)?
            .appendingPathComponent("credentials", isDirectory: true)
    }

    /// Stable per-account filename (accounts are kopia config paths).
    private func fileURL(account: String) -> URL? {
        guard let dir else { return nil }
        let name = Data(account.utf8).base64EncodedString()
            .replacingOccurrences(of: "/", with: "_")
        return dir.appendingPathComponent(name)
    }

    func read(account: String) -> CredentialLookup {
        guard let url = fileURL(account: account),
              let data = try? Data(contentsOf: url),
              let s = String(data: data, encoding: .utf8) else { return .missing }
        return .found(s)
    }

    func write(_ password: String, account: String) -> CredentialWrite {
        guard let dir, let url = fileURL(account: account) else { return .failed }

        do {
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true,
                                                    attributes: [.posixPermissions: 0o700])
            // No .completeFileProtection: it makes the file unreadable for as
            // long as the screen is locked, which froze the background
            // extension (prompts/013 A.0). The 0600 mode is the access control.
            try Data(password.utf8).write(to: url, options: [.atomic])
            try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
            return .stored
        } catch {
            CredentialStore.log.error("storing credential failed: \(error.localizedDescription, privacy: .public)")
            return .failed
        }
    }

    @discardableResult
    func remove(account: String) -> Bool {
        guard let url = fileURL(account: account) else { return false }
        try? FileManager.default.removeItem(at: url)
        return !FileManager.default.fileExists(atPath: url.path)
    }
}

// MARK: keychain backend

struct KeychainBackend: CredentialBackend {
    /// Must equal the `keychain-access-groups` entry
    /// ($(AppIdentifierPrefix)org.liqui.kopiabrowser) in both entitlements files.
    static let accessGroup = "L3UL39T9CD.org.liqui.kopiabrowser"
    static let productionService = "org.liqui.kopiabrowser.repository-password"
    /// Used by CredentialStore whenever tests are running; never synchronizable.
    static let testService = "org.liqui.kopiabrowser.test"
    /// The whole-repository item (RepositoryStore, prompts/095) and its test twin.
    static let repositoryService = "org.liqui.kopiabrowser.repository"
    static let repositoryTestService = "org.liqui.kopiabrowser.repository.test"

    let service: String
    private let syncProvider: () -> Bool

    /// Sync the item through iCloud Keychain. Default (nil): follow the user's
    /// setting `Shared.syncCredentialsViaICloud`, itself on by default (013
    /// decision). Tests must pass false and use their own service so they can
    /// never create or touch a real synchronised item.
    init(service: String = KeychainBackend.productionService, synchronizable: Bool? = nil) {
        self.service = service
        if let synchronizable {
            self.syncProvider = { synchronizable }
        } else {
            self.syncProvider = { Shared.syncCredentialsViaICloud }
        }
    }

    var synchronizable: Bool { syncProvider() }

    /// Matches a device-only or a synchronised item alike.
    private func query(account: String) -> [String: Any] {
        [kSecClass as String: kSecClassGenericPassword,
         kSecAttrService as String: service,
         kSecAttrAccount as String: account,
         kSecAttrAccessGroup as String: Self.accessGroup,
         kSecUseDataProtectionKeychain as String: true,
         kSecAttrSynchronizable as String: kSecAttrSynchronizableAny]
    }

    private func describe(_ status: OSStatus) -> String {
        let text = SecCopyErrorMessageString(status, nil) as String? ?? "unknown"
        return "\(status) (\(text))"
    }

    func read(account: String) -> CredentialLookup {
        var q = query(account: account)
        q[kSecReturnData as String] = true
        q[kSecMatchLimit as String] = kSecMatchLimitOne

        var out: CFTypeRef?
        let status = SecItemCopyMatching(q as CFDictionary, &out)
        switch status {
        case errSecSuccess:
            guard let data = out as? Data, let s = String(data: data, encoding: .utf8) else {
                CredentialStore.log.error("keychain item is not UTF-8")
                return .failed
            }
            return .found(s)
        case errSecItemNotFound:
            return .missing
        case errSecMissingEntitlement:
            return .unavailable
        default:
            CredentialStore.log.error("keychain read failed: \(describe(status), privacy: .public)")
            return .failed
        }
    }

    func write(_ password: String, account: String) -> CredentialWrite {
        let data = Data(password.utf8)
        let update = SecItemUpdate(query(account: account) as CFDictionary,
                                   [kSecValueData as String: data] as CFDictionary)
        switch update {
        case errSecSuccess:
            return .stored
        case errSecMissingEntitlement:
            return .unavailable
        case errSecItemNotFound:
            break
        default:
            CredentialStore.log.error("keychain update failed: \(describe(update), privacy: .public)")
            return .failed
        }

        var add = query(account: account)
        add[kSecAttrSynchronizable as String] = synchronizable
        add[kSecValueData as String] = data
        // Synchronised items cannot be *ThisDeviceOnly. AfterFirstUnlock keeps
        // the item readable while the screen is locked (the 013 outage).
        add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlock
        let status = SecItemAdd(add as CFDictionary, nil)
        switch status {
        case errSecSuccess: return .stored
        case errSecMissingEntitlement: return .unavailable
        default:
            CredentialStore.log.error("keychain add failed: \(describe(status), privacy: .public)")
            return .failed
        }
    }

    @discardableResult
    func remove(account: String) -> Bool {
        let status = SecItemDelete(query(account: account) as CFDictionary)
        return status == errSecSuccess || status == errSecItemNotFound
    }
}

// MARK: selection + migration (the logic under test)

final class CredentialStorage {
    private let primary: CredentialBackend
    private let legacy: CredentialBackend?
    private let lock = NSLock()
    private var loggedUnavailable = false

    /// `legacy` is nil when `primary` is itself the file store.
    init(primary: CredentialBackend, legacy: CredentialBackend?) {
        self.primary = primary
        self.legacy = legacy
    }

    private func noteUnavailable() {
        lock.lock(); defer { lock.unlock() }
        guard !loggedUnavailable else { return }
        loggedUnavailable = true
        CredentialStore.log.error(
            "keychain unavailable (-34018, missing keychain-access-groups entitlement); using the file store")
    }

    func password(account: String) -> String? {
        switch primary.read(account: account) {
        case .found(let p):
            return p
        case .failed:
            return nil
        case .unavailable:
            noteUnavailable()
            return legacyPassword(account: account)
        case .missing:
            guard let legacy, case .found(let p) = legacy.read(account: account) else {
                CredentialStore.log.error("no stored credential for account")
                return nil
            }
            // Migrate: write, verify the read-back, and only then delete the
            // plaintext file.
            switch primary.write(p, account: account) {
            case .stored:
                if primary.read(account: account) == .found(p) {
                    legacy.remove(account: account)
                    CredentialStore.log.info("migrated credential from the file store to the keychain")
                }
            case .unavailable:
                noteUnavailable()
            case .failed:
                break
            }
            return p
        }
    }

    private func legacyPassword(account: String) -> String? {
        if let legacy, case .found(let p) = legacy.read(account: account) { return p }
        CredentialStore.log.error("no stored credential for account")
        return nil
    }

    @discardableResult
    func setPassword(_ password: String, account: String) -> Bool {
        switch primary.write(password, account: account) {
        case .stored:
            legacy?.remove(account: account)
            return true
        case .unavailable:
            noteUnavailable()
            return legacy?.write(password, account: account) == .stored
        case .failed:
            return false
        }
    }

    func remove(account: String) {
        primary.remove(account: account)
        legacy?.remove(account: account)
    }

    enum RewriteResult: Equatable { case rewritten, nothingToRewrite, failed }

    /// Re-adds the primary item so attributes derived from settings (e.g.
    /// synchronizable) follow the current setting; they cannot be changed in
    /// place. Removing a synchronizable item also removes it from the user's
    /// other Macs. If the re-add fails, the password is parked in the legacy
    /// store rather than lost; the next read migrates it back.
    func rewrite(account: String) -> RewriteResult {
        guard case .found(let p) = primary.read(account: account) else { return .nothingToRewrite }
        primary.remove(account: account)
        for _ in 0..<2 {
            if primary.write(p, account: account) == .stored { return .rewritten }
        }
        CredentialStore.log.error("credential rewrite failed; parking the password in the legacy store")
        _ = legacy?.write(p, account: account)
        return .failed
    }
}

// MARK: public facade

public enum CredentialStore {
    static let log = Logger(subsystem: "org.liqui.kopiabrowser", category: "credentials")

    static let storage: CredentialStorage = {
        // Tests must never touch the production keychain service (whose items
        // sync through iCloud Keychain by default) or the App Group container
        // (an unhosted xctest is denied it by macOS). Hosted tests get a real
        // but isolated, non-synchronizable keychain service; unhosted ones see
        // -34018 and fall back to a temporary directory.
        if Shared.isRunningTests {
            let tmp = FileManager.default.temporaryDirectory
                .appendingPathComponent("kopiabrowser-test-credentials", isDirectory: true)
            #if KEYCHAIN_SHARING
            return CredentialStorage(
                primary: KeychainBackend(service: KeychainBackend.testService, synchronizable: false),
                legacy: FileBackend(directory: tmp))
            #else
            return CredentialStorage(primary: FileBackend(directory: tmp), legacy: nil)
            #endif
        }

        #if KEYCHAIN_SHARING
        return CredentialStorage(primary: KeychainBackend(), legacy: FileBackend())
        #else
        return CredentialStorage(primary: FileBackend(), legacy: nil)
        #endif
    }()

    @discardableResult
    public static func setPassword(_ password: String, account: String) -> Bool {
        storage.setPassword(password, account: account)
    }

    public static func password(account: String) -> String? {
        storage.password(account: account)
    }

    /// Turn iCloud Keychain sync of the repository password on or off and
    /// re-store the existing item to match. Returns false — and restores the
    /// previous setting — if the item could not be re-stored. With no stored
    /// password yet the setting is simply recorded.
    @discardableResult
    public static func setSyncEnabled(_ enabled: Bool, account: String) -> Bool {
        let previous = Shared.syncCredentialsViaICloud
        Shared.syncCredentialsViaICloud = enabled
        switch storage.rewrite(account: account) {
        case .rewritten, .nothingToRewrite:
            return true
        case .failed:
            Shared.syncCredentialsViaICloud = previous
            return false
        }
    }
}
