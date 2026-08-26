// Picker for prompts/054: a tree of the app's domains (sources) with their
// snapshot history nested underneath, replacing both the `.snapshots/<ts>/`
// virtual subtree and the old always-visible "Domains" management section.
// Each domain row is a real DomainConfig (KopiaBrowser/DomainModel.swift);
// its r/w toggle adds/removes an ordinary mutable-top domain for that source,
// and each snapshot row's r/o toggle adds/removes a domain pinned to that
// manifest ("Restore from…", DomainModel.addRestoreDomain). It is now the
// app's whole window content (ContentView), not a tab.

import KopiaExtension
import SwiftUI

struct SnapshotPickerView: View {
    @ObservedObject var model: DomainModel

    @State private var searchText = ""
    @State private var expanded: Set<String> = []

    /// Snapshot lists fetched lazily per domain (keyed by DomainConfig.id) via
    /// DomainModel.listSnapshots, cached so re-expanding doesn't re-fetch.
    @State private var snapshotsByDomain: [String: [ManifestOut]] = [:]
    @State private var loadErrorByDomain: [String: String] = [:]
    @State private var loadingDomainIDs: Set<String> = []

    /// Editable r/w mount name per domain, defaulted from the source's last
    /// path component; only overridden once the user edits it.
    @State private var mountNames: [String: String] = [:]

    private var sourceDomains: [DomainConfig] {
        model.domains.filter { $0.pinnedManifestID == nil }
    }

