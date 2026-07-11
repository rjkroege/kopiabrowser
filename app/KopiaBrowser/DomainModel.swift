// Domain management (design.md §4): one NSFileProviderDomain per
// (repository, source) pair; configs persist in the app-group defaults so
// the extension can find its repository settings.

import FileProvider
import Foundation
import KopiaExtension
import os

private let appLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "app")

@MainActor
final class DomainModel: ObservableObject {
    @Published var domains: [DomainConfig] = DomainConfig.loadAll()
    @Published var statusMessage = ""

    // MARK: repository connection

    func connect(storagePath: String, password: String) {
        guard let configURL = Shared.kopiaConfigPath else {
            statusMessage = "no app group container — check entitlements"
            return
        }

        do {
            try FileManager.default.createDirectory(
                at: configURL.deletingLastPathComponent(), withIntermediateDirectories: true)

            let cacheDir = configURL.deletingLastPathComponent().appendingPathComponent("cache").path

            try KopiaFFI.callVoid(op: "repo.connect", args: RepoConnectArgs(
                configPath: configURL.path,
                password: password,
                storageType: "filesystem",
                storagePath: storagePath,
                cacheDir: cacheDir))

            if !CredentialStore.setPassword(password, account: configURL.path) {
                statusMessage = "connected, but storing the repository password failed"
                return
            }

            statusMessage = "connected: \(storagePath)"
        } catch {
            statusMessage = "connect failed: \(error.localizedDescription)"
        }
    }

    // MARK: domains

    func addDomain(displayName: String, source: String, readOnly: Bool) {
        let config = DomainConfig(displayName: displayName, source: source, readOnly: readOnly)
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: displayName)

        NSFileProviderManager.add(domain) { error in
            Task { @MainActor in
                if let error {
                    self.statusMessage = "add domain failed: \(error.localizedDescription)"
                    return
                }

                self.domains.append(config)
                DomainConfig.saveAll(self.domains)
                self.statusMessage = "domain \(displayName) added — check Finder"
            }
        }
    }

    func removeDomain(_ config: DomainConfig) {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        NSFileProviderManager.remove(domain) { error in
            Task { @MainActor in
                if let error {
                    self.statusMessage = "remove failed: \(error.localizedDescription)"
                    return
                }

                self.domains.removeAll { $0.id == config.id }
                DomainConfig.saveAll(self.domains)
                self.statusMessage = "domain \(config.displayName) removed"
            }
        }
    }

    /// Q4 "Fetch now": signal the working set (→ extension polls) and the
    /// `.snapshots` container (→ its manifest folders re-enumerate). The
    /// extension's own poll + 15-min timer + Finder custom action cover the
    /// same ground; this is the app-UI entry point.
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
            appLog.info("refresh: working-set signal returned \(error?.localizedDescription ?? "ok", privacy: .public)")
        }
        manager.signalEnumerator(for: NSFileProviderItemIdentifier(".snapshots")) { error in
            Task { @MainActor in
                self.statusMessage = error.map { "refresh failed: \($0.localizedDescription)" }
                    ?? "refreshed \(config.displayName)"
            }
        }
    }
}
