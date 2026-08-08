// Repository password storage (documents/design.md §8).
//
// The intended production store is the macOS Keychain, but sharing a keychain
// item between the app and the FileProvider extension requires a
// `keychain-access-groups` entitlement, which in turn requires a provisioning
// profile (app groups are NOT usable as keychain access groups without it —
// SecItem* returns errSecMissingEntitlement -34018). To keep development
// builds signable with just the Apple Development certificate, the password
// is stored in the shared App Group container instead: a 0600 file readable
// only by this team's app and extension (the same sandbox boundary that
// already protects the kopia config and cache).
//
// Production hardening (deferred): add keychain-access-groups + provisioning
// and swap the backing to SecItem*; the get/set interface stays the same.

import Foundation
import os

public enum CredentialStore {
    static let log = Logger(subsystem: "org.liqui.kopiabrowser", category: "credentials")

    /// Directory holding credential files, inside the group container.
    private static var dir: URL? {
        FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: Shared.appGroupID)?
            .appendingPathComponent("credentials", isDirectory: true)
    }

    /// Stable per-account filename (accounts are kopia config paths).
    private static func fileURL(account: String) -> URL? {
        guard let dir else { return nil }
        let name = Data(account.utf8).base64EncodedString()
            .replacingOccurrences(of: "/", with: "_")
        return dir.appendingPathComponent(name)
    }

    @discardableResult
    public static func setPassword(_ password: String, account: String) -> Bool {
        guard let dir, let url = fileURL(account: account) else { return false }

        do {
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true,
                                                    attributes: [.posixPermissions: 0o700])
            try Data(password.utf8).write(to: url, options: [.atomic, .completeFileProtection])
            try FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
            return true
        } catch {
            log.error("storing credential failed: \(error.localizedDescription, privacy: .public)")
            return false
        }
    }

    public static func password(account: String) -> String? {
        guard let url = fileURL(account: account),
              let data = try? Data(contentsOf: url) else {
            log.error("no stored credential for account")
            return nil
        }

        return String(data: data, encoding: .utf8)
    }
}
