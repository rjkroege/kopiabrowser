import KopiaExtension
import SwiftUI

struct ContentView: View {
    @StateObject private var model = DomainModel()
    @StateObject private var switchCheck = UnmountController()

    @State private var showConnectSheet = false
    @State private var showPutBackSheet = false
    @State private var confirmStopSync = false

    // connect-token form (any backend; token carries storage + password)
    @State private var tokenText = ""

    var body: some View {
        VStack(spacing: 0) {
            if let progress = model.connectProgress {
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text(progress.stage).font(.callout)
                    Spacer()
                    Button("Cancel") { model.cancelConnect() }
                }
                .padding(.horizontal)
                .padding(.vertical, 8)
                Divider()
            }

            SnapshotPickerView(model: model)

            if !WriterAgent.userMessage.isEmpty {
                Divider()
                Text(WriterAgent.userMessage)
                    .font(.callout)
                    .foregroundStyle(.orange)
                    .padding(8)
            }

            if !model.statusMessage.isEmpty {
                Divider()
                Text(model.statusMessage)
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .textSelection(.enabled)
                    .padding(8)
            }
        }
        .frame(minWidth: 560, maxWidth: .infinity,
               minHeight: 420, maxHeight: Self.maxWindowHeight())
        .navigationTitle("KopiaBrowser")
        .toolbar {
            ToolbarItem {
                Menu {
                    Toggle("Sync repository via iCloud Keychain", isOn: Binding(
                        get: { model.syncCredentialsViaICloud },
                        set: { on in
                            if on { model.setCredentialSync(true) } else { confirmStopSync = true }
                        }))
                    Text("The repository connection (storage credentials and password) syncs to your other Macs through iCloud Keychain, if it is enabled.")
                } label: {
                    Label("Password", systemImage: "key")
                }
            }
            ToolbarItem {
                Button {
                    showConnectSheet = true
                } label: {
                    Label("Connect…", systemImage: "externaldrive.badge.icloud")
                }
            }
        }
        .alert("Stop syncing the repository?",
               isPresented: $confirmStopSync) {
            Button("Stop Syncing", role: .destructive) { model.setCredentialSync(false) }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("The synced copy is removed from iCloud Keychain, so your other Macs lose it too. This Mac keeps a local copy. Other Macs will need the connection token again.")
        }
        .sheet(isPresented: $showConnectSheet) { connectSheet }
        .sheet(isPresented: $showPutBackSheet) { PutBackView(model: model) }
        .onAppear {
            // Read the Keychain at start (prompts/095): a repository iCloud Keychain
            // delivered is announced once; with none, offer the connect dialog.
            model.refreshRepositoryState()
            model.announceKeychainRepositoryIfNew()
            if !model.hasRepository { showConnectSheet = true }
        }
        .onReceive(NotificationCenter.default.publisher(for: .pickBackingRepository)) { _ in
            showConnectSheet = true
        }
        .onReceive(NotificationCenter.default.publisher(for: .putBack)) { _ in
            showPutBackSheet = true
        }
        .alert("Switch repository?",
               isPresented: Binding(get: { model.pendingSwitch != nil },
                                    set: { if !$0 { model.cancelSwitch() } }),
               presenting: model.pendingSwitch) { pending in
            Button("Loss Check and Switch") {
                model.pendingSwitch = nil
                switchCheck.check(.repositorySwitch(pending.existing),
                                  proceed: { model.performSwitch(pending) },
                                  cancelled: { model.switchCancelled() })
            }
            Button("Force Switch", role: .destructive) { model.performSwitch(pending) }
            Button("Cancel", role: .cancel) { model.cancelSwitch() }
        } message: { pending in
            Text("KopiaBrowser hosts one kopia repository at a time. Adding “\(pending.newRepoName)” will replace the current repository, so the \(pending.existing.count) existing domain\(pending.existing.count == 1 ? "" : "s") will be snapshotted (any pending edits saved) and then removed before switching. Force Switch skips the check for files with several hard links, whose extra names would be lost.")
        }
        .sheet(isPresented: Binding(
            get: { switchCheck.showsCheckSheet },
            set: { if !$0, switchCheck.showsCheckSheet { switchCheck.cancel() } })
        ) {
            UnmountCheckSheet(controller: switchCheck)
        }
    }

    /// Repository connection, as a standard macOS dialog (title + message +
    /// one field + a Cancel/default button pair) rather than a tab
    /// (prompts/054 UI iteration): token paste is the recommended, most
    /// self-contained path (runbook §8) — config-file import and
    /// new-filesystem-repo connect are still on `DomainModel` but not exposed
    /// here. This only attaches the repository; it does not add a domain —
    /// the picker lists sources inside it and mounts domains per-row.
    private var connectSheet: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Pick Backing Repository")
                .font(.headline)
            Text("Run `kopia repository status -st` to get the token, then paste it below. The token includes the repository password — it is not logged or saved by this app; the storage config and password are stored together in your Keychain (and synced through iCloud Keychain if enabled). If you already connected on another Mac, use “Reconnect from iCloud Keychain” instead.")
                .font(.callout)
                .foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
            SecureField("Connection token", text: $tokenText)
                .textFieldStyle(.roundedBorder)
            HStack {
                Button("Reconnect from iCloud Keychain") {
                    if model.reconnectFromKeychain() { showConnectSheet = false }
                }
                Spacer()
                Button("Cancel") {
                    tokenText = ""
                    showConnectSheet = false
                }
                .keyboardShortcut(.cancelAction)
                Button("Set Backing Repository") {
                    model.requestImportTokenRepoOnly(tokenText)
                    tokenText = "" // drop the secret from memory once consumed
                    showConnectSheet = false
                }
                .keyboardShortcut(.defaultAction)
                .disabled(tokenText.isEmpty)
            }
        }
        .padding(20)
        .frame(width: 440)
    }

    /// Largest the window should open/grow to: 80% of the screen's usable
    /// height, so everything fits without scrolling on typical displays while
    /// never overflowing the screen.
    private static func maxWindowHeight() -> CGFloat {
        (NSScreen.main?.visibleFrame.height ?? 900) * 0.8
    }
}
