import FileProvider
import KopiaExtension
import SwiftUI

@main
struct KopiaBrowserApp: App {
    @StateObject private var model = DomainModel()

    init() {
        // Scripting hook: remove every registered domain and forget its
        // config — used by acceptance/e2e to start from a clean slate.
        if CommandLine.arguments.contains("--reset-domains") {
            NSFileProviderManager.getDomainsWithCompletionHandler { domains, _ in
                for domain in domains {
                    NSFileProviderManager.remove(domain) { _ in }
                }
                DomainConfig.saveAll([])
            }
        }

        // Scripting hook: trigger the "Refresh" path (working-set signal →
        // extension polls) for every domain, without clicking the UI.
        if CommandLine.arguments.contains("--poll-now") {
            let model = DomainModel()
            Task { @MainActor in
                for config in DomainConfig.loadAll() {
                    model.refresh(config)
                }
            }
        }

        // Scripting hook: import an existing kopia config from a JSON
        // descriptor {configPath, source, password, name, readOnly}, so a
        // repo built via the CLI (any backend) can be wired non-interactively.
        //   open KopiaBrowser.app --args --import-descriptor /path/to/desc.json
        if let i = CommandLine.arguments.firstIndex(of: "--import-descriptor"),
           i + 1 < CommandLine.arguments.count {
            let descPath = CommandLine.arguments[i + 1]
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

                model.importConfig(fromPath: configPath, source: source, password: password,
                                   displayName: (d["name"] as? String) ?? "MyRepo",
                                   readOnly: (d["readOnly"] as? Bool) ?? false)
            }
        }

        // Scripting hook (used by acceptance checks and tools/e2e.sh):
        // launch with --add-test-domain to connect the P0 test repository
        // and register a domain for it without UI interaction.
        if CommandLine.arguments.contains("--add-test-domain") {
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
    }
}
