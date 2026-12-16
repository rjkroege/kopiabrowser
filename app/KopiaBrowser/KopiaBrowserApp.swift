import FileProvider
import KopiaExtension
import ServiceManagement
import SwiftUI

extension Notification.Name {
    /// Posted by the File menu's "Pick Backing Repository…" command; ContentView
    /// observes it to open the same sheet as the toolbar "Connect…" button.
    static let pickBackingRepository = Notification.Name("org.liqui.kopiabrowser.pickBackingRepository")

    /// Posted by the File menu's "Put Back…" command (prompts/063, fourth
    /// proposal); ContentView observes it to present PutBackView.
    static let putBack = Notification.Name("org.liqui.kopiabrowser.putBack")
}

@main
struct KopiaBrowserApp: App {
    @StateObject private var model = DomainModel()

    init() {
        // Before the hooks: --writer-unregister must win over this launch's
        // own registration; --writer-register registers without the reload.
        let args = CommandLine.arguments
        if !args.contains("--writer-unregister") && !args.contains("--writer-register") {
            WriterAgent.ensureRegistered()
        }
        Self.applyScriptingHooks(CommandLine.arguments)
    }

    /// Dispatches the CLI scripting hooks used by acceptance checks and
    /// tools/e2e.sh (--reset-domains, --poll-now, --import-descriptor,
    /// --add-test-domain). Extracted from init() (behavior-preserving) so
    /// tests can drive it with a synthetic argument array — CommandLine.arguments
    /// is fixed per-process and can't be varied between test cases otherwise
    /// (see prompts/026-swift-test-coverage-70-percent.md Q1). Each matching hook constructs its own
    /// throwaway DomainModel, exactly as the inline version did.
    static func applyScriptingHooks(_ args: [String]) {
        // prompts/124: the KopiaWriter launch agent. --writer-unregister turns
        // it off (every mount drops to read-only after a reload);
        // --writer-status only reports. Both write the status to the app log
        // and, in Debug, to /tmp/kopiabrowser-testrepo/writer-status.txt.
        if args.contains("--writer-unregister") {
            WriterAgent.unregister()
        }
        // prompts/135: turn the writer back on without reloading any domain,
        // to check that r/o-fallback Providers move to it by themselves.
        if args.contains("--writer-register") && !args.contains("--writer-unregister") {
            WriterAgent.ensureRegistered(reloadDomains: false)
            WriterAgent.wakeReadWriteDomains()
        }
        if args.contains("--writer-status") || args.contains("--writer-unregister") || args.contains("--writer-register") {
            WriterAgent.report()
        }

        // Scripting hook: remove every registered domain and forget its
        // config — used by acceptance/e2e to start from a clean slate.
        // prompts/132: also delete the state dirs (store, prefetch cache), as
        // removeDomain does. Once every removal has finished, every state dir
        // goes except those of domains that failed to remove; that also
        // reclaims orphans left by earlier resets.
        if args.contains("--reset-domains") {
            NSFileProviderManager.getDomainsWithCompletionHandler { domains, _ in
                let group = DispatchGroup()
                let lock = NSLock()
                var failed = Set<String>()

                for domain in domains {
                    group.enter()
                    NSFileProviderManager.remove(domain) { error in
                        if let error {
                            appLog.error("reset-domains: remove \(domain.identifier.rawValue, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
                            lock.lock()
                            failed.insert(domain.identifier.rawValue)
                            lock.unlock()
                        }
                        group.leave()
                    }
                }
                DomainConfig.saveAll([], intentionalClear: true)

                group.notify(queue: .main) {
                    // prompts/156: close the writer's sessions first.
                    let removed = domains.map(\.identifier.rawValue).filter { !failed.contains($0) }
                    WriterAgent.closeSessionThenRemoveState(for: removed, except: failed)
                }
            }
        }

        // Scripting hook (prompts/095): wipe every trace of the repository connection
        // on this Mac — the Keychain record, the pre-095 password item/file, the old
        // config file and kopia's cache — so the token can be pasted again. Deleting
        // a synchronizable item also deletes it on the user's other Macs. Unmount
        // every domain first.
        //   open KopiaBrowser.app --args --reset-repository
        if args.contains("--reset-repository") {
            RepositoryStore.wipeAll()
            appLog.info("reset-repository: wiped the repository connection on this Mac")
        }

        // Scripting hook: remove exactly one domain by its raw identifier,
        // without touching any others — for cleaning up broken/orphaned
        // registrations (e.g. the KopiaBrowser-Ghost fallout,
        // prompts/004-stray-ghost-domain.md) without --reset-domains' blanket wipe. Targets the
        // identifier directly rather than going through
        // getDomainsWithCompletionHandler: a domain fileproviderd
        // speculatively registered from a bare NSFileProviderManager(for:)
        // call (never through .add()) does not necessarily show up in that
        // list, but NSFileProviderManager.remove still accepts a
        // client-constructed NSFileProviderDomain value for it, the same way
        // the speculative registration was created in the first place.
        //   open KopiaBrowser.app --args --remove-domain-id <identifier>
        if let i = args.firstIndex(of: "--remove-domain-id"), i + 1 < args.count {
            let identifier = args[i + 1]
            let domain = NSFileProviderDomain(
                identifier: NSFileProviderDomainIdentifier(rawValue: identifier),
                displayName: identifier)
            NSFileProviderManager.remove(domain) { error in
                if let error {
                    appLog.error("remove-domain-id \(identifier, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
                } else {
                    appLog.info("remove-domain-id \(identifier, privacy: .public) succeeded")
                    // prompts/070: mirror removeDomain(_:)'s completion-handler
                    // logic so this raw-identifier path doesn't leave a stale
                    // DomainConfig entry behind — identifier-based match since
                    // --remove-domain-id takes a raw identifier, not a config.
                    DomainConfig.saveAfterRemoving([identifier], remaining: DomainConfig.loadAll().filter { $0.id != identifier })
                    // prompts/091: mirror removeDomain(_:)'s state-dir cleanup
                    // too, after the writer's session closes (prompts/156).
                    WriterAgent.closeSessionThenRemoveState(for: [identifier])
                }
            }
        }

        // Scripting hook: trigger the "Refresh" path (working-set signal →
        // extension polls) for every domain, without clicking the UI.
        if args.contains("--poll-now") {
            let model = DomainModel()
            Task { @MainActor in
                for config in DomainConfig.loadAll() {
                    model.refresh(config)
                }
            }
        }

        #if DEBUG
        // Scripting hook (prompts/154): ask fileproviderd to reimport one
        // domain's items, so every item comes back as a createItem with
        // .mayAlreadyExist and the reimport match can be watched live. Takes
        // the domain's identifier or display name. Debug only: a reimport of
        // a real domain re-checks every item, and matches nothing that has
        // local changes.
        //   open KopiaBrowser.app --args --reimport-domain <identifier|name>
        if let i = args.firstIndex(of: "--reimport-domain"), i + 1 < args.count {
            let wanted = args[i + 1]
            NSFileProviderManager.getDomainsWithCompletionHandler { domains, error in
                guard let domain = domains.first(where: { $0.identifier.rawValue == wanted || $0.displayName == wanted }),
                      let manager = NSFileProviderManager(for: domain) else {
                    appLog.error("reimport-domain \(wanted, privacy: .public): no such domain (\(error?.localizedDescription ?? "none", privacy: .public))")
                    return
                }
                appLog.error("reimport-domain \(domain.identifier.rawValue, privacy: .public) (\(domain.displayName, privacy: .public)): asking fileproviderd to reimport below the root")
                manager.reimportItems(below: .rootContainer) { error in
                    if let error {
                        appLog.error("reimport-domain \(domain.identifier.rawValue, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
                    } else {
                        appLog.error("reimport-domain \(domain.identifier.rawValue, privacy: .public): reimport started")
                    }
                }
            }
        }
        #endif

        // Scripting hook: import an existing kopia config from a JSON
        // descriptor {configPath, source, password, name, readOnly}, so a
        // repo built via the CLI (any backend) can be wired non-interactively.
        //   open KopiaBrowser.app --args --import-descriptor /path/to/desc.json
        if let i = args.firstIndex(of: "--import-descriptor"), i + 1 < args.count {
            let descPath = args[i + 1]
            let model = DomainModel()

            Task { @MainActor in
                guard let data = FileManager.default.contents(atPath: descPath),
                      let d = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                      let configPath = d["configPath"] as? String,
                      let source = d["source"] as? String,
                      let password = d["password"] as? String else {
                    appLog.error("bad import descriptor: \(descPath, privacy: .public)")
                    return
                }

                let name = (d["name"] as? String) ?? "MyRepo"

                // prompts/124 A2: "subpaths": [...] mounts one r/w subdomain per
                // subpath (named "<name>-<subpath>") instead of the whole kTLD.
                if let subpaths = d["subpaths"] as? [String], !subpaths.isEmpty {
                    model.importConfigSubpaths(fromPath: configPath, source: source, password: password,
                                               displayName: name, subpaths: subpaths)
                    return
                }

                model.importConfig(fromPath: configPath, source: source, password: password,
                                   displayName: name,
                                   readOnly: (d["readOnly"] as? Bool) ?? false)
            }
        }

        // Scripting hook: disconnect/reconnect every domain (prompts/025-graceful-restart-path.md)
        // to pick up a rebuilt Provider.appex without triggering fileproviderd's
        // full-reconciliation fallback. NOTE: this only takes effect on a fresh
        // process launch — applyScriptingHooks runs once per process, in init(),
        // so if KopiaBrowser.app is already running, `open ... --args` may just
        // reactivate the existing instance without re-running this. Prefer the
        // "Reload Extension" button in the running app when it's already open.
        if args.contains("--reload-domains") {
            let model = DomainModel()

            Task { @MainActor in
                for config in DomainConfig.loadAll() {
                    model.reloadExtension(config)
                }
            }
        }

        // Scripting hook: register a domain against the already-connected
        // repository (config/cache/credentials untouched) without the UI —
        // the non-interactive counterpart to runbook.md §6's "re-add the
        // domain in the app" step after a reset, which previously had no
        // scripted equivalent.
        //   open KopiaBrowser.app --args --add-domain <displayName> <source> [--read-only]
        //       [--manifest <id>] [--subpath <path>]
        // --manifest pins the domain ("Restore from…", prompts/054) and implies
        // --read-only; it and --subpath let the 125 live check mount a pinned
        // or r/o subdomain beside a r/w one without UI scripting.
        if let i = args.firstIndex(of: "--add-domain"), i + 2 < args.count {
            let displayName = args[i + 1]
            let source = args[i + 2]
            func value(after flag: String) -> String? {
                guard let j = args.firstIndex(of: flag), j + 1 < args.count else { return nil }
                return args[j + 1]
            }
            let manifestID = value(after: "--manifest")
            let subpath = value(after: "--subpath")
            let readOnly = args.contains("--read-only") || manifestID != nil
            let model = DomainModel()

            Task { @MainActor in
                model.addDomain(displayName: displayName, source: source, readOnly: readOnly,
                                pinnedManifestID: manifestID, subpath: subpath)
            }
        }

        // Scripting hooks (prompts/151, tools/fp120-scenario.sh): run a
        // domain's "Audit Subtree" or "Snapshot Now" custom action on the
        // item at <path> inside a mount, which a shell can't do through
        // Finder. They go through the extension's own service
        // (PutBackXPC), so they work only in a fresh app process, like the
        // other hooks.
        //   open -n KopiaBrowser.app --args --audit-subtree <path>
        //   open -n KopiaBrowser.app --args --snapshot-now <path>
        if let i = args.firstIndex(of: "--audit-subtree"), i + 1 < args.count {
            ActionHook.run("audit-subtree", path: args[i + 1]) { item, domain in
                try PutBackXPC.auditSubtree(itemIdentifier: item, on: domain)
            }
        }
        if let i = args.firstIndex(of: "--snapshot-now"), i + 1 < args.count {
            ActionHook.run("snapshot-now", path: args[i + 1]) { _, domain in
                try PutBackXPC.snapshotNow(on: domain)
            }
        }
        // prompts/191: the upload banner's "Stop trying for now?" for the
        // domain holding <path> ("Try again now" is --snapshot-now).
        //   open -n KopiaBrowser.app --args --stop-uploads <path>
        if let i = args.firstIndex(of: "--stop-uploads"), i + 1 < args.count {
            ActionHook.run("stop-uploads", path: args[i + 1]) { _, domain in
                try PutBackXPC.stopUploads(on: domain)
                return "stopped"
            }
        }
        // prompts/179: the Evict custom action on <path> (a folder evicts
        // everything evictable under it), for the guest's evict-during-
        // download check.
        //   open -n KopiaBrowser.app --args --evict-hierarchy <path>
        if let i = args.firstIndex(of: "--evict-hierarchy"), i + 1 < args.count {
            ActionHook.run("evict-hierarchy", path: args[i + 1]) { item, domain in
                try PutBackXPC.evictHierarchy(itemIdentifier: item, on: domain)
            }
        }

        // Scripting hook (used by acceptance checks and tools/e2e.sh):
        // launch with --add-test-domain to connect the P0 test repository
        // and register a domain for it without UI interaction.
        if args.contains("--add-test-domain") {
            let model = DomainModel()

            Task { @MainActor in
                model.connect(storagePath: "/tmp/kopiabrowser-testrepo/repo",
                              password: "test-password")

                if !DomainConfig.loadAll().contains(where: { $0.displayName == "KopiaTest" }) {
                    model.addDomain(
                        displayName: "KopiaTest",
                        source: "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source",
                        readOnly: false)
                }
            }
        }
    }

    var body: some Scene {
        WindowGroup {
            ContentView()
        }
        .windowResizability(.contentSize)
        .commands {
            CommandGroup(after: .newItem) {
                Button("Pick Backing Repository…") {
                    NotificationCenter.default.post(name: .pickBackingRepository, object: nil)
                }
                Button("Put Back…") {
                    NotificationCenter.default.post(name: .putBack, object: nil)
                }
            }
        }
    }
}

/// The KopiaWriter launch agent (prompts/124, app/Writer). Every r/w mount
/// needs it: without it every Provider mounts read-only. The app registers it
/// on every launch (a no-op once enabled) and, when that changes its state,
/// reloads the domains so the Providers reconnect to it.
enum WriterAgent {
    static var service: SMAppService { SMAppService.agent(plistName: WriterXPC.plistName) }

    static func describe(_ s: SMAppService.Status) -> String {
        switch s {
        case .enabled: return "enabled"
        case .requiresApproval: return "requiresApproval"
        case .notRegistered: return "notRegistered"
        case .notFound: return "notFound"
        @unknown default: return "unknown(\(s.rawValue))"
        }
    }

    /// One line for the window: empty when all is well.
    static var userMessage: String {
        switch service.status {
        case .enabled: return ""
        case .requiresApproval:
            return "Writer off: all mounts are read-only. Allow “KopiaBrowser” in System Settings → General → Login Items & Extensions."
        default:
            return "Writer off: all mounts are read-only."
        }
    }

    /// The launchd plist this build ships.
    static var bundledPlist: Data? {
        try? Data(contentsOf: Bundle.main.bundleURL
            .appendingPathComponent("Contents/Library/LaunchAgents")
            .appendingPathComponent(WriterXPC.plistName))
    }

    /// The plist launchd was last given. launchd keeps the job definition
    /// from registration time, so an app update that changes the plist
    /// (e.g. ProcessType) only takes effect after unregister + register.
    private static let registeredPlistKey = "writerRegisteredPlist"

    /// reloadDomains false (the --writer-register hook) leaves running
    /// Providers alone: they find the writer by themselves within 30 s
    /// (prompts/135's background retry).
    static func ensureRegistered(reloadDomains: Bool = true) {
        let before = service.status
        let plist = bundledPlist
        let defaults = UserDefaults.standard
        if before == .enabled {
            if plist == nil || defaults.data(forKey: registeredPlistKey) == plist { return }
            // Stale definition: re-register. Unregistering stops the writer
            // (SIGTERM closes its sessions, flushing pending edits); the
            // Providers reconnect on their next call.
            appLog.info("writer: plist changed since registration; re-registering")
            unregister()
        }
        do {
            try service.register()
            defaults.set(plist, forKey: registeredPlistKey)
        } catch {
            appLog.error("writer: register failed (was \(describe(before), privacy: .public)): \(error.localizedDescription, privacy: .public)")
        }
        let after = service.status
        appLog.info("writer: \(describe(before), privacy: .public) → \(describe(after), privacy: .public)")

        // Providers already running chose in-process read-only at their
        // start; restart them so they connect to the writer now. (Without
        // the reload they move to it within 30 s, prompts/135.)
        if after == .enabled && reloadDomains {
            Task { @MainActor in
                let model = DomainModel()
                for config in DomainConfig.loadAll() where !config.readOnly {
                    model.reloadExtension(config)
                }
            }
        }
    }

    /// Signal each r/w domain's working set, without a reload (prompts/135).
    /// fileproviderd invalidates an idle Provider within seconds and its
    /// process exits, taking the Provider's own background writer retry with
    /// it; then nothing asks the Provider anything until the user does. The
    /// signal starts it: the working-set feed opens a session, which finds
    /// the writer, opens r/w, re-reports capabilities and lifts the
    /// .cannotSynchronize back-off on writes refused while r/o. A Provider
    /// still running with a forced-r/o session moves on its own retry tick.
    static func wakeReadWriteDomains() {
        guard service.status == .enabled else { return }
        for config in DomainConfig.loadAll() where !config.readOnly && config.pinnedManifestID == nil {
            let domain = NSFileProviderDomain(identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
                                              displayName: config.displayName)
            appLog.info("writer: signalling the working set of \(config.displayName, privacy: .public)")
            NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { error in
                if let error {
                    appLog.error("writer: signal \(config.displayName, privacy: .public): \(error.localizedDescription, privacy: .public)")
                }
            }
        }
    }

    /// After a domain's removal: close its session in the writer, then
    /// delete its state directory (prompts/156). A writer session outlives
    /// its Provider, so the removal's invalidate no longer closes it; this
    /// close flushes the domain's pending edits first. Runs off the main
    /// thread (the flush can take seconds); `completion` runs on the main
    /// queue afterwards.
    static func closeSessionThenRemoveState(for domainIDs: [String], except kept: Set<String>? = nil,
                                            completion: (() -> Void)? = nil) {
        let underTests = NSClassFromString("XCTestCase") != nil  // as Shared.isRunningTests
        let useWriter = !underTests && service.status == .enabled
        DispatchQueue.global(qos: .userInitiated).async {
            if useWriter {
                for id in domainIDs {
                    if let dir = Shared.stateDir(for: id) {
                        WriterClient.closeDomainSession(stateDir: dir.path)
                    }
                }
            }
            if let kept {
                Shared.removeAllStateDirs(except: kept)
            } else {
                for id in domainIDs { Shared.removeStateDir(for: id) }
            }
            if let completion { DispatchQueue.main.async(execute: completion) }
        }
    }

    static func unregister() {
        do {
            try service.unregister()
        } catch {
            appLog.error("writer: unregister failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    static func report() {
        let line = "status: \(describe(service.status))\n"
        appLog.info("writer \(line, privacy: .public)")
        #if DEBUG
        try? line.write(toFile: "/tmp/kopiabrowser-testrepo/writer-status.txt", atomically: true, encoding: .utf8)
        #endif
    }
}

/// The --audit-subtree / --snapshot-now scripting hooks (prompts/151):
/// resolve a path inside a mount to its item and domain, then run the
/// action in that domain's own extension process. The result line ("ok
/// <value>" or "error <message>") goes to the app log and, in Debug, to
/// /tmp/kopiabrowser-testrepo/<name>-result.txt for the scenario script.
enum ActionHook {
    /// target is a path inside a mount, or "<domain-id>:<item-id>" (store
    /// IDs; "root" for the domain root) when the path can't be resolved.
    static func run(_ name: String, path target: String,
                    _ action: @escaping (NSFileProviderItemIdentifier, NSFileProviderDomain) throws -> String) {
        func perform(_ item: NSFileProviderItemIdentifier, _ domainID: NSFileProviderDomainIdentifier) {
            let displayName = DomainConfig.find(id: domainID.rawValue)?.displayName ?? domainID.rawValue
            let domain = NSFileProviderDomain(identifier: domainID, displayName: displayName)
            DispatchQueue.global(qos: .utility).async {
                do {
                    finish(name, "ok \(try action(item, domain))")
                } catch {
                    finish(name, "error \(error.localizedDescription)")
                }
            }
        }

        if !target.hasPrefix("/"), let colon = target.firstIndex(of: ":") {
            let domainID = String(target[..<colon]), itemID = String(target[target.index(after: colon)...])
            perform(itemID == "root" ? .rootContainer : NSFileProviderItemIdentifier(itemID),
                    NSFileProviderDomainIdentifier(rawValue: domainID))
            return
        }

        NSFileProviderManager.getIdentifierForUserVisibleFile(at: URL(fileURLWithPath: target)) { item, domainID, error in
            guard let item, let domainID else {
                finish(name, "error \(target): \(error?.localizedDescription ?? "not in a File Provider domain")")
                return
            }
            perform(item, domainID)
        }
    }

    private static func finish(_ name: String, _ line: String) {
        appLog.info("\(name, privacy: .public): \(line, privacy: .public)")
        #if DEBUG
        try? (line + "\n").write(toFile: "/tmp/kopiabrowser-testrepo/\(name)-result.txt", atomically: true, encoding: .utf8)
        #endif
    }
}
