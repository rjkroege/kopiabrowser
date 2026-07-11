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

    var body: some View {
        Form {
            Section("Repository (filesystem)") {
                TextField("Repository path", text: $storagePath)
                SecureField("Password", text: $password)
                HStack {
                    Button("Connect") {
                        model.connect(storagePath: storagePath, password: password)
                    }
                    .disabled(storagePath.isEmpty || password.isEmpty)

                    Text("Storj arrives in a later stage (design.md P8)")
                        .font(.caption)
                        .foregroundStyle(.secondary)
                }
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
        .frame(minWidth: 560, minHeight: 480)
        .navigationTitle("KopiaBrowser")
    }
}
