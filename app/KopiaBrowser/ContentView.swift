import KopiaExtension
import SwiftUI

struct ContentView: View {
    @StateObject private var model = DomainModel()

    // connect form
    @State private var storagePath = "/tmp/kopiabrowser-testrepo/repo"
    @State private var password = ""

    // add-domain form
    @State private var displayName = "Kopia"
    @State private var source = "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source"
    @State private var readOnly = false

    // import-existing-config form (any backend, incl. Storj)
    @State private var importConfigPath = ""
    @State private var importSource = ""
    @State private var importName = "MyRepo"
    @State private var importPassword = ""
    @State private var importReadOnly = false

    // import-from-token form (any backend; token carries storage + password)
    @State private var tokenText = ""
    @State private var tokenSource = ""
    @State private var tokenName = "MyRepo"
    @State private var tokenReadOnly = false

    var body: some View {
        Form {
            Section("Repository (filesystem, create new)") {
                TextField("Repository path", text: $storagePath)
                SecureField("Password", text: $password)
                Button("Connect") {
                    model.connect(storagePath: storagePath, password: password)
                }
                .disabled(storagePath.isEmpty || password.isEmpty)
            }

            Section("Use an existing kopia config (any backend, incl. Storj)") {
                HStack {
                    TextField("Path to kopia config file", text: $importConfigPath)
                    Button("Choose…") { chooseConfigFile() }
                }
                TextField("Snapshot source (user@host:/path)", text: $importSource)
                TextField("Display name", text: $importName)
                SecureField("Repository password", text: $importPassword)
                Toggle("Read-only", isOn: $importReadOnly)
                Button("Import & Add Domain") {
                    model.requestImportConfig(fromPath: importConfigPath, source: importSource,
                                              password: importPassword, displayName: importName,
                                              readOnly: importReadOnly)
                }
                .disabled(importConfigPath.isEmpty || importSource.isEmpty || importPassword.isEmpty)
                Text("Point this at the config your `kopia repository connect` created. The tool copies it into its container and redirects the cache there.")
                    .font(.caption).foregroundStyle(.secondary)
            }

            Section("Paste a kopia connection token (any backend, incl. Storj)") {
                Text("Run `kopia repository status -st` to get the token, then paste it below. The token includes the repository password — it is not logged or saved by this app; only the derived storage config and password are stored.")
                    .font(.caption).foregroundStyle(.secondary)
                SecureField("Connection token", text: $tokenText)
                TextField("Snapshot source (user@host:/path)", text: $tokenSource)
                TextField("Display name", text: $tokenName)
                Toggle("Read-only", isOn: $tokenReadOnly)
                Button("Import token & Add Domain") {
                    model.requestImportToken(tokenText, source: tokenSource,
                                             displayName: tokenName, readOnly: tokenReadOnly)
                    tokenText = "" // drop the secret from memory once consumed
                }
                .disabled(tokenText.isEmpty || tokenSource.isEmpty)
            }

            Section("Add domain") {
                TextField("Display name", text: $displayName)
                TextField("Snapshot source (user@host:/path)", text: $source)
                Toggle("Read-only", isOn: $readOnly)
                Button("Add Domain") {
                    model.addDomain(displayName: displayName, source: source, readOnly: readOnly)
                }
                .disabled(displayName.isEmpty || source.isEmpty)
            }

            Section("Domains") {
                if model.domains.isEmpty {
                    Text("No domains").foregroundStyle(.secondary)
                }

                ForEach(model.domains) { config in
                    HStack {
                        VStack(alignment: .leading) {
                            Text(config.displayName).bold()
                            Text(config.source).font(.caption).foregroundStyle(.secondary)
                        }

                        if config.readOnly {
                            Text("read-only")
                                .font(.caption2)
                                .padding(.horizontal, 4)
                                .background(.quaternary, in: Capsule())
                        }

                        Spacer()

                        Button("Refresh") { model.refresh(config) }
                            .help("Fetch now — full repo.poll lands in P6")

                        Button("Snapshot now") {}
                            .disabled(true)
                            .help("Snapshots are automatic (debounced). Force one from Finder: right-click the domain → Snapshot Now.")

                        Button(role: .destructive) {
                            model.removeDomain(config)
                        } label: {
                            Text("Remove")
                        }
                    }
                }
            }

            if !model.statusMessage.isEmpty {
                Text(model.statusMessage)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
            }
        }
        .formStyle(.grouped)
        .frame(minWidth: 560, minHeight: 520)
        .navigationTitle("KopiaBrowser")
        .alert("Switch repository?",
               isPresented: Binding(get: { model.pendingSwitch != nil },
                                    set: { if !$0 { model.cancelSwitch() } }),
               presenting: model.pendingSwitch) { pending in
            Button("Snapshot & Switch", role: .destructive) { model.confirmSwitch() }
            Button("Cancel", role: .cancel) { model.cancelSwitch() }
        } message: { pending in
            Text("KopiaBrowser hosts one kopia repository at a time. Adding “\(pending.newRepoName)” will replace the current repository, so the \(pending.existing.count) existing domain\(pending.existing.count == 1 ? "" : "s") will be snapshotted (any pending edits saved) and then removed before switching.")
        }
    }

    private func chooseConfigFile() {
        let panel = NSOpenPanel()
        panel.canChooseFiles = true
        panel.canChooseDirectories = false
        panel.allowsMultipleSelection = false
        panel.message = "Select the kopia config file created by `kopia repository connect`"

        if panel.runModal() == .OK, let url = panel.url {
            importConfigPath = url.path
        }
    }
}
