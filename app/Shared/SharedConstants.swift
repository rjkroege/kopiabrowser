// Shared between the KopiaBrowser app and the KopiaExtension framework:
// app-group identifiers and the per-domain configuration record both sides
// read (prompts/design.md §4, §8).

import Foundation
import os

public enum Shared {
    /// The App Group container shared by app and extension. Team-prefixed
    /// (macOS style) rather than "group."-prefixed: team-prefixed groups
    /// need no provisioning profile on macOS, so development builds sign
    /// with just the Apple Development certificate.
    public static let appGroupID = "L3UL39T9CD.org.liqui.kopiabrowser"

    /// True when this process is an XCTest run (unit tests link XCTest.framework
    /// into the app/extension host; the shipped app never does). Used to
    /// redirect the App Group container to an isolated scratch location so
    /// tests never read/write a developer's real attached repository or
    /// domain list (prompts/002-test-suite-clobbered-shared-kopia-config.md — "one repository at a time",
    /// prompts/runbook.md §1, is a deliberate *product* constraint, not something
    /// test runs should be subject to).
    static let isRunningTests = NSClassFromString("XCTestCase") != nil

    /// Scratch container substituted for the real App Group container while
    /// running tests. Fixed (not per-run-unique), mirroring the fixed
    /// `/tmp/kopiabrowser-testrepo` fixture path: this project's Swift tests
    /// are only ever meant to run against that fixture (TestDomainHarness.swift),
    /// so there's nothing to isolate between runs — only from production.
    private static let testContainerRoot: URL = {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("kopiabrowser-test-container", isDirectory: true)
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir
    }()

    private static var containerRoot: URL? {
        isRunningTests
            ? testContainerRoot
            : FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: appGroupID)
    }

    /// UserDefaults suite holding the domain configurations.
    public static var defaults: UserDefaults {
        let suiteName = isRunningTests ? "kopiabrowser-tests" : appGroupID
        return UserDefaults(suiteName: suiteName) ?? .standard
    }

    static let domainsKey = "domains"

    /// Root of per-domain state inside the group container:
    /// <container>/domains/<domain-id>/{store/,stats/}.
    public static func stateDir(for domainID: String) -> URL? {
        containerRoot?
            .appendingPathComponent("domains", isDirectory: true)
            .appendingPathComponent(domainID, isDirectory: true)
    }

    /// Durable log directory inside the group container: <container>/logs/.
    /// Holds the Go archive's redirected stderr (panics/tracebacks) so a
    /// crashing extension still leaves evidence. Read via tools/diagnose.sh.
    public static var logDir: URL? {
        containerRoot?.appendingPathComponent("logs", isDirectory: true)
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
        containerRoot?
            .appendingPathComponent("kopia", isDirectory: true)
            .appendingPathComponent("config")
    }

    /// NSFileProviderServicing service name for cross-domain Put Back
    /// (prompts/064 direction 7): the pinned domain's process calls
    /// `NSFileProviderManager(for: siblingDomain).getService(named:for:)`
    /// with this name to reach the sibling's own PutBackReceiver, running in
    /// the sibling's own process (PutBackService.swift). Reverse-DNS by
    /// convention (NSFileProviderServiceSource.serviceName's documented
    /// recommendation), not because it needs to resolve to anything.
    public static let putBackServiceName = "org.liqui.kopiabrowser.service.putback"
}

extension Notification.Name {
    /// Posted whenever `DomainConfig.saveAll` persists a change, so any live
    /// `DomainModel` — including one in another process, or a throwaway
    /// instance a scripting hook constructed — can resync (prompts/071).
    public static let domainConfigChanged = Notification.Name("org.liqui.kopiabrowser.domainConfigChanged")
}

/// One FileProvider domain ↔ one (repository, snapshot source) pair.
public struct DomainConfig: Codable, Identifiable, Equatable {
    public var id: String
    public var displayName: String
    /// Fully qualified kopia source, e.g. "user@host:/path".
    public var source: String
    /// Q8: read-only domains reject all mutations.
    public var readOnly: Bool
    /// Non-nil pins this domain to one historical manifest ("Restore from…",
    /// prompts/054) instead of the source's latest snapshot — an ephemeral,
    /// permanently read-only view that never changes. `readOnly` must be true
    /// whenever this is set (enforced at repo.open, Go-side).
    public var pinnedManifestID: String?

    public init(id: String = UUID().uuidString, displayName: String, source: String,
               readOnly: Bool = false, pinnedManifestID: String? = nil) {
        self.id = id
        self.displayName = displayName
        self.source = source
        self.readOnly = readOnly
        self.pinnedManifestID = pinnedManifestID
    }

    public static func loadAll() -> [DomainConfig] {
        guard let data = Shared.defaults.data(forKey: Shared.domainsKey),
              let configs = try? JSONDecoder().decode([DomainConfig].self, from: data) else {
            return []
        }

        return configs
    }

    private static let log = Logger(subsystem: "org.liqui.kopiabrowser", category: "domainconfig")

    /// Test hook (prompts/003): fires synchronously, with the same stack trace
    /// as the unified-log write below, whenever `saveAll` is about to clear a
    /// previously non-empty `domains` key without `intentionalClear`. Nil in
    /// production — the `.fault` log entry is the persistent record; this
    /// closure just lets a test observe the same event without needing
    /// `OSLogStore`.
    public static var onUnexpectedClear: ((_ stack: [String]) -> Void)?

    /// - Parameter intentionalClear: set by a caller that means to wipe every
    ///   domain on purpose (currently only `--reset-domains`). Any other call
    ///   that clears a previously non-empty store is logged at `.fault` with a
    ///   stack trace instead of silently succeeding, so a future recurrence of
    ///   [[003-domainconfig-loadall-desync]] (`domains` found unexpectedly
    ///   empty, cause unknown) leaves evidence of who did it instead of just
    ///   being discovered empty after the fact. Legitimate user-driven removals
    ///   (e.g. `removeDomain` on someone's last domain) still log — the stack
    ///   trace is what tells a reader "expected" from "mystery", not the mere
    ///   presence of the entry.
    public static func saveAll(_ configs: [DomainConfig], intentionalClear: Bool = false) {
        if configs.isEmpty, !intentionalClear, !loadAll().isEmpty {
            let stack = Thread.callStackSymbols
            log.fault("saveAll: clearing a non-empty domains key without intentionalClear:\n\(stack.joined(separator: "\n"), privacy: .public)")
            onUnexpectedClear?(stack)
        }

        if let data = try? JSONEncoder().encode(configs) {
            Shared.defaults.set(data, forKey: Shared.domainsKey)
        }
        NotificationCenter.default.post(name: .domainConfigChanged, object: nil)
    }

    public static func find(id: String) -> DomainConfig? {
        loadAll().first { $0.id == id }
    }
}
