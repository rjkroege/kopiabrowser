// Repository password storage (design.md §8): macOS Keychain, generic
// password items under a fixed service, account = kopia config path.

import Foundation
import Security

enum KeychainHelper {
    static let service = "org.liqui.kopiabrowser.repo"

    static func setPassword(_ password: String, account: String) -> Bool {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]

        SecItemDelete(query as CFDictionary)

        var add = query
        add[kSecValueData as String] = Data(password.utf8)

        return SecItemAdd(add as CFDictionary, nil) == errSecSuccess
    }

    static func password(account: String) -> String? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]

        var out: CFTypeRef?

        guard SecItemCopyMatching(query as CFDictionary, &out) == errSecSuccess,
              let data = out as? Data else {
            return nil
        }

        return String(data: data, encoding: .utf8)
    }
}