    var body: some View {
        VStack(spacing: 0) {
            searchField

            List {
                ForEach(filteredDomains) { domain in
                    domainRow(domain)
                    if isExpanded(domain.id) {
                        snapshotRows(for: domain)
                    }
                }
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Color.white)

            if sourceDomains.isEmpty {
                Text("No domains yet — Connect a repository, then add one from its config.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding()
            } else if filteredDomains.isEmpty {
                Text("No domains match “\(searchText)”")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding()
            }
        }
        .background(Color.white)
    }

    private var searchField: some View {
        HStack {
            Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
            TextField("Search domains", text: $searchText)
                .textFieldStyle(.plain)
            if !searchText.isEmpty {
                Button {
                    searchText = ""
                } label: {
                    Image(systemName: "xmark.circle.fill")
                }
                .buttonStyle(.plain)
                .foregroundStyle(.secondary)
            }
        }
        .padding(8)
        .background(.quaternary, in: RoundedRectangle(cornerRadius: 6))
        .padding([.horizontal, .top])
    }

    /// Domains auto-expand while a search is active; manual expand/collapse
    /// state is kept separately so it survives clearing the search.
    private func isExpanded(_ id: String) -> Bool {
        !searchText.isEmpty || expanded.contains(id)
    }

    private func toggleExpanded(_ domain: DomainConfig) {
        if expanded.contains(domain.id) {
            expanded.remove(domain.id)
        } else {
            expanded.insert(domain.id)
            loadSnapshotsIfNeeded(domain)
        }
    }

    private var filteredDomains: [DomainConfig] {
        guard !searchText.isEmpty else { return sourceDomains }
        let q = searchText.lowercased()

        return sourceDomains.filter {
            $0.displayName.lowercased().contains(q) || $0.source.lowercased().contains(q)
        }
    }

    private func loadSnapshotsIfNeeded(_ domain: DomainConfig) {
        guard snapshotsByDomain[domain.id] == nil, !loadingDomainIDs.contains(domain.id) else { return }

        loadingDomainIDs.insert(domain.id)
        loadErrorByDomain[domain.id] = nil

        Task { @MainActor in
            defer { loadingDomainIDs.remove(domain.id) }
            do {
                let manifests = try await model.listSnapshots(source: domain.source)
                snapshotsByDomain[domain.id] = manifests.sorted { $0.startTime > $1.startTime }
            } catch {
                loadErrorByDomain[domain.id] = error.localizedDescription
            }
        }
    }

    @ViewBuilder
    private func snapshotRows(for domain: DomainConfig) -> some View {
        if loadingDomainIDs.contains(domain.id) {
            HStack {
                ProgressView().controlSize(.small)
                Text("Loading snapshots…").font(.caption).foregroundStyle(.secondary)
            }
            .padding(.leading, 28)
        } else if let error = loadErrorByDomain[domain.id] {
            Text("Couldn't load snapshots: \(error)")
                .font(.caption).foregroundStyle(.secondary)
                .padding(.leading, 28)
        } else {
            let snapshots = snapshotsByDomain[domain.id] ?? []
            if snapshots.isEmpty {
                Text("No snapshots yet").font(.caption).foregroundStyle(.secondary).padding(.leading, 28)
            } else {
                ForEach(snapshots) { snapshot in
                    snapshotRow(snapshot, domain: domain)
                }
            }
        }
    }

    /// Hand-rolled disclosure chevron rather than `DisclosureGroup`'s built-in
    /// one: it needs a precise nudge to line up with the drive icon's centre,
    /// which isn't reachable through DisclosureGroup's public API.
    private func domainRow(_ domain: DomainConfig) -> some View {
        HStack {
            Button {
                toggleExpanded(domain)
            } label: {
                Image(systemName: "chevron.right")
                    .rotationEffect(.degrees(isExpanded(domain.id) ? 90 : 0))
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: 12)
                    .padding(.top, 3) // nudge down to align with the drive icon's centre
            }
            .buttonStyle(.plain)

            Image(systemName: "externaldrive.fill")
            VStack(alignment: .leading) {
                HStack(spacing: 4) {
                    Text(domain.displayName).bold()
                    Text("read/write")
                        .italic()
                        .font(.caption2)
                        .foregroundStyle(.secondary)
                }
                Text(domain.source).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            TextField("Mount name", text: mountNameBinding(domain))
                .textFieldStyle(.roundedBorder)
                .frame(width: 200)
            Toggle("Mount read-write", isOn: readWriteBinding(domain))
                .toggleStyle(.switch)
                .labelsHidden()
        }
        .padding(.vertical, 2)
    }

    private func snapshotRow(_ snapshot: ManifestOut, domain: DomainConfig) -> some View {
        HStack {
            Image(systemName: "clock")
            VStack(alignment: .leading) {
                Text(Self.dateFormatter.string(from: snapshot.startTime))
                Text(snapshot.id).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Toggle("Mount read-only", isOn: readOnlyBinding(snapshot, domain: domain))
                .toggleStyle(.switch)
                .labelsHidden()
        }
        .padding(.leading, 28)
        .padding(.vertical, 2)
    }

    /// True when a read-write (non-pinned) domain already exists for this
    /// source; toggling adds or removes it via DomainModel.
    private func readWriteBinding(_ domain: DomainConfig) -> Binding<Bool> {
        Binding(
            get: { model.domains.contains { $0.source == domain.source && !$0.readOnly && $0.pinnedManifestID == nil } },
            set: { isOn in
                if isOn {
                    model.addDomain(displayName: mountNameBinding(domain).wrappedValue, source: domain.source, readOnly: false)
                } else if let existing = model.domains.first(where: {
                    $0.source == domain.source && !$0.readOnly && $0.pinnedManifestID == nil
                }) {
                    model.removeDomain(existing)
                }
            })
    }

    /// True when a domain pinned to this exact manifest already exists;
    /// toggling adds or removes it via DomainModel.addRestoreDomain.
    private func readOnlyBinding(_ snapshot: ManifestOut, domain: DomainConfig) -> Binding<Bool> {
        Binding(
            get: { model.domains.contains { $0.pinnedManifestID == snapshot.id } },
            set: { isOn in
                if isOn {
                    let name = "\(domain.displayName) @ \(Self.dateFormatter.string(from: snapshot.startTime))"
                    model.addRestoreDomain(displayName: name, source: domain.source, manifestID: snapshot.id)
                } else if let existing = model.domains.first(where: { $0.pinnedManifestID == snapshot.id }) {
                    model.removeDomain(existing)
                }
            })
    }

    private func mountNameBinding(_ domain: DomainConfig) -> Binding<String> {
        Binding(
            get: { mountNames[domain.id] ?? Self.defaultMountName(for: domain) },
            set: { mountNames[domain.id] = $0 })
    }

    /// The source's last path component, e.g. a source
    /// `user@host:/Users/rjkroege/Documents` defaults to "Documents".
    private static func defaultMountName(for domain: DomainConfig) -> String {
        let path = domain.source.split(separator: ":", maxSplits: 1).last.map(String.init) ?? domain.source
        return (path as NSString).lastPathComponent
    }

    private static let dateFormatter: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .medium
        f.timeStyle = .short
        return f
    }()
}

#Preview {
    SnapshotPickerView(model: DomainModel())
        .frame(width: 560, height: 420)
}
