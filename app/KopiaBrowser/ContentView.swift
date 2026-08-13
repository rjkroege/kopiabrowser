import KopiaExtension
import SwiftUI

struct ContentView: View {
    @StateObject private var model = DomainModel()

    /// The four ways to attach/extend a repository, presented as tabs
    /// (followup P3). Token is the default — it is the recommended, most
    /// self-contained path (runbook §8).
    private enum ConnectTab: Hashable { case token, config, filesystem, addDomain }
    @State private var selectedTab: ConnectTab = .token

    // connect form (new filesystem repo)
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

    init() {
        // Default tab on open: if a repository is already attached, land on
        // "Add domain" (the next thing the user wants); otherwise land on
        // "Token", the recommended way to attach one. Mirrors
        // DomainModel.hasRepository without needing the model at init time.
        let hasRepo = (Shared.kopiaConfigPath.map {
            FileManager.default.fileExists(atPath: $0.path)
        }) ?? false
        _selectedTab = State(initialValue: hasRepo ? .addDomain : .token)
    }

    var body: some View {
        VStack(spacing: 0) {
            TabView(selection: $selectedTab) {
                tokenTab
                    .tabItem { Label("Token", systemImage: "key.fill") }
                    .tag(ConnectTab.token)
                configTab
                    .tabItem { Label("Config file", systemImage: "doc.text") }
                    .tag(ConnectTab.config)
                filesystemTab
                    .tabItem { Label("New repo", systemImage: "internaldrive") }
                    .tag(ConnectTab.filesystem)
                addDomainTab
                    .tabItem { Label("Add domain", systemImage: "plus.rectangle.on.folder") }
                    .tag(ConnectTab.addDomain)
            }
            .padding()
            .frame(height: 340)

            // Stretchy space below the connect/token section: keeps the domains
            // list pinned to the bottom of the window and grows when the window
            // is taller than the content needs.
            Spacer(minLength: 16)

            if let progress = model.connectProgress {
                Divider()
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text(progress.stage).font(.callout)
                    Spacer()
                    Button("Cancel") { model.cancelConnect() }
                }
                .padding(.horizontal)
                .padding(.vertical, 8)
            }

            Divider()
            domainsAndStatus
        }
        .frame(minWidth: 560, maxWidth: .infinity,
               minHeight: 420, maxHeight: Self.maxWindowHeight())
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

    // MARK: attach-method tabs

    private var tokenTab: some View {
        Form {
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
        }
        .formStyle(.grouped)
    }

    private var configTab: some View {
        Form {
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
        }
        .formStyle(.grouped)
    }

    private var filesystemTab: some View {
        Form {
            Section("Create a new filesystem repository") {
                TextField("Repository path", text: $storagePath)
                SecureField("Password", text: $password)
                Button("Connect") {
                    model.connect(storagePath: storagePath, password: password)
                }
                .disabled(storagePath.isEmpty || password.isEmpty)
                Text("Creates and connects a local filesystem-backed repo. Add a domain (next tab) to mount a source from it.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
    }

    private var addDomainTab: some View {
        Form {
            Section("Add a domain to the attached repository") {
                if !model.hasRepository {
                    Text("Attach a repository first (Token, Config file, or New repo tab). A domain names a source inside the connected repo.")
                        .font(.caption).foregroundStyle(.secondary)
                }
                TextField("Display name", text: $displayName)
                TextField("Snapshot source (user@host:/path)", text: $source)
                Toggle("Read-only", isOn: $readOnly)
                Button("Add Domain") {
                    model.addDomain(displayName: displayName, source: source, readOnly: readOnly)
                }
                .disabled(displayName.isEmpty || source.isEmpty || !model.hasRepository)
            }
        }
        .formStyle(.grouped)
    }

    // MARK: always-visible domains list + status (pinned to the bottom)

    /// Largest the window should open/grow to: 80% of the screen's usable
    /// height, so everything fits without scrolling on typical displays while
    /// never overflowing the screen.
    private static func maxWindowHeight() -> CGFloat {
        (NSScreen.main?.visibleFrame.height ?? 900) * 0.8
    }

    private var domainsAndStatus: some View {
        GroupBox {
            VStack(alignment: .leading, spacing: 0) {
                if model.domains.isEmpty {
                    HStack {
                        Text("No domains").foregroundStyle(.secondary)
                        Spacer()
                    }
                    .padding(.vertical, 4)
                } else {
                    // Hugs content for a few domains; scrolls only when the list
                    // would otherwise push the window past its height cap.
                    ScrollView {
                        VStack(spacing: 0) {
                            ForEach(model.domains) { config in
                                domainRow(config)
                                if config.id != model.domains.last?.id {
                                    Divider()
                                }
                            }
                        }
                    }
                    .frame(maxHeight: 300)
                }

                if !model.statusMessage.isEmpty {
                    Divider().padding(.vertical, 6)
                    Text(model.statusMessage)
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .textSelection(.enabled)
                }
            }
            .frame(maxWidth: .infinity, alignment: .leading)
        } label: {
            Text("Domains").font(.headline)
        }
        .padding([.horizontal, .bottom])
        .padding(.top, 6)
    }

    private func domainRow(_ config: DomainConfig) -> some View {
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

            Button("Reload Extension") { model.reloadExtension(config) }
                .help("After rebuilding Provider.appex: disconnect/reconnect to pick up the new binary without triggering a full fileproviderd reconciliation (prompts/025-graceful-restart-path.md)")

            Button("Snapshot now") {}
                .disabled(true)
                .help("Snapshots are automatic (debounced). Force one from Finder: right-click the domain → Snapshot Now.")

            Button(role: .destructive) {
                model.removeDomain(config)
            } label: {
                Text("Remove")
            }
        }
        .padding(.vertical, 4)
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
