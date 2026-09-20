// The Keychain backend behind RepositoryStore (prompts/013, 095).
//
// A generic-password item in the data-protection keychain, shared between the app
// and the FileProvider extension through a `keychain-access-groups` entitlement
// (which needs a provisioning profile) and synchronised through iCloud Keychain by
// default. A build without the entitlement gets errSecMissingEntitlement (-34018),
// reported as `.unavailable`; there is no file fallback (the repository is never
// written to disk). The old password-only CredentialStore, its file store and its
// migration were removed once the whole repository moved into the Keychain.

import Foundation
import Security
import os

let keychainLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "credentials")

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

// MARK: keychain backend

struct KeychainBackend: CredentialBackend {
    /// Must equal the `keychain-access-groups` entry
    /// ($(AppIdentifierPrefix)org.liqui.kopiabrowser) in both entitlements files.
    static let accessGroup = "L3UL39T9CD.org.liqui.kopiabrowser"
    /// The repository record (RepositoryStore, prompts/095) and its test twin.
    static let repositoryService = "org.liqui.kopiabrowser.repository"
    static let repositoryTestService = "org.liqui.kopiabrowser.repository.test"

    let service: String
    private let syncProvider: () -> Bool

    /// Sync the item through iCloud Keychain. Default (nil): follow the user's
    /// setting `Shared.syncCredentialsViaICloud`, itself on by default (013
    /// decision). Tests must pass false and use their own service so they can
    /// never create or touch a real synchronised item.
    init(service: String, synchronizable: Bool? = nil) {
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
                keychainLog.error("keychain item is not UTF-8")
                return .failed
            }
            return .found(s)
        case errSecItemNotFound:
            return .missing
        case errSecMissingEntitlement:
            return .unavailable
        default:
            keychainLog.error("keychain read failed: \(describe(status), privacy: .public)")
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
            keychainLog.error("keychain update failed: \(describe(update), privacy: .public)")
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
            keychainLog.error("keychain add failed: \(describe(status), privacy: .public)")
            return .failed
        }
    }

    @discardableResult
    func remove(account: String) -> Bool {
        let status = SecItemDelete(query(account: account) as CFDictionary)
        return status == errSecSuccess || status == errSecItemNotFound
    }
}
