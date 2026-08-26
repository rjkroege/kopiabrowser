import KopiaExtension
import SwiftUI

struct ContentView: View {
    @StateObject private var model = DomainModel()

    @State private var showConnectSheet = false

    // import-from-token form (any backend; token carries storage + password)
    @State private var tokenText = ""
    @State private var tokenSource = ""
    @State private var tokenName = "MyRepo"
    @State private var tokenReadOnly = false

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

            SnapshotPickerView()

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
                Button {
                    showConnectSheet = true
                } label: {
                    Label("Connect…", systemImage: "externaldrive.badge.icloud")
                }
            }
        }
        .sheet(isPresented: $showConnectSheet) { connectSheet }
        .onAppear {
            if !model.hasRepository { showConnectSheet = true }
        }
        .onReceive(NotificationCenter.default.publisher(for: .pickBackingRepository)) { _ in
            showConnectSheet = true
        }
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

    /// Repository connection, in a dialog rather than a tab (prompts/054 UI
    /// iteration): token paste is the recommended, most self-contained path
    /// (runbook §8) — config-file import and new-filesystem-repo connect are
    /// still on `DomainModel` but not exposed here for now.
    private var connectSheet: some View {
        Form {
            Text("Pick Backing Repository")
                .font(.title2).bold()
            Section("Paste a kopia connection token (any backend, incl. Storj)") {
                Text("Run `kopia repository status -st` to get the token, then paste it below. The token includes the repository password — it is not logged or saved by this app; only the derived storage config and password are stored.")
                    .font(.caption).foregroundStyle(.secondary)
                SecureField("Connection token", text: $tokenText)
                TextField("Snapshot source (user@host:/path)", text: $tokenSource)
                TextField("Display name", text: $tokenName)
                Toggle("Read-only", isOn: $tokenReadOnly)
                HStack {
                    Spacer()
                    Button("Cancel") { showConnectSheet = false }
                    Button("Import token & Add Domain") {
                        model.requestImportToken(tokenText, source: tokenSource,
                                                 displayName: tokenName, readOnly: tokenReadOnly)
                        tokenText = "" // drop the secret from memory once consumed
                        showConnectSheet = false
                    }
                    .disabled(tokenText.isEmpty || tokenSource.isEmpty)
                    .keyboardShortcut(.defaultAction)
                }
            }
        }
        .formStyle(.grouped)
        .padding()
        .frame(width: 440)
    }

    /// Largest the window should open/grow to: 80% of the screen's usable
    /// height, so everything fits without scrolling on typical displays while
    /// never overflowing the screen.
    private static func maxWindowHeight() -> CGFloat {
        (NSScreen.main?.visibleFrame.height ?? 900) * 0.8
    }
}
