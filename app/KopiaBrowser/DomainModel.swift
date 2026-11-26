// Domain management (prompts/design.md §4): one NSFileProviderDomain per
// (repository, source) pair; configs persist in the app-group defaults so
// the extension can find its repository settings.

import AppKit
import FileProvider
import Foundation
import KopiaExtension
import os

let appLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "app")

/// Registers and removes File Provider domains. The seam between DomainModel's
/// mount/unmount logic and the real fileproviderd: production uses
/// SystemDomainRegistry; tests substitute a recording fake so exercising
/// addDomain/removeDomain (including subpath mounts, prompts/091/092) never
/// leaves a real, persistent domain on the machine.
protocol DomainRegistry {
    func add(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void)
    func remove(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void)
}

struct SystemDomainRegistry: DomainRegistry {
    func add(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void) {
        NSFileProviderManager.add(domain, completionHandler: completion)
    }

    func remove(_ domain: NSFileProviderDomain, completion: @escaping (Error?) -> Void) {
        NSFileProviderManager.remove(domain, completionHandler: completion)
    }
}

@MainActor
final class DomainModel: ObservableObject {
    @Published var domains: [DomainConfig] = DomainConfig.loadAll()
    @Published var statusMessage = ""

    /// Live progress of a repository validation/warm-up (followup P4). Non-nil
    /// drives a staged, indeterminate progress view; `stage` is a human label
    /// updated from Go `connect.stage` events; `requestId` cancels the in-flight
    /// FFI call.
    @Published var connectProgress: ConnectProgress?

    struct ConnectProgress {
        var stage: String
        let requestId: String
    }

    /// Tokens for the resync observers registered in `init` (prompts/071):
    /// removed in `deinit` so the throwaway `DomainModel()` instances the
    /// scripting hooks construct don't leak an observer per process launch.
    /// How domains reach fileproviderd; replaced by tests (see DomainRegistry).
    var registry: DomainRegistry = SystemDomainRegistry()

    private var domainConfigObserver: NSObjectProtocol?
    private var didBecomeActiveObserver: NSObjectProtocol?

