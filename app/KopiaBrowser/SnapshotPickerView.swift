// UI prototype for prompts/054: browsing snapshot history via an explicit
// picker (tree of domains -> snapshots-by-date) instead of the `.snapshots/`
// virtual subtree. This view is deliberately standalone and fed by fixture
// data — task 3 of 054 wires the snapshot list to a real `snapshot.list` FFI
// call, and the mount toggles to a real addDomain/"Restore from…" call, once
// the shape below is settled. It is now the app's whole window content
// (ContentView), not a tab.

import SwiftUI

struct SnapshotPickerView: View {
    struct PickerDomain: Identifiable {
        let id: String
        let displayName: String
        let source: String
        let snapshots: [PickerSnapshot]
    }

    struct PickerSnapshot: Identifiable {
        let id: String // manifest ID
        let startTime: Date
        let description: String
    }

    @State private var searchText = ""
    @State private var expanded: Set<String> = []
    private let domains: [PickerDomain] = SnapshotPickerView.sampleDomains

    /// Placeholder mount state (prototype only — no real FFI call yet, see
    /// header comment). Keyed by domain id (r/w) or snapshot id (r/o).
    @State private var mountedReadWrite: Set<String> = []
    @State private var mountedReadOnly: Set<String> = []

    /// Editable r/w mount name per domain, defaulted from the source's last
    /// path component; only overridden once the user edits it.
    @State private var mountNames: [String: String] = [:]

    var body: some View {
        VStack(spacing: 0) {
            searchField

            List {
                ForEach(filteredDomains) { domain in
                    domainRow(domain)
                    if isExpanded(domain.id) {
                        ForEach(domain.snapshots) { snapshot in
                            snapshotRow(snapshot)
                        }
                    }
                }
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Color.white)

            if filteredDomains.isEmpty {
                Text("No domains or snapshots match “\(searchText)”")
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
            TextField("Search domains or snapshots", text: $searchText)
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

    /// Domains auto-expand while a search is active so matching snapshots are
    /// visible without a manual click; manual expand/collapse state is kept
    /// separately so it survives clearing the search.
    private func isExpanded(_ id: String) -> Bool {
        !searchText.isEmpty || expanded.contains(id)
    }

    private func toggleExpanded(_ id: String) {
        if expanded.contains(id) { expanded.remove(id) } else { expanded.insert(id) }
    }

    private var filteredDomains: [PickerDomain] {
        guard !searchText.isEmpty else { return domains }
        let q = searchText.lowercased()

        return domains.compactMap { domain in
            if domain.displayName.lowercased().contains(q) || domain.source.lowercased().contains(q) {
                return domain
            }
            let matches = domain.snapshots.filter {
                $0.description.lowercased().contains(q)
                    || Self.dateFormatter.string(from: $0.startTime).lowercased().contains(q)
            }
            guard !matches.isEmpty else { return nil }
            return PickerDomain(id: domain.id, displayName: domain.displayName,
                                source: domain.source, snapshots: matches)
        }
    }

    /// Hand-rolled disclosure chevron rather than `DisclosureGroup`'s built-in
    /// one: it needs a precise nudge to line up with the drive icon's centre,
    /// which isn't reachable through DisclosureGroup's public API.
    private func domainRow(_ domain: PickerDomain) -> some View {
        HStack {
            Button {
                toggleExpanded(domain.id)
            } label: {
                Image(systemName: "chevron.right")
                    .rotationEffect(.degrees(isExpanded(domain.id) ? 90 : 0))
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: 12)
                    .padding(.top, 3) // nudge down to align with the drive icon's centre
            }
            .buttonStyle(.plain)

            Image(systemName: "externaldrive.badge.icloud")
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
            Toggle("Mount read-write", isOn: mountedBinding($mountedReadWrite, id: domain.id))
                .toggleStyle(.switch)
                .labelsHidden()
        }
        .padding(.vertical, 2)
    }

    private func snapshotRow(_ snapshot: PickerSnapshot) -> some View {
        HStack {
            Image(systemName: "clock")
            VStack(alignment: .leading) {
                Text(Self.dateFormatter.string(from: snapshot.startTime))
                Text(snapshot.description).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            Toggle("Mount read-only", isOn: mountedBinding($mountedReadOnly, id: snapshot.id))
                .toggleStyle(.switch)
                .labelsHidden()
        }
        .padding(.leading, 28)
        .padding(.vertical, 2)
    }

    private func mountedBinding(_ set: Binding<Set<String>>, id: String) -> Binding<Bool> {
        Binding(
            get: { set.wrappedValue.contains(id) },
            set: { isOn in
                if isOn { set.wrappedValue.insert(id) } else { set.wrappedValue.remove(id) }
            })
    }

    private func mountNameBinding(_ domain: PickerDomain) -> Binding<String> {
        Binding(
            get: { mountNames[domain.id] ?? Self.defaultMountName(for: domain) },
            set: { mountNames[domain.id] = $0 })
    }

    /// The source's last path component, e.g. a source
    /// `user@host:/Users/rjkroege/Documents` defaults to "Documents".
    private static func defaultMountName(for domain: PickerDomain) -> String {
        let path = domain.source.split(separator: ":", maxSplits: 1).last.map(String.init) ?? domain.source
        return (path as NSString).lastPathComponent
    }

    private static let dateFormatter: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .medium
        f.timeStyle = .short
        return f
    }()

    private static var sampleDomains: [PickerDomain] {
        let cal = Calendar.current
        func daysAgo(_ n: Int) -> Date { cal.date(byAdding: .day, value: -n, to: Date())! }

        return [
            PickerDomain(id: "d1", displayName: "Documents",
                        source: "rjkroege@liqui:/Users/rjkroege/Documents",
                        snapshots: [
                            PickerSnapshot(id: "m1", startTime: daysAgo(0), description: "auto"),
                            PickerSnapshot(id: "m2", startTime: daysAgo(1), description: "auto"),
                            PickerSnapshot(id: "m3", startTime: daysAgo(7), description: "auto"),
                        ]),
            PickerDomain(id: "d2", displayName: "Photos",
                        source: "rjkroege@liqui:/Users/rjkroege/Pictures",
                        snapshots: [
                            PickerSnapshot(id: "m4", startTime: daysAgo(0), description: "auto"),
                            PickerSnapshot(id: "m5", startTime: daysAgo(30), description: "auto"),
                        ]),
        ]
    }
}

#Preview {
    SnapshotPickerView()
        .frame(width: 560, height: 420)
}
