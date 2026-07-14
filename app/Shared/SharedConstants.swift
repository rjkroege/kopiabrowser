// Shared between the KopiaBrowser app and the KopiaExtension framework:
// app-group identifiers and the per-domain configuration record both sides
// read (design.md §4, §8).

import Foundation

public enum Shared {
    /// The App Group container shared by app and extension. Team-prefixed
    /// (macOS style) rather than "group."-prefixed: team-prefixed groups
    /// need no provisioning profile on macOS, so development builds sign
    /// with just the Apple Development certificate.
    public static let appGroupID = "L3UL39T9CD.org.liqui.kopiabrowser"

    /// UserDefaults suite holding the domain configurations.
    public static var defaults: UserDefaults {
        UserDefaults(suiteName: appGroupID) ?? .standard
    }

    static let domainsKey = "domains"

    /// Root of per-domain state inside the group container:
    /// <container>/domains/<domain-id>/{store/,stats/}.
    public static func stateDir(for domainID: String) -> URL? {
        FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: appGroupID)?
            .appendingPathComponent("domains", isDirectory: true)
            .appendingPathComponent(domainID, isDirectory: true)
    }

    /// Durable log directory inside the group container: <container>/logs/.
    /// Holds the Go archive's redirected stderr (panics/tracebacks) so a
    /// crashing extension still leaves evidence. Read via tools/diagnose.sh.
    public static var logDir: URL? {
        FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: appGroupID)?
            .appendingPathComponent("logs", isDirectory: true)
    }

    /// File the Go archive's stderr is redirected to (see KopiaFFI.setLogPath).
    public static var extensionLogPath: URL? {
        logDir?.appendingPathComponent("extension-stderr.log")
    }

    /// The app process links the same Go archive and runs repo.connect /
    /// repo.validate in-process, but (unlike the extension) never redirected its
    /// stderr, so Go-side connection diagnostics were discarded. This gives the
    /// app its own durable log so a failed connect leaves evidence.
    public static var appLogPath: URL? {
        logDir?.appendingPathComponent("app-stderr.log")
    }

    /// Kopia config file location inside the group container.
    public static var kopiaConfigPath: URL? {
        FileManager.default
            .containerURL(forSecurityApplicationGroupIdentifier: appGroupID)?
            .appendingPathComponent("kopia", isDirectory: true)
            .appendingPathComponent("config")
    }
}

/// One FileProvider domain ↔ one (repository, snapshot source) pair.
public struct DomainConfig: Codable, Identifiable, Equatable {
    public var id: String
    public var displayName: String
    /// Fully qualified kopia source, e.g. "user@host:/path".
    public var source: String
    /// Q8: read-only domains reject all mutations.
    public var readOnly: Bool

    public init(id: String = UUID().uuidString, displayName: String, source: String, readOnly: Bool = false) {
        self.id = id
        self.displayName = displayName
        self.source = source
        self.readOnly = readOnly
    }

    public static func loadAll() -> [DomainConfig] {
        guard let data = Shared.defaults.data(forKey: Shared.domainsKey),
              let configs = try? JSONDecoder().decode([DomainConfig].self, from: data) else {
            return []
        }

        return configs
    }

    public static func saveAll(_ configs: [DomainConfig]) {
        if let data = try? JSONEncoder().encode(configs) {
            Shared.defaults.set(data, forKey: Shared.domainsKey)
        }
    }

    public static func find(id: String) -> DomainConfig? {
        loadAll().first { $0.id == id }
    }
}