    init() {
        // Capture the Go archive's stderr (connection diagnostics, panics) into
        // a durable app-group file. The app runs repo.connect/repo.validate
        // in-process, so without this its Go-side logging is lost. Do this first,
        // before any FFI call, so the very first connect is logged.
        if let logPath = Shared.appLogPath {
            try? FileManager.default.createDirectory(
                at: logPath.deletingLastPathComponent(), withIntermediateDirectories: true)
            KopiaFFI.setLogPath(logPath.path)
            appLog.info("app Go stderr → \(logPath.path, privacy: .public)")
        }

        // Optional logging (design §9.1): on by default in debug builds only.
        #if DEBUG
        KopiaFFI.setLoggingEnabled(true)
        #else
        KopiaFFI.setLoggingEnabled(false)
        #endif

        // Receive Go→Swift events in the app process (the extension installs its
        // own separate callback). Used for connect.stage during P4 validation.
        KopiaFFI.eventHandler = { [weak self] json in
            Task { @MainActor in self?.handleConnectEvent(json) }
        }
        KopiaFFI.installEventCallback()
        KopiaFFI.installPackageTypeLookup()

        // Resync `domains` from persisted DomainConfig whenever it changes
        // out from under this instance — another window's DomainModel, a
        // scripting hook's throwaway DomainModel in the same process, or (via
        // the foreground fallback) a scripting hook that ran in a separate
        // process launch (prompts/071).
        domainConfigObserver = NotificationCenter.default.addObserver(
            forName: .domainConfigChanged, object: nil, queue: .main
        ) { [weak self] _ in
            self?.domains = DomainConfig.loadAll()
        }
        didBecomeActiveObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didBecomeActiveNotification, object: nil, queue: .main
        ) { [weak self] _ in
            self?.domains = DomainConfig.loadAll()
        }
    }

    deinit {
        if let domainConfigObserver { NotificationCenter.default.removeObserver(domainConfigObserver) }
        if let didBecomeActiveObserver { NotificationCenter.default.removeObserver(didBecomeActiveObserver) }
    }

    private func handleConnectEvent(_ json: String) {
        guard connectProgress != nil,
              let data = json.data(using: .utf8),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              obj["kind"] as? String == "connect.stage",
              let stage = obj["stage"] as? String else {
            return
        }

        appLog.info("connect.stage: \(stage, privacy: .public)")

        switch stage {
        case "opening":       connectProgress?.stage = "Opening repository…"
        case "loading-index": connectProgress?.stage = "Loading snapshot index…"
        case "ready":         connectProgress?.stage = "Ready"
        default:              connectProgress?.stage = "Connecting…"
        }
    }

    /// A repository import that is waiting on the user to confirm that it will
    /// replace the current repository and invalidate existing domains. Non-nil
    /// drives the confirmation alert in ContentView.
    @Published var pendingSwitch: PendingSwitch?

    /// One kopia config + cache live in the App Group container, and the
    /// extension resolves them through a single shared path (runbook §1), so
    /// the tool hosts one repository at a time. Importing a different repo is a
    /// *switch*: existing domains (backed by the outgoing repo) must be removed
    /// first — removal drives the extension's flush-on-close, which snapshots
    /// any pending local edits into the still-current repo — and only then is
    /// the new config written. `apply` performs that write + addDomain.
    struct PendingSwitch {
        let newRepoName: String
        let existing: [DomainConfig]
        let apply: () -> Void
    }

    /// True once a repository is attached — its config exists in the App Group
    /// container — whether via filesystem connect or a token/config import. The
    /// "Add domain" tab needs this: a domain just names a source inside the
    /// already-attached repo, so there is nothing to add before one is attached.
    /// Re-evaluated on each render (connect/import publish statusMessage, which
    /// re-renders), so the gate updates as soon as a repo is attached.
    @Published private(set) var hasRepository = RepositoryStore.isAttached()

    /// Re-reads the Keychain. Cheap enough to call after every import, on
    /// activation, and from the "Reconnect from iCloud Keychain" button.
    func refreshRepositoryState() {
        hasRepository = RepositoryStore.isAttached()
    }

    /// The connect dialog's "Reconnect from iCloud Keychain" (prompts/095): attach
    /// the repository iCloud Keychain delivered, with no token pasted. Attaches the
    /// repository only — mounts are chosen manually, so the cost of a new device is
    /// predictable. Returns whether a repository was found.
    @discardableResult
    func reconnectFromKeychain() -> Bool {
        switch RepositoryStore.load() {
        case .found:
            refreshRepositoryState()
            announceKeychainRepository()
            return true
        case .missing:
            statusMessage = "No KopiaBrowser repository found in iCloud Keychain yet. It can take a few minutes to arrive on a new Mac — try again, or paste a token."
        case .corrupt:
            statusMessage = "The repository in iCloud Keychain could not be read. Paste a token to replace it."
        case .unavailable:
            statusMessage = "This build cannot use the Keychain (missing keychain-access-groups entitlement)."
        case .failed:
            statusMessage = "The Keychain could not be read (is the Mac unlocked?)."
        }

        return false
    }

    /// At launch: if the Keychain already holds a repository this device has not
    /// been told about, say so once ("found a pre-existing KopiaBrowser connection
    /// and re-established it").
    func announceKeychainRepositoryIfNew() {
        guard hasRepository, !Shared.defaults.bool(forKey: Shared.repositoryAnnouncedKey) else { return }
        announceKeychainRepository()
    }

    private func announceKeychainRepository() {
        Shared.defaults.set(true, forKey: Shared.repositoryAnnouncedKey)
        statusMessage = "Found your KopiaBrowser repository in iCloud Keychain and reconnected. Pick what to mount."
    }

    // MARK: repository password sync (prompts/013)

    /// Mirrors `Shared.syncCredentialsViaICloud` for the UI.
    @Published var syncCredentialsViaICloud = Shared.syncCredentialsViaICloud

    /// Turns iCloud Keychain sync of the repository connection (storage
    /// credentials and password) on or off and re-stores it to match. Turning it off
    /// also removes the synced copy from the user's other Macs (the UI confirms
    /// first).
    func setCredentialSync(_ enabled: Bool) {
        guard enabled != syncCredentialsViaICloud else { return }

        guard hasRepository else {
            Shared.syncCredentialsViaICloud = enabled
            syncCredentialsViaICloud = enabled
            return
        }

        if RepositoryStore.setSyncEnabled(enabled) {
            syncCredentialsViaICloud = enabled
            statusMessage = enabled
                ? "The repository connection now syncs through iCloud Keychain."
                : "The repository connection is now stored on this Mac only."
        } else {
            syncCredentialsViaICloud = Shared.syncCredentialsViaICloud
            refreshRepositoryState()
            statusMessage = "couldn't change syncing; if the repository stops opening, paste its token again"
        }
    }

    // MARK: repository connection

    /// Development/test path: attach a filesystem repository (the P0 fixture,
    /// `--add-test-domain`). Filesystem is refused by RepositoryPolicy in a Release
    /// build.
    func connect(storagePath: String, password: String) {
        let storage: [String: Any] = ["type": "filesystem", "config": ["path": storagePath]]

        if attachRepository(storage: storage, password: password) {
            statusMessage = "connected: \(storagePath)"
        }
    }

    /// Import a kopia config the user created with the CLI (any backend —
    /// filesystem, Storj, S3, …). The config is copied into the App Group
    /// container with its cache directory rewritten to a container path the
    /// sandboxed extension can write; the password is stored; a domain is
    /// added for `source`. See runbook §"Pointing the tool at your own repo".
    @discardableResult
    func importConfig(fromPath userConfigPath: String, source: String, password: String,
                      displayName: String, readOnly: Bool) -> Bool {
        do {
            let raw = try Data(contentsOf: URL(fileURLWithPath: userConfigPath))

            guard let cfg = try JSONSerialization.jsonObject(with: raw) as? [String: Any] else {
                statusMessage = "config is not a JSON object: \(userConfigPath)"
                return false
            }

            return finishImport(config: cfg, password: password, source: source,
                                displayName: displayName, readOnly: readOnly)
        } catch {
            statusMessage = "import failed: \(error.localizedDescription)"
            return false
        }
    }

    /// Test hook (prompts/124 A2, `--import-descriptor` with "subpaths"): attach
    /// the repository from a CLI-made kopia config, then mount one r/w subdomain
    /// per subpath of `source`, named "<displayName>-<subpath>".
    @discardableResult
    func importConfigSubpaths(fromPath userConfigPath: String, source: String, password: String,
                              displayName: String, subpaths: [String]) -> Bool {
        guard let raw = FileManager.default.contents(atPath: userConfigPath),
              let cfg = try? JSONSerialization.jsonObject(with: raw) as? [String: Any],
              let storage = cfg["storage"] as? [String: Any] else {
            statusMessage = "bad config: \(userConfigPath)"
            return false
        }

        guard attachRepository(storage: storage, password: password) else { return false }

        for sp in subpaths {
            addDomain(displayName: "\(displayName)-\(sp)", source: source, readOnly: false, subpath: sp)
        }
        return true
    }

    /// Import a repository from a kopia connection token (the output of
    /// `kopia repository status -st`). The token base64url-encodes a JSON blob
    /// containing the storage connection info AND the repository password, so it
    /// is a complete, self-contained descriptor — no config file or separate
    /// password entry needed. SECURITY: the token embeds the password; it is
    /// never logged and never persisted by the UI. The storage config and the password
    /// are stored together as one Keychain record (RepositoryStore); nothing is
    /// written to disk.
    @discardableResult
    func importToken(_ token: String, source: String, displayName: String,
                     readOnly: Bool) -> Bool {
        let trimmed = token.trimmingCharacters(in: .whitespacesAndNewlines)

        guard let (storage, password) = Self.decodeToken(trimmed) else {
            // SECURITY: never log the token itself — it embeds the password.
            appLog.error("importToken: could not decode token (\(trimmed.count, privacy: .public) chars)")
            statusMessage = "could not decode token — run `kopia repository status -st` and paste its token"
            return false
        }

        let storageType = (storage["type"] as? String) ?? "?"
        appLog.info("importToken: decoded \(storageType, privacy: .public) storage for source \(source, privacy: .public)")

        // A repository.config's `storage` section is exactly the token's
        // connection info; kopia fills hostname/username/etc. with local
        // defaults when absent. Cache dir is rewritten below in finishImport.
        let cfg: [String: Any] = ["storage": storage]
        return finishImport(config: cfg, password: password, source: source,
                            displayName: displayName, readOnly: readOnly)
    }

    /// Decode a kopia `from-config` token: base64url(no padding) of
    /// `{"version":"1","storage":{…},"password":"…"}`. Returns the storage dict
    /// and the password, or nil if the token is malformed / unsupported.
    static func decodeToken(_ token: String) -> (storage: [String: Any], password: String)? {
        // base64url → standard base64 with padding for Foundation.
        var b64 = token.replacingOccurrences(of: "-", with: "+")
            .replacingOccurrences(of: "_", with: "/")
        let rem = b64.count % 4
        if rem != 0 { b64 += String(repeating: "=", count: 4 - rem) }

        guard let data = Data(base64Encoded: b64),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              (obj["version"] as? String) == "1",
              let storage = obj["storage"] as? [String: Any],
              let password = obj["password"] as? String, !password.isEmpty
        else { return nil }

        return (storage, password)
    }

    /// A cache directory with a zero/absent size makes kopia build a content
    /// cache whose persistent backing is nil, then crash (SIGSEGV) on the
    /// first blob fetch (internal/cache: NewStorageOrNil returns nil when
    /// maxBytes<=0, but NewContentCache still wraps it). The config-file
    /// import inherits sizes from the user's config; the token import has
    /// only cacheDirectory, so default the sizes here. 5 GB matches kopia's
    /// own defaults. Pure function (extracted for testability, see
    /// prompts/026-swift-test-coverage-70-percent.md Q2): only touches the two size keys, never
    /// cacheDirectory itself.
    static func withDefaultedCacheSizes(_ caching: [String: Any]) -> [String: Any] {
        RepositoryConnection.withDefaultedCacheSizes(caching)
    }

    /// Shared tail for every import: check the storage configuration against what
    /// this version supports, then store the repository connection (storage config +
    /// password) as one Keychain record. Nothing is written to disk. Never logs the
    /// password. Attaching a repository and adding a domain to it are separate
    /// actions (prompts/054's picker adds domains for sources it discovers inside
    /// the repo), so this does not add one.
    @discardableResult
    private func attachRepository(storage: [String: Any], password: String) -> Bool {
        if case .unsupported(let why) = RepositoryPolicy.check(storage: storage) {
            statusMessage = "This repository can't be used yet: \(why)."
            return false
        }

        guard RepositoryStore.save(RepositoryConnection(storage: storage, password: password)) else {
            statusMessage = "couldn't store the repository connection in the Keychain"
            return false
        }

        refreshRepositoryState()
        Shared.defaults.set(true, forKey: Shared.repositoryAnnouncedKey)
        return true
    }

    /// Shared tail for both config-file and token imports that also add a
    /// domain (the scripted/legacy paths — the picker's own connect dialog
    /// uses `importTokenRepoOnly` instead, which skips this).
    @discardableResult
    private func finishImport(config: [String: Any], password: String, source: String,
                              displayName: String, readOnly: Bool) -> Bool {
        guard let storage = config["storage"] as? [String: Any] else {
            statusMessage = "the config has no storage section"
            return false
        }

        guard attachRepository(storage: storage, password: password) else { return false }

        let storageType = (storage["type"] as? String) ?? "?"
        appLog.info("imported \(storageType, privacy: .public) config for \(source, privacy: .public)")

        // Validate + warm the cache before adding the domain (P4): opening
        // the repo now fails fast on a bad token/unreachable backend and
        // shows staged progress, instead of silently creating a broken
        // domain the extension can't open.
        validateAndAddDomain(source: source, displayName: displayName, readOnly: readOnly)
        return true
    }

    /// Attach a repository from a token without adding a domain — the
    /// picker's "Pick Backing Repository" dialog (prompts/054) only needs to
    /// establish the repository; the picker itself lists sources inside it
    /// and mounts domains explicitly, per-row.
    @discardableResult
    func importTokenRepoOnly(_ token: String) -> Bool {
        let trimmed = token.trimmingCharacters(in: .whitespacesAndNewlines)

        guard let (storage, password) = Self.decodeToken(trimmed) else {
            // SECURITY: never log the token itself — it embeds the password.
            appLog.error("importTokenRepoOnly: could not decode token (\(trimmed.count, privacy: .public) chars)")
            statusMessage = "could not decode token — run `kopia repository status -st` and paste its token"
            return false
        }

        let storageType = (storage["type"] as? String) ?? "?"
        appLog.info("importTokenRepoOnly: decoded \(storageType, privacy: .public) storage")

        guard attachRepository(storage: storage, password: password) else { return false }
        statusMessage = "repository connected"
        return true
    }

    /// Gate a repo-only token import: if domains already exist they are
    /// backed by the current repository, so attaching a new one is a switch —
    /// ask first (see `requestImportToken`).
    func requestImportTokenRepoOnly(_ token: String) {
        gateImport(newRepoName: "the new repository") { [weak self] in
            self?.importTokenRepoOnly(token)
        }
    }

    /// Open the just-written repository config on a background thread to
    /// validate credentials/reachability and warm the shared metadata cache,
    /// showing staged progress; add the domain only on success (followup P4).
    func validateAndAddDomain(source: String, displayName: String, readOnly: Bool) {
        guard let spec = RepositoryStore.openSpec() else {
            statusMessage = "no repository connection to validate"
            return
        }

        let requestId = UUID().uuidString
        connectProgress = ConnectProgress(stage: "Connecting…", requestId: requestId)
        statusMessage = ""

        // SECURITY: log the non-secret validate inputs (source), never the
        // password or the in-memory config (which holds credentials).
        appLog.info("validate: in-memory config source=\(source, privacy: .public) req=\(requestId, privacy: .public)")

        let args = RepoValidateArgs(config: spec.config, password: spec.password, source: source)

        Task.detached {
            do {
                try KopiaFFI.callVoid(op: "repo.validate", requestID: requestId, args: args)
                appLog.info("validate: succeeded for \(source, privacy: .public); adding domain")
                await MainActor.run { [weak self] in
                    guard let self, self.connectProgress?.requestId == requestId else { return }
                    self.connectProgress = nil
                    self.addDomain(displayName: displayName, source: source, readOnly: readOnly)
                }
            } catch {
                // FFIError.errorDescription is "<code>: <message>" — the Go code
                // classifies the failure (bad-password/repo-not-found/op-failed);
                // the app-stderr.log holds the matching Go-side detail, including
                // the sources that actually exist when this is a source miss.
                appLog.error("validate: FAILED for \(source, privacy: .public): \(error.localizedDescription, privacy: .public)")
                await MainActor.run { [weak self] in
                    guard let self, self.connectProgress?.requestId == requestId else { return }
                    self.connectProgress = nil
                    self.statusMessage = "connect failed: \(error.localizedDescription)"
                }
            }
        }
    }

    /// Cancel an in-flight validation (P4): ask Go to cancel the request and
    /// drop the progress. The detached task's completion is ignored because the
    /// requestId no longer matches.
    func cancelConnect() {
        guard let p = connectProgress else { return }
        try? KopiaFFI.callVoid(op: "request.cancel", args: ["requestId": p.requestId])
        connectProgress = nil
        statusMessage = "connect cancelled"
    }

    // MARK: repository switching

    /// Gate a token import: if domains already exist they are backed by the
    /// current repository, so importing a new one is a switch — ask first.
    func requestImportToken(_ token: String, source: String, displayName: String, readOnly: Bool) {
        gateImport(newRepoName: displayName) { [weak self] in
            self?.importToken(token, source: source, displayName: displayName, readOnly: readOnly)
        }
    }

    /// Gate a config-file import (see `requestImportToken`).
    func requestImportConfig(fromPath path: String, source: String, password: String,
                             displayName: String, readOnly: Bool) {
        gateImport(newRepoName: displayName) { [weak self] in
            self?.importConfig(fromPath: path, source: source, password: password,
                               displayName: displayName, readOnly: readOnly)
        }
    }

    private func gateImport(newRepoName: String, apply: @escaping () -> Void) {
        if domains.isEmpty {
            apply() // first repo — nothing to invalidate
        } else {
            pendingSwitch = PendingSwitch(newRepoName: newRepoName, existing: domains, apply: apply)
        }
    }

    /// User confirmed the switch: remove the outgoing repo's domains (each
    /// removal flushes a final snapshot via the extension), then apply the
    /// import. The new config is written only after every old domain is gone,
    /// so flush-on-close snapshots land in the correct (outgoing) repository.
    func confirmSwitch() {
        guard let ps = pendingSwitch else { return }
        performSwitch(ps)
    }

    func performSwitch(_ ps: PendingSwitch) {
        pendingSwitch = nil
        removeDomains(ps.existing) { ps.apply() }
    }

    /// Does nothing once the switch has moved on, since dismissing the alert
    /// calls this after any of its buttons.
    func cancelSwitch() {
        guard pendingSwitch != nil else { return }
        pendingSwitch = nil
        switchCancelled()
    }

    func switchCancelled() {
        statusMessage = "switch cancelled — current repository unchanged"
    }

    /// Remove `configs` one at a time, then run `completion`. After each
    /// removal the writer closes the domain's session (`repo.closeDomain` →
    /// `debounce flushAndClose`), which snapshots pending edits into the
    /// outgoing repository before the next domain goes (prompts/156: the
    /// extension's invalidate no longer closes a writer session).
    private func removeDomains(_ configs: [DomainConfig], completion: @escaping () -> Void) {
        var remaining = configs

        func step() {
            guard let cfg = remaining.first else {
                completion()
                return
            }
            remaining.removeFirst()

            statusMessage = "snapshotting & removing \(cfg.displayName)…"
            let domain = NSFileProviderDomain(
                identifier: NSFileProviderDomainIdentifier(rawValue: cfg.id),
                displayName: cfg.displayName)

            registry.remove(domain) { error in
                Task { @MainActor in
                    if let error {
                        // Stop the switch: leave the current repo intact rather
                        // than half-switching with a stale config.
                        self.statusMessage = "could not remove \(cfg.displayName): \(error.localizedDescription) — switch aborted"
                        return
                    }
                    self.domains.removeAll { $0.id == cfg.id }
                    DomainConfig.saveAfterRemoving([cfg.id], remaining: self.domains)
                    WriterAgent.closeSessionThenRemoveState(for: [cfg.id]) { step() }
                }
            }
        }

        step()
    }

    // MARK: domains

    func addDomain(displayName: String, source: String, readOnly: Bool, pinnedManifestID: String? = nil,
                   subpath: String? = nil) {
        // Idempotency guard (prompts/071): a stale toggle in SnapshotPickerView
        // can turn "on" a row that already has a matching domain (e.g. added by
        // a scripting hook this instance hasn't heard about yet); without this,
        // that produces a second, duplicate domain for the same source instead
        // of a no-op.
        guard !domains.contains(where: {
            $0.source == source && $0.readOnly == readOnly && $0.pinnedManifestID == pinnedManifestID
                && $0.subpath == subpath
        }) else {
            statusMessage = "\(displayName) is already mounted for this source"
            return
        }

        // prompts/091 Task 3/5: reject a r/w subpath that overlaps any
        // existing r/w domain of the same source (or coexists with a r/w
        // full-source one), both directions. The picker (Task 1/4) checks
        // this live too, but addDomain is the final, authoritative guard.
        // prompts/125: read-only and pinned domains never commit, so they are
        // exempt on both sides.
        let check = canMountSubpath(source: source, subpath: subpath, readOnly: readOnly,
                                    pinnedManifestID: pinnedManifestID)
        guard check.ok else {
            statusMessage = "cannot add \(displayName): \(check.reason ?? "overlaps an existing domain")"
            return
        }

        // prompts/142: fileproviderd refuses a second domain with a display
        // name already in use, and the picker names a pin by its snapshot's
        // time to the minute, so two pins can ask for the same name.
        let uniqueName = Self.uniqueDisplayName(displayName, taken: Set(domains.map(\.displayName)))
        let config = DomainConfig(displayName: uniqueName, source: source, readOnly: readOnly,
                                  pinnedManifestID: pinnedManifestID, subpath: subpath)
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: uniqueName)
        // prompts/172: no trash (Q9); tell fileproviderd not to sync one.
        domain.supportsSyncingTrash = false

        registry.add(domain) { error in
            Task { @MainActor in
                if let error {
                    appLog.error("add domain \(uniqueName, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
                    self.statusMessage = "add domain failed: \(error.localizedDescription)"
                    return
                }

                self.domains.append(config)
                DomainConfig.saveAll(self.domains)
                self.statusMessage = "domain \(uniqueName) added — check Finder"
            }
        }
    }

    /// `name`, or `name-2`, `name-3`, … : the first not in `taken`. A
    /// hyphen, not a space: the CloudStorage folder name drops spaces
    /// ("Pin 2" would be KopiaBrowser-Pin2).
    nonisolated static func uniqueDisplayName(_ name: String, taken: Set<String>) -> String {
        guard taken.contains(name) else { return name }
        var n = 2
        while taken.contains("\(name)-\(n)") { n += 1 }
        return "\(name)-\(n)"
    }

    /// "Restore from…" (prompts/054): mounts one chosen manifest as its own
    /// separate, ephemeral, read-only domain. A thin wrapper over addDomain —
    /// readOnly is implied by pinning (Go rejects the combination otherwise).
    func addRestoreDomain(displayName: String, source: String, manifestID: String) {
        addDomain(displayName: displayName, source: source, readOnly: true, pinnedManifestID: manifestID)
    }

    /// The read-write, non-pinned, FULL-source domain for `source`, if any.
    /// Subpath slices (prompts/091) are deliberately excluded: the picker's
    /// "Mount read-write" toggle means "the whole source", and before this
    /// helper it matched any read-write domain of the source — so it showed ON
    /// for a source that only had slices, and switching it OFF removed a slice.
    func fullSourceReadWriteDomain(for source: String) -> DomainConfig? {
        domains.first { $0.source == source && !$0.readOnly && $0.pinnedManifestID == nil && $0.subpath == nil }
    }

    /// True if a domain scoped to `subpath` (nil = full source) could be
    /// created for `source` without overlapping any domain already mounted
    /// for that same source (prompts/091 Task 3): segment-wise prefix/
    /// contains/equal comparison, plus the full-source + any-subpath
    /// exclusion. Exposed so the subpath picker (Task 4) can surface a
    /// rejection inline as the user browses, not just as a post-hoc
    /// validation error from addDomain.
    ///
    /// prompts/125: the overlap rule protects the source's one shared
    /// snapshot lineage, so it applies only between domains that commit to
    /// it (read/write and unpinned). A read-only or pinned domain never
    /// commits, so it may sit beside anything, including a r/w domain of the
    /// very same path. The defaults describe a r/w live candidate.
    func canMountSubpath(source: String, subpath: String?, readOnly: Bool = false,
                         pinnedManifestID: String? = nil) -> (ok: Bool, reason: String?) {
        guard Self.commitsToLineage(readOnly: readOnly, pinnedManifestID: pinnedManifestID) else {
            return (true, nil)
        }

        let candidateSegs = pathSegments(subpath)

        for existing in domains where existing.source == source
            && Self.commitsToLineage(readOnly: existing.readOnly, pinnedManifestID: existing.pinnedManifestID) {
            let existingSegs = pathSegments(existing.subpath)

            if candidateSegs.isEmpty || existingSegs.isEmpty {
                return (false, "a full-source domain and a subpath domain of the same source can't coexist")
            }

            if isPathPrefix(candidateSegs, of: existingSegs) || isPathPrefix(existingSegs, of: candidateSegs) {
                let existingLabel = existing.subpath ?? "(full source)"
                return (false, "overlaps the existing domain scoped to \"\(existingLabel)\"")
            }
        }

        return (true, nil)
    }

    /// True for a domain that commits into its source's snapshot lineage:
    /// read/write and not pinned to a manifest (prompts/125).
    private static func commitsToLineage(readOnly: Bool, pinnedManifestID: String?) -> Bool {
        !readOnly && pinnedManifestID == nil
    }

    private func pathSegments(_ subpath: String?) -> [String] {
        (subpath ?? "").split(separator: "/").map(String.init)
    }

    /// True if `a` is a path-segment prefix of `b` (or equal) — segment-wise,
    /// so "foo/A" never spuriously matches "foo/AB".
    private func isPathPrefix(_ a: [String], of b: [String]) -> Bool {
        guard a.count <= b.count else { return false }
        return Array(b.prefix(a.count)) == a
    }

    /// Lists the immediate subdirectories of `path` within `source`'s latest
    /// snapshot, without needing a domain/session for it to exist yet — the
    /// subpath picker's (prompts/091 Task 1/4) lazy, one-level-at-a-time
    /// browsing primitive. `path` is relative to source's root, no leading
    /// slash; empty lists source's own top-level children.
    // nonisolated (prompts/186): same reason as listSnapshots below. On the
    // main actor, source.listDir blocked the app for every directory level
    // the subpath picker opened (beachball on a large source over B2).
    nonisolated func listSubpathChildren(source: String, path: String) async throws -> [SourceDirEntryOut] {
        guard let spec = RepositoryStore.openSpec() else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSLocalizedDescriptionKey: "no repository connected"])
        }

        let result: SourceListDirResult = try KopiaFFI.call(op: "source.listDir", args: SourceListDirArgs(
            config: spec.config, password: spec.password, source: source, path: path))

        return result.entries
    }

    /// Lists snapshot manifests for `source` by opening a throwaway, read-only
    /// session against the currently attached repository — the picker's data
    /// source for browsing a source's history before deciding whether to
    /// mount anything (prompts/054), so it works whether or not `source`
    /// already has a domain.
    // nonisolated (prompts/075): DomainModel is @MainActor, and these block in
    // the Go FFI for as long as the repository takes to answer. On the main
    // actor that froze the whole app while the repository was unreachable
    // (seen in the VM with the repo unreadable), and since 075 the picker
    // lists on every activation. A nonisolated async func runs on the global
    // executor (SE-0338).
    nonisolated func listSnapshots(source: String) async throws -> [ManifestOut] {
        guard let spec = RepositoryStore.openSpec() else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSLocalizedDescriptionKey: "no repository connected"])
        }

        let stateDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("kopiabrowser-picker-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: stateDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: stateDir) }

        let opened: RepoOpenResult = try KopiaFFI.call(op: "repo.open", args: RepoOpenArgs(
            config: spec.config, password: spec.password, source: source,
            stateDir: stateDir.path, readOnly: true))
        defer { try? KopiaFFI.callVoid(op: "repo.close", handle: opened.handle, args: nil as KopiaFFI.Nothing?) }

        let list: SnapshotListResult = try KopiaFFI.call(
            op: "snapshot.list", handle: opened.handle, args: nil as KopiaFFI.Nothing?)

        return list.manifests
    }

    /// Lists every distinct source that exists anywhere in the attached
    /// repository, mounted or not — the picker's discovery mechanism
    /// (prompts/054), so sources without a domain yet are still browsable.
    nonisolated func listSources() async throws -> [SourceOut] {
        guard let spec = RepositoryStore.openSpec() else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSLocalizedDescriptionKey: "no repository connected"])
        }

        let result: RepoSourcesResult = try KopiaFFI.call(
            op: "repo.sources", args: RepoSourcesArgs(config: spec.config, password: spec.password))

        return result.sources
    }

    func removeDomain(_ config: DomainConfig) {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        registry.remove(domain) { error in
            Task { @MainActor in
                if let error {
                    self.statusMessage = "remove failed: \(error.localizedDescription)"
                    return
                }

                self.domains.removeAll { $0.id == config.id }
                DomainConfig.saveAfterRemoving([config.id], remaining: self.domains)
                // prompts/156: the writer's session outlives the Provider;
                // close it (flushing pending edits) before the state goes.
                WriterAgent.closeSessionThenRemoveState(for: [config.id])
                self.statusMessage = "domain \(config.displayName) removed"
            }
        }
    }

    /// Q4 "Fetch now": signal the working set (→ extension polls and picks up
    /// external changes via rebaseToLatest). The extension's own poll + 15-min
    /// timer + Finder custom action cover the same ground; this is the
    /// app-UI entry point.
    func refresh(_ config: DomainConfig) {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        guard let manager = NSFileProviderManager(for: domain) else {
            appLog.error("refresh: no manager for \(config.id, privacy: .public)")
            statusMessage = "refresh failed: no manager for \(config.displayName)"
            return
        }

        appLog.info("refresh: signaling working set for \(config.displayName, privacy: .public)")
        manager.signalEnumerator(for: .workingSet) { error in
            Task { @MainActor in
                self.statusMessage = error.map { "refresh failed: \($0.localizedDescription)" }
                    ?? "refreshed \(config.displayName)"
            }
        }
    }

    /// Picks up a rebuilt `Provider.appex` without paying for the full
    /// fileproviderd reconciliation a bare `kill` of the extension process
    /// triggers (prompts/025-graceful-restart-path.md): `.temporary` tells the system
    /// this domain is going away on purpose, rather than looking like an
    /// unannounced crash, before we reconnect it.
    func reloadExtension(_ config: DomainConfig) {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        guard let manager = NSFileProviderManager(for: domain) else {
            appLog.error("reloadExtension: no manager for \(config.id, privacy: .public)")
            statusMessage = "reload failed: no manager for \(config.displayName)"
            return
        }

        Task { @MainActor in
            do {
                appLog.info("reloadExtension: disconnecting \(config.displayName, privacy: .public)")
                try await manager.disconnect(reason: "dev reload", options: .temporary)
                try await manager.reconnect()
                self.statusMessage = "reloaded \(config.displayName)"
            } catch {
                appLog.error("reloadExtension: \(error.localizedDescription, privacy: .public)")
                self.statusMessage = "reload failed: \(error.localizedDescription)"
            }
        }
    }
}
