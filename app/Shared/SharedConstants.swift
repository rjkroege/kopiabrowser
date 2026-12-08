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

    static let syncCredentialsKey = "syncCredentialsViaICloud"

    /// Set once the app has told the user that it reconnected to a repository it
    /// found in iCloud Keychain (so the notice is shown once per device).
    public static let repositoryAnnouncedKey = "repositoryAnnounced"

    /// Whether the repository password is stored as an iCloud-Keychain
    /// synchronizable item (prompts/013). On by default. Only the app writes
    /// it; a change takes effect when the item is next rewritten.
    public static var syncCredentialsViaICloud: Bool {
        get { defaults.object(forKey: syncCredentialsKey) as? Bool ?? true }
        set { defaults.set(newValue, forKey: syncCredentialsKey) }
    }

    /// Root of per-domain state inside the group container:
    /// <container>/domains/<domain-id>/{store/,stats/}.
    public static func stateDir(for domainID: String) -> URL? {
        containerRoot?
            .appendingPathComponent("domains", isDirectory: true)
            .appendingPathComponent(domainID, isDirectory: true)
    }

    /// Deletes a domain's on-disk state directory (store.bbolt, prefetch
    /// cache, stats) — best-effort, meant to be called once
    /// `NSFileProviderManager.remove` has succeeded for that domain.
    /// Neither `Session.close` (which only closes the prefetch cache's own
    /// bbolt handle, `prefetch.Cache.Close`) nor the app's own
    /// `removeDomain` ever deleted this directory before — a removed
    /// domain's full local footprint (its prefetch cache especially) used
    /// to linger as a silent, permanent disk-space orphan (found live
    /// 2026-09-15: a single removed domain's leftover state accounted for
    /// 38GB). Subpath slicing (prompts/091) makes this matter more, not
    /// less — many more domains get created and removed over a project's
    /// lifetime than whole-source mounting ever did.
    public static func removeStateDir(for domainID: String) {
        setCommitsBlocked(domainID, false)
        setSubpathMissing(domainID, false)
        clearUploadState(for: domainID)
        guard let dir = stateDir(for: domainID) else { return }
        try? FileManager.default.removeItem(at: dir)
    }

    /// Deletes every domain's state directory except those named in `kept` —
    /// for `--reset-domains` (prompts/132), after its removals finish. That
    /// hook used to delete none, so each reset left every domain's store and
    /// prefetch cache behind (seen on the VM: one orphan held 8.5 GB).
    public static func removeAllStateDirs(except kept: Set<String>) {
        guard let root = containerRoot?.appendingPathComponent("domains", isDirectory: true),
              let ids = try? FileManager.default.contentsOfDirectory(atPath: root.path) else { return }

        for id in ids where !kept.contains(id) {
            removeStateDir(for: id)
        }
    }

    static let commitsBlockedKey = "commitsBlocked"

    /// Domain IDs whose commits the extension has blocked (prompts/075 E2):
    /// the source has no snapshots and maintenance removed the contents its
    /// unchanged files point at, so no snapshot can be written. The extension
    /// sets it on the Go `commit.blocked` event and clears it on
    /// `source.restored`; the app's picker reads it.
    public static var commitsBlockedDomainIDs: Set<String> {
        Set(defaults.stringArray(forKey: commitsBlockedKey) ?? [])
    }

    public static func setCommitsBlocked(_ domainID: String, _ blocked: Bool) {
        var ids = commitsBlockedDomainIDs
        guard blocked != ids.contains(domainID) else { return }
        if blocked { ids.insert(domainID) } else { ids.remove(domainID) }
        defaults.set(ids.sorted(), forKey: commitsBlockedKey)
    }

    static let subpathMissingKey = "subpathMissing"

    /// Domain IDs of live subpath domains whose slice is not in the source's
    /// latest snapshot (prompts/142): another client deleted or renamed the
    /// directory. The extension sets it on the Go `source.missing` event with
    /// what "subpath" and clears it on the matching `source.restored`; the
    /// app's picker reads it. Go holds the domain's commits meanwhile.
    public static var subpathMissingDomainIDs: Set<String> {
        Set(defaults.stringArray(forKey: subpathMissingKey) ?? [])
    }

    public static func setSubpathMissing(_ domainID: String, _ missing: Bool) {
        var ids = subpathMissingDomainIDs
        guard missing != ids.contains(domainID) else { return }
        if missing { ids.insert(domainID) } else { ids.remove(domainID) }
        defaults.set(ids.sorted(), forKey: subpathMissingKey)
    }

    /// Durable log directory inside the group container: <container>/logs/.
    /// Holds the Go archive's redirected stderr (panics/tracebacks) so a
    /// crashing extension still leaves evidence. Read via tools/diagnose.sh.
    public static var logDir: URL? {
        containerRoot?.appendingPathComponent("logs", isDirectory: true)
    }

    /// The App Group container (or the tests' stand-in).
    public static var containerURL: URL? { containerRoot }

    /// The KopiaWriter process's Go log (prompts/124).
    public static var writerLogPath: URL? {
        logDir?.appendingPathComponent("writer-stderr.log")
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

    /// kopia's local cache directory (content/metadata caches) inside the group
    /// container. It is the one on-disk piece of the connection that remains; it
    /// holds cached repository blobs, never credentials (prompts/095, 096). There is
    /// no kopia config file: the repository connection lives only in the Keychain.
    /// It is a base: kopia's cache for a repository is `<this>/<hex unique ID>`,
    /// so a recreated or different repository never reads another's cached blobs
    /// (prompts/137, gokopiafp/repocache.go).
    public static var kopiaCacheDirectory: URL? {
        containerRoot?
            .appendingPathComponent("kopia", isDirectory: true)
            .appendingPathComponent("cache", isDirectory: true)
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
    /// Non-nil scopes this domain to a subtree of `source` (prompts/091)
    /// instead of the whole thing — a plain relative path, no leading slash,
    /// e.g. "foo/B". `source` itself is unchanged and still identifies the
    /// single shared snapshot lineage every domain of it — sliced or not —
    /// commits into; only this domain's own local root differs. Nil means
    /// "full source," matching every domain before this field existed.
    public var subpath: String?

    public init(id: String = UUID().uuidString, displayName: String, source: String,
               readOnly: Bool = false, pinnedManifestID: String? = nil, subpath: String? = nil) {
        self.id = id
        self.displayName = displayName
        self.source = source
        self.readOnly = readOnly
        self.pinnedManifestID = pinnedManifestID
        self.subpath = subpath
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
    ///   being discovered empty after the fact. Confirmed removals go through
    ///   `saveAfterRemoving`, which passes `intentionalClear` only when the
    ///   removed domains were the last ones stored (prompts/133).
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

    /// Saves `remaining` after the system confirmed the removal of
    /// `removedIDs` (prompts/133). Emptying the store counts as intentional
    /// only when it held nothing but the removed domains, so unmounting the
    /// last domain doesn't trip the 003 guard, while a stale in-memory list
    /// (071) that would also drop other stored domains still does.
    public static func saveAfterRemoving(_ removedIDs: Set<String>, remaining: [DomainConfig]) {
        let onlyRemovedWereStored = loadAll().allSatisfy { removedIDs.contains($0.id) }
        saveAll(remaining, intentionalClear: onlyRemovedWereStored)
    }

    public static func find(id: String) -> DomainConfig? {
        loadAll().first { $0.id == id }
    }
}

// MARK: - Upload state for the app (prompts/191)

extension Shared {
    static let commitFailingKey = "commitFailing"
    static let waitingOfflineKey = "waitingOffline"
    static let networkUnavailableKey = "networkUnavailable"
    static let lastSavedKey = "lastSaved"

    /// A domain whose commits failed with the network up until Go gave up
    /// (every retry failed). `since` is the first failure since the last
    /// successful commit.
    public struct CommitFailing: Equatable {
        public let since: Date?
        public let error: String

        public init(since: Date?, error: String) {
            self.since = since
            self.error = error
        }
    }

    /// Domain ID → its failing commits, set by the KopiaWriter (and the
    /// Provider) from Go's snapshot.failed with gaveUp, and from repo.open's
    /// answer; cleared on snapshot.completed or a new retry sequence. The
    /// app shows a warning with a try-again button.
    public static var commitFailingDomains: [String: CommitFailing] {
        guard let raw = defaults.dictionary(forKey: commitFailingKey) as? [String: [String: String]] else { return [:] }
        return raw.mapValues { CommitFailing(since: parseGoTime($0["since"]), error: $0["error"] ?? "") }
    }

    /// Records (non-nil `since`) or clears (nil) a domain's failing commits.
    /// `since` is Go's RFC 3339 time.
    public static func setCommitFailing(_ domainID: String, since: String?, error: String = "") {
        var raw = defaults.dictionary(forKey: commitFailingKey) as? [String: [String: String]] ?? [:]
        let new = since.map { ["since": $0, "error": error] }
        guard raw[domainID] != new else { return }
        raw[domainID] = new
        defaults.set(raw, forKey: commitFailingKey)
    }

    /// Domain IDs whose edits wait for the network (Go's snapshot.waiting).
    /// Cleared on snapshot.completed and when the network comes back.
    public static var waitingOfflineDomainIDs: Set<String> {
        Set(defaults.stringArray(forKey: waitingOfflineKey) ?? [])
    }

    public static func setWaitingOffline(_ domainID: String, _ waiting: Bool) {
        var ids = waitingOfflineDomainIDs
        guard waiting != ids.contains(domainID) else { return }
        if waiting { ids.insert(domainID) } else { ids.remove(domainID) }
        defaults.set(ids.sorted(), forKey: waitingOfflineKey)
    }

    /// True while the KopiaWriter's NWPathMonitor reports no network. One
    /// flag for all domains; only the writer sets it.
    public static var networkUnavailable: Bool {
        get { defaults.bool(forKey: networkUnavailableKey) }
        set {
            guard newValue != networkUnavailable else { return }
            defaults.set(newValue, forKey: networkUnavailableKey)
            if !newValue { defaults.removeObject(forKey: waitingOfflineKey) }
        }
    }

    /// When a commit of the domain last succeeded (snapshot.completed), so the
    /// app can drop a "still failing" note that a later retry made stale.
    public static func lastSaved(_ domainID: String) -> Date? {
        (defaults.dictionary(forKey: lastSavedKey) as? [String: Date])?[domainID]
    }

    static func setLastSaved(_ domainID: String, _ date: Date?) {
        var raw = defaults.dictionary(forKey: lastSavedKey) as? [String: Date] ?? [:]
        raw[domainID] = date
        defaults.set(raw, forKey: lastSavedKey)
    }

    /// Forgets a removed domain's upload state.
    public static func clearUploadState(for domainID: String) {
        setCommitFailing(domainID, since: nil)
        setWaitingOffline(domainID, false)
        setLastSaved(domainID, nil)
    }

    /// Applies one Go event of `domainID`'s session to the flags above:
    /// snapshot.failed with gaveUp sets the failure and without it (a retry
    /// is coming) clears it; snapshot.waiting marks the domain waiting for
    /// the network; snapshot.completed clears both and records lastSaved. Other events, and a
    /// snapshot.failed with no gaveUp (an error with its own recovery), change
    /// nothing.
    public static func applyUploadEvent(domainID: String, _ event: [String: Any]) {
        switch event["kind"] as? String {
        case "snapshot.failed":
            guard let gaveUp = event["gaveUp"] as? Bool else { return }
            if gaveUp {
                setCommitFailing(domainID, since: event["since"] as? String ?? "",
                                 error: event["error"] as? String ?? "")
            } else {
                setCommitFailing(domainID, since: nil)
            }
        case "snapshot.waiting":
            setWaitingOffline(domainID, true)
        case "snapshot.completed":
            setCommitFailing(domainID, since: nil)
            setWaitingOffline(domainID, false)
            setLastSaved(domainID, Date())
        default:
            break
        }
    }

    /// Parses Go's RFC 3339 time, with or without fractional seconds.
    static func parseGoTime(_ s: String?) -> Date? {
        guard let s, !s.isEmpty else { return nil }
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let d = f.date(from: s) { return d }
        f.formatOptions = [.withInternetDateTime]
        return f.date(from: s)
    }
}
