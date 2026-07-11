import KopiaExtension
import SwiftUI

@main
struct KopiaBrowserApp: App {
    @StateObject private var model = DomainModel()

    init() {
        // Scripting hook (used by acceptance checks and tools/e2e.sh):
        // launch with --add-test-domain to register a domain for the P0
        // test repository without UI interaction.
        if CommandLine.arguments.contains("--add-test-domain") {
            let model = DomainModel()

            Task { @MainActor in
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
