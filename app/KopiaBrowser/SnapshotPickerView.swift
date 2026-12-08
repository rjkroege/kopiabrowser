// Picker for prompts/054: a tree of every source in the connected
// repository — discovered live via DomainModel.listSources, not just ones
// already mounted — with their snapshot history nested underneath. Replaces
// both the `.snapshots/<ts>/` virtual subtree and the old always-visible
// "Domains" management section. A source's r/w toggle adds/removes an
// ordinary mutable-top domain for it; each snapshot row's r/o toggle
// adds/removes a domain pinned to that manifest ("Restore from…",
// DomainModel.addRestoreDomain). It is now the app's whole window content
// (ContentView), not a tab.

import AppKit
import FileProvider
import KopiaExtension
import SwiftUI

struct SnapshotPickerView: View {
    @ObservedObject var model: DomainModel

    /// One row: a source, discovered from the repository or from an
    /// existing domain (or both — `config` is set whenever a non-pinned
    /// domain already exists for it).
    struct PickerSource: Identifiable {
        let source: String
        var config: DomainConfig?
        /// True when the source's latest (or currently-displayed) snapshot's
        /// root is a single file, not a directory (prompts/061) — such a
        /// source can never be mounted (060's ReadDir finding), so the
        /// picker offers a distinct icon and a direct "Put Back…" instead of
        /// the usual mount toggles.
        var isFile: Bool = false
        /// prompts/091: non-nil identifies this row as one subpath-scoped
        /// domain of `source`, shown as its own distinguishable row rather
        /// than collapsed into the full-source browsing row below (which
        /// always has subpath == nil) — a source can have any number of
        /// disjoint subpath domains alongside, or instead of, a full-source
        /// one.
        var subpath: String?
        /// prompts/125: true for a domain shown as its own row under its
        /// source: a subpath domain, a live read-only full-source one
        /// (which may sit beside the source's r/w domain and must not take
        /// over the source row), or (prompts/184) a pinned snapshot.
        var attached: Bool = false

        /// prompts/184: the manifest an attached row's domain is pinned to.
        var pinnedManifestID: String? { config?.pinnedManifestID }

        /// source alone is no longer unique once a source can have several
        /// subpath domains — distinguish each row by its subpath too, and by
        /// read-only (prompts/125: a r/o and a r/w subdomain of one path coexist),
        /// and by pinned manifest (prompts/184).
        var id: String {
            guard attached else { return source }
            let ro = config?.readOnly == true ? "\u{0}ro" : ""
            let pin = pinnedManifestID.map { "\u{0}pin:\($0)" } ?? ""
            return "\(source)\u{0}\(subpath ?? "")\(ro)\(pin)"
        }

        var displayName: String {
            config?.displayName ?? SnapshotPickerView.defaultMountName(for: source)
        }
    }

    @State private var searchText = ""
    @State private var expanded: Set<String> = []

    /// The row the "Mount subpath…" button was clicked on (prompts/091);
    /// non-nil presents SubpathPickerView as a sheet scoped to that source.
    @State private var subpathPickerRow: PickerSource?

    /// Asks, optionally checks for files that would be lost, then unmounts
    /// (prompts/092, prompts/116).
    @StateObject private var unmount = UnmountController()

    /// All sources found in the connected repository, fetched once via
    /// DomainModel.listSources — the discovery half of the picker (rows for
    /// sources with no domain yet, not only already-mounted ones).
    @State private var repoSources: [SourceOut] = []
    @State private var sourcesLoadError: String?
    @State private var loadingSources = false

    /// prompts/075: true only while `repoSources` comes from a listing that
    /// succeeded. Nothing is marked unavailable otherwise.
    @State private var sourcesListed = false
    /// Manifest IDs of the sources that have pinned domains, from
    /// `snapshot.list` calls that succeeded (BackingCheck).
    @State private var pinnedSnapshotIDs: [String: Set<String>] = [:]

    /// Snapshot lists fetched lazily per source via DomainModel.listSnapshots,
    /// cached so re-expanding doesn't re-fetch.
    @State private var snapshotsBySource: [String: [ManifestOut]] = [:]
    @State private var loadErrorBySource: [String: String] = [:]
    @State private var loadingSourceIDs: Set<String> = []

    /// Editable r/w mount name per source; only overridden once the user edits it.
    @State private var mountNames: [String: String] = [:]

    /// prompts/061's "Put Back…" flow (file-rooted source, no live mount to
    /// browse to) — live while a download to an ordinary filesystem
    /// destination is in flight; nil for the (near-instant) cheap graft path.
    @State private var putBackProgress: Progress?
    /// Last Put Back outcome (success or failure), shown until dismissed or
    /// replaced by the next attempt.
    @State private var putBackStatus: String?

    /// prompts/191: upload notes by domain ID, re-read from the App Group
    /// flags every few seconds (the writer and Providers set them).
    @State private var uploadProblems: [String: UploadProblem] = [:]
    @State private var networkUnavailable = false
    /// Domains whose try-again (Snapshot Now) is running, and the outcome
    /// of the last one per domain.
    @State private var retryingUploads: Set<String> = []
    /// A failed try-again's note stays while its retries run: until the
    /// domain saves (Shared.lastSaved) or the warning comes back.
    @State private var retryOutcome: [String: String] = [:]
    @State private var retryOutcomeAt: [String: Date] = [:]
    private static let uploadPoll = Timer.publish(every: 5, on: .main, in: .common).autoconnect()

    /// prompts/075: domains whose backing content is gone, by domain ID.
    private var backingProblems: [String: BackingProblem] {
        guard sourcesListed else { return [:] }
        return BackingCheck.classify(domains: model.domains,
                                     sources: Set(repoSources.map(\.source)),
                                     snapshotIDs: pinnedSnapshotIDs,
                                     commitsBlocked: Shared.commitsBlockedDomainIDs,
                                     subpathMissing: Shared.subpathMissingDomainIDs)
    }

    private var unavailableDomains: [(config: DomainConfig, problem: BackingProblem)] {
        let problems = backingProblems
        return model.domains.compactMap { cfg in problems[cfg.id].map { (cfg, $0) } }
            .sorted { $0.config.displayName.localizedStandardCompare($1.config.displayName) == .orderedAscending }
    }

    private var pickerSources: [PickerSource] {
        // Unavailable domains show in their own section instead (prompts/075).
        Self.pickerRows(domains: model.domains, repoSources: repoSources, unavailable: Set(backingProblems.keys))
    }

    /// The picker's rows: one per source (from the repository listing or a
    /// domain), each followed by its attached domain rows. Every available
    /// domain appears as a row whether or not its source is expanded —
    /// prompts/184: a pinned snapshot domain used to show only as the on
    /// state of its snapshot's toggle inside the collapsed history, so the
    /// window looked as if nothing were mounted.
    static func pickerRows(domains: [DomainConfig], repoSources: [SourceOut],
                           unavailable: Set<String>) -> [PickerSource] {
        var bySource: [String: PickerSource] = [:]
        var subpathRows: [PickerSource] = []

        for src in repoSources {
            bySource[src.source] = PickerSource(source: src.source, config: nil, isFile: src.isFile)
        }
        for cfg in domains where !unavailable.contains(cfg.id) {
            // A domain can only exist for a source that was mountable in the
            // first place, so isFile is always false here in practice — but
            // preserve repoSources' answer if both exist rather than
            // silently defaulting to false.
            let isFile = bySource[cfg.source]?.isFile ?? false

            if cfg.pinnedManifestID != nil || cfg.subpath != nil || cfg.readOnly {
                // prompts/091: a subpath domain is a distinct row, never
                // merged into the full-source browsing row — multiple
                // subpath domains of one source must all stay individually
                // visible and individually removable. prompts/125: so is a
                // live r/o full-source domain; the source row's config and
                // toggle stay the r/w domain's. prompts/184: so is a pinned
                // snapshot.
                subpathRows.append(PickerSource(source: cfg.source, config: cfg, isFile: isFile,
                                                subpath: cfg.subpath, attached: true))
            } else {
                bySource[cfg.source] = PickerSource(source: cfg.source, config: cfg, isFile: isFile)
            }
        }
        // A pinned domain whose source has no listing (the listing failed)
        // still gets a source row above it, so its snapshot history can be
        // expanded as for any other source.
        for row in subpathRows where bySource[row.source] == nil {
            bySource[row.source] = PickerSource(source: row.source, config: nil, isFile: row.isFile)
        }

        // prompts/092: each slice renders directly under its own source row
        // (not sorted by name among all sources, where a just-mounted slice
        // could sit hundreds of rows away from the source it belongs to).
        let sourceRows = bySource.values.sorted {
            $0.displayName.localizedStandardCompare($1.displayName) == .orderedAscending
        }
        var slicesBySource: [String: [PickerSource]] = [:]
        for slice in subpathRows { slicesBySource[slice.source, default: []].append(slice) }

        var ordered: [PickerSource] = []
        for row in sourceRows {
            ordered.append(row)
            // Live mounts (subpaths, then r/o) first, then pinned snapshots by name.
            ordered.append(contentsOf: (slicesBySource.removeValue(forKey: row.source) ?? []).sorted {
                let a = ($0.pinnedManifestID != nil, $0.subpath ?? "", $0.displayName)
                let b = ($1.pinnedManifestID != nil, $1.subpath ?? "", $1.displayName)
                if a.0 != b.0 { return !a.0 }
                if a.1 != b.1 { return a.1.localizedStandardCompare(b.1) == .orderedAscending }
                return a.2.localizedStandardCompare(b.2) == .orderedAscending
            })
        }

        return ordered
    }

    var body: some View {
        VStack(spacing: 0) {
            searchField

            List {
                if networkUnavailable {
                    Label(UploadProblem.offlineReadsMessage, systemImage: "wifi.slash")
                        .font(.callout)
                        .foregroundStyle(.secondary)
                        .padding(.vertical, 2)
                }

                if !unavailableDomains.isEmpty {
                    Section {
                        ForEach(unavailableDomains, id: \.config.id) { item in
                            unavailableRow(item.config, problem: item.problem)
                        }
                    } header: {
                        Text("Unavailable").font(.caption.weight(.semibold))
                    }
                }

                ForEach(filteredSources) { row in
                    if row.attached {
                        subpathDomainRow(row)
                        uploadNote(row.config)
                    } else {
                        sourceRow(row)
                        uploadNote(row.config)
                        if isExpanded(row.id) {
                            snapshotRows(for: row)
                        }
                    }
                }
            }
            .listStyle(.plain)
            .scrollContentBackground(.hidden)
            .background(Color(nsColor: .controlBackgroundColor))

            if let putBackProgress {
                HStack(spacing: 10) {
                    ProgressView(putBackProgress).controlSize(.small).frame(width: 160)
                    Text("Putting back…").font(.callout).foregroundStyle(.secondary)
                }
                .padding()
            } else if let putBackStatus {
                HStack {
                    Text(putBackStatus).font(.callout).foregroundStyle(.secondary)
                    Spacer()
                    Button("Dismiss") { self.putBackStatus = nil }
                        .buttonStyle(.plain)
                }
                .padding()
            }

            if loadingSources {
                HStack {
                    ProgressView().controlSize(.small)
                    Text("Loading sources…").font(.callout).foregroundStyle(.secondary)
                }
                .padding()
            } else if let error = sourcesLoadError {
                Text("Couldn't load sources: \(error)")
                    .font(.callout).foregroundStyle(.secondary)
                    .padding()
            } else if pickerSources.isEmpty {
                Text("No sources yet — Connect a repository with at least one snapshot.")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding()
            } else if filteredSources.isEmpty {
                Text("No sources match “\(searchText)”")
                    .font(.callout)
                    .foregroundStyle(.secondary)
                    .padding()
            }
        }
        .background(Color(nsColor: .controlBackgroundColor))
        .task(id: model.hasRepository) {
            if model.hasRepository { await loadSources() }
        }
        // prompts/075: retention and maintenance remove snapshots at any
        // time, so list again whenever the app comes to the front.
        .onReceive(NotificationCenter.default.publisher(for: NSApplication.didBecomeActiveNotification)) { _ in
            guard model.hasRepository, !loadingSources else { return }
            Task { await loadSources() }
        }
        .onAppear { refreshUploadProblems() }
        .onReceive(Self.uploadPoll) { _ in
            refreshUploadProblems()
        }
        .confirmationDialog(
            "Unmount “\(unmountConfirming?.displayName ?? "")”?",
            isPresented: Binding(
                get: { unmountConfirming != nil },
                set: { if !$0, unmountConfirming != nil { unmount.cancel() } }),
            titleVisibility: .visible,
            presenting: unmountConfirming
        ) { config in
            Button("Loss Check and Unmount") { unmount.checkAndUnmount(config) }
            Button("Force Unmount", role: .destructive) { unmount.force() }
            Button("Cancel", role: .cancel) { unmount.cancel() }
        } message: { _ in
            Text("Pending edits are saved to the repository first. The files in the repository are not deleted. Force Unmount skips the check for files with several hard links, whose extra names would be lost.")
        }
        .sheet(isPresented: Binding(
            get: { unmount.showsCheckSheet },
            set: { if !$0, unmount.showsCheckSheet { unmount.cancel() } })
        ) {
            UnmountCheckSheet(controller: unmount)
        }
        .sheet(item: $subpathPickerRow) { row in
            SubpathPickerView(model: model, source: row.source, sourceDisplayName: row.displayName)
        }
    }

    private var unmountConfirming: DomainConfig? {
        if case .confirming(let config) = unmount.phase { return config }
        return nil
    }

    private func requestUnmount(_ config: DomainConfig) {
        unmount.request(config) { model.removeDomain($0) }
    }

    private func loadSources() async {
        loadingSources = true
        sourcesLoadError = nil
        defer { loadingSources = false }

        do {
            repoSources = try await model.listSources()
        } catch {
            sourcesLoadError = error.localizedDescription
            sourcesListed = false
            return
        }

        // Snapshot lists for the pinned domains' sources (prompts/075). A
        // failed list leaves that source out, so its domains stay unmarked.
        let listed = Set(repoSources.map(\.source))
        let pinnedSources = BackingCheck.sourcesNeedingSnapshots(domains: model.domains, sources: listed)
        // prompts/176: also re-list the sources whose snapshot rows are
        // cached, so a deleted snapshot's row doesn't stay with its switch on.
        let cachedSources = Set(snapshotsBySource.keys.map(BackingCheck.source(ofRowKey:)))
        var ids: [String: Set<String>] = [:]
        var relisted: [String: [ManifestOut]] = [:]
        for source in pinnedSources.union(cachedSources) {
            if let manifests = try? await model.listSnapshots(source: source) {
                relisted[source] = manifests
                if pinnedSources.contains(source) {
                    ids[source] = Set(manifests.map(\.id))
                }
            }
        }

        snapshotsBySource = BackingCheck.refreshedSnapshotRows(snapshotsBySource, relisted: relisted)
        pinnedSnapshotIDs = ids
        sourcesListed = true
    }

    /// prompts/075 Step 2: a domain whose backing content is gone. A pinned
    /// or read-only one has no local edits, so Remove skips the Loss Check;
    /// a read-write one goes through it.
    private func unavailableRow(_ config: DomainConfig, problem: BackingProblem) -> some View {
        HStack(alignment: .top) {
            Image(systemName: "exclamationmark.triangle.fill")
                .foregroundStyle(.orange)
                .padding(.top, 2)
            VStack(alignment: .leading, spacing: 2) {
                Text(config.displayName).bold()
                Text(problem.title).font(.caption)
                Text(problem.detail(for: config))
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                Text(config.source).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Button("Remove", role: .destructive) {
                if problem.removalNeedsLossCheck(config) {
                    requestUnmount(config)
                } else {
                    model.removeDomain(config)
                }
            }
            .buttonStyle(.bordered)
            .help(problem.removalNeedsLossCheck(config)
                  ? "Unmount this domain after the Loss Check"
                  : "Remove this domain; its files are already gone from the repository")
        }
        .padding(.vertical, 2)
    }

    /// prompts/191: re-reads the upload flags the KopiaWriter and Providers
    /// keep in the App Group.
    private func refreshUploadProblems() {
        let offline = Shared.networkUnavailable
        let problems = BackingCheck.uploadProblems(domains: model.domains,
                                                   commitFailing: Shared.commitFailingDomains,
                                                   waitingOffline: Shared.waitingOfflineDomainIDs,
                                                   networkUnavailable: offline)
        if offline != networkUnavailable { networkUnavailable = offline }
        if problems != uploadProblems { uploadProblems = problems }
        for (id, at) in retryOutcomeAt {
            let saved = Shared.lastSaved(id).map { $0 > at } ?? false
            var gaveUpAgain = false
            if case .commitFailing = problems[id], Date().timeIntervalSince(at) > 60 { gaveUpAgain = true }
            if saved || gaveUpAgain {
                retryOutcome[id] = nil
                retryOutcomeAt[id] = nil
            }
        }
    }

    /// prompts/191: a domain's upload note, under its row. Non-blocking: the
    /// mount keeps working, and edits stay on this Mac meanwhile.
    @ViewBuilder
    private func uploadNote(_ config: DomainConfig?) -> some View {
        if let config, let problem = uploadProblems[config.id] {
            switch problem {
            case .offline(let unsaved) where unsaved:
                Label(UploadProblem.offlineEditsMessage, systemImage: "wifi.slash")
                    .font(.caption).foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
                    .padding(.leading, 28)
            case .commitFailing(let since, let error):
                HStack(alignment: .top) {
                    Image(systemName: "exclamationmark.triangle.fill")
                        .foregroundStyle(.orange)
                    VStack(alignment: .leading, spacing: 2) {
                        Text(UploadProblem.failingMessage(since: since, error: error))
                            .font(.caption)
                            .fixedSize(horizontal: false, vertical: true)
                            .textSelection(.enabled)
                        if let outcome = retryOutcome[config.id] {
                            Text(outcome).font(.caption).foregroundStyle(.secondary)
                        }
                    }
                    Spacer()
                    if retryingUploads.contains(config.id) {
                        ProgressView().controlSize(.small)
                    } else {
                        Button(UploadProblem.retryButtonTitle) { retryUpload(config) }
                            .buttonStyle(.bordered)
                            .help("Try to save this mount's changes to the repository now. If it fails, KopiaBrowser retries after 1, 2 and 5 minutes.")
                    }
                }
                .padding(.leading, 28)
                .padding(.vertical, 2)
            default:
                EmptyView()
            }
        } else if let config, let outcome = retryOutcome[config.id] {
            // The try-again failed and the retries restarted: Go cleared
            // the warning until they give up again.
            Label(outcome, systemImage: "arrow.clockwise")
                .font(.caption).foregroundStyle(.secondary)
                .fixedSize(horizontal: false, vertical: true)
                .padding(.leading, 28)
        }
    }

    /// prompts/191: the warning's button. One more attempt through the
    /// domain's own Provider (the Snapshot Now path, which runs the commit
    /// in the KopiaWriter); a failure starts the 1/2/5-minute retries again.
    private func retryUpload(_ config: DomainConfig) {
        retryingUploads.insert(config.id)
        retryOutcome[config.id] = nil
        let domain = NSFileProviderDomain(identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
                                          displayName: config.displayName)
        appLog.info("upload retry: Snapshot Now on \(config.displayName, privacy: .public)")

        Task.detached {
            let result = Result { try PutBackXPC.snapshotNow(on: domain) }
            await MainActor.run {
                retryingUploads.remove(config.id)
                switch result {
                case .success(let manifest):
                    appLog.info("upload retry on \(config.displayName, privacy: .public): saved \(manifest, privacy: .public)")
                    retryOutcome[config.id] = nil
                case .failure(let error):
                    appLog.error("upload retry on \(config.displayName, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
                    retryOutcome[config.id] = "Still failing: \(error.localizedDescription). Trying again in 1, 2 and 5 minutes."
                    retryOutcomeAt[config.id] = Date()
                }
                refreshUploadProblems()
            }
        }
    }

    private var searchField: some View {
        HStack {
            Image(systemName: "magnifyingglass").foregroundStyle(.secondary)
            TextField("Search sources", text: $searchText)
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

    /// Sources auto-expand while a search is active; manual expand/collapse
    /// state is kept separately so it survives clearing the search.
    private func isExpanded(_ id: String) -> Bool {
        !searchText.isEmpty || expanded.contains(id)
    }

    private func toggleExpanded(_ row: PickerSource) {
        if expanded.contains(row.id) {
            expanded.remove(row.id)
        } else {
            expanded.insert(row.id)
            loadSnapshotsIfNeeded(row)
        }
    }

    private var filteredSources: [PickerSource] {
        guard !searchText.isEmpty else { return pickerSources }
        let q = searchText.lowercased()

        return pickerSources.filter {
            $0.displayName.lowercased().contains(q) || $0.source.lowercased().contains(q)
        }
    }

    private func loadSnapshotsIfNeeded(_ row: PickerSource) {
        guard snapshotsBySource[row.id] == nil, !loadingSourceIDs.contains(row.id) else { return }

        loadingSourceIDs.insert(row.id)
        loadErrorBySource[row.id] = nil

        Task { @MainActor in
            defer { loadingSourceIDs.remove(row.id) }
            do {
                let manifests = try await model.listSnapshots(source: row.source)
                snapshotsBySource[row.id] = manifests.sorted { $0.startTime > $1.startTime }
            } catch {
                loadErrorBySource[row.id] = error.localizedDescription
            }
        }
    }

    @ViewBuilder
    private func snapshotRows(for row: PickerSource) -> some View {
        if loadingSourceIDs.contains(row.id) {
            HStack {
                ProgressView().controlSize(.small)
                Text("Loading snapshots…").font(.caption).foregroundStyle(.secondary)
            }
            .padding(.leading, 28)
        } else if let error = loadErrorBySource[row.id] {
            Text("Couldn't load snapshots: \(error)")
                .font(.caption).foregroundStyle(.secondary)
                .padding(.leading, 28)
        } else {
            let snapshots = snapshotsBySource[row.id] ?? []
            if snapshots.isEmpty {
                Text("No snapshots yet").font(.caption).foregroundStyle(.secondary).padding(.leading, 28)
            } else {
                ForEach(snapshots) { snapshot in
                    snapshotRow(snapshot, row: row)
                }
            }
        }
    }

    /// Hand-rolled disclosure chevron rather than `DisclosureGroup`'s built-in
    /// one: it needs a precise nudge to line up with the drive icon's centre,
    /// which isn't reachable through DisclosureGroup's public API.
    private func sourceRow(_ row: PickerSource) -> some View {
        HStack {
            Button {
                toggleExpanded(row)
            } label: {
                Image(systemName: "chevron.right")
                    .rotationEffect(.degrees(isExpanded(row.id) ? 90 : 0))
                    .font(.caption.weight(.semibold))
                    .foregroundStyle(.secondary)
                    .frame(width: 12)
                    .padding(.top, 3) // nudge down to align with the drive icon's centre
            }
            .buttonStyle(.plain)

            // "lock.doc" (prompts/061): closest real SF Symbol to the "single
            // file, history only, no live mount" idea — a file-rooted source
            // can never be mounted at all (060's ReadDir finding).
            Image(systemName: row.isFile ? "lock.doc" : "externaldrive.fill")
            VStack(alignment: .leading) {
                HStack(spacing: 4) {
                    Text(row.displayName).bold()
                    if !row.isFile {
                        Text("read/write")
                            .italic()
                            .font(.caption2)
                            .foregroundStyle(.secondary)
                    }
                }
                Text(row.source).font(.caption).foregroundStyle(.secondary)
            }
            Spacer()
            if !row.isFile {
                TextField("Mount name", text: mountNameBinding(row))
                    .textFieldStyle(.roundedBorder)
                    .frame(width: 200)
                Toggle("Mount read-write", isOn: readWriteBinding(row))
                    .toggleStyle(.switch)
                    .labelsHidden()
                // prompts/091: a second path for "mount something from this
                // source" that scopes to a subpath instead of the whole
                // thing — stands alongside the all-or-nothing toggle above,
                // doesn't replace it.
                Button {
                    subpathPickerRow = row
                } label: {
                    Image(systemName: "folder.badge.plus")
                }
                .buttonStyle(.plain)
                .help("Mount a subpath of this source as its own domain")
            }
        }
        .padding(.vertical, 2)
    }

    /// A subpath-scoped domain (prompts/091), rendered distinctly from the
    /// full-source browsing row above it — shows which subpath it's scoped
    /// to (083's original ask: tell several slices of one source apart) and
    /// offers direct removal, ghost-domain lifecycle discipline (083's
    /// closing note) staying as first-class here as it is for any domain.
    private func subpathDomainRow(_ row: PickerSource) -> some View {
        HStack {
            Image(systemName: row.pinnedManifestID != nil ? "clock.fill" : "folder.fill")
                .foregroundStyle(.secondary)
                .frame(width: 12)
            VStack(alignment: .leading) {
                HStack(spacing: 4) {
                    Text(row.displayName).bold()
                    Text(Self.attachedRowLabel(row)).italic().font(.caption2).foregroundStyle(.secondary)
                }
                Text(attachedRowDetail(row))
                    .font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            Button("Unmount", role: .destructive) {
                if let config = row.config { requestUnmount(config) }
            }
            .buttonStyle(.bordered)
            .help(row.pinnedManifestID != nil
                  ? "Unmount this snapshot (repository files are not deleted)"
                  : row.config?.readOnly == true
                  ? "Unmount this read-only mount (repository files are not deleted)"
                  : "Unmount this subpath (edits are saved first; repository files are not deleted)")
        }
        .padding(.leading, 20)
        .padding(.vertical, 2)
    }

    static func attachedRowLabel(_ row: PickerSource) -> String {
        if row.pinnedManifestID != nil {
            return row.subpath != nil ? "snapshot subpath, read-only" : "snapshot, read-only"
        }
        switch (row.subpath != nil, row.config?.readOnly == true) {
        case (true, true): return "subpath, read-only"
        case (true, false): return "subpath"
        default: return "read-only"
        }
    }

    /// The attached row's second line: where it comes from, and for a
    /// pinned snapshot (prompts/184) which manifest.
    private func attachedRowDetail(_ row: PickerSource) -> String {
        var detail = row.subpath.map { "\(row.source) → \($0)" } ?? row.source
        if let pin = row.pinnedManifestID { detail += " @ \(pin)" }
        return detail
    }

    private func snapshotRow(_ snapshot: ManifestOut, row: PickerSource) -> some View {
        HStack {
            Image(systemName: "clock")
            VStack(alignment: .leading) {
                Text(Self.dateFormatter.string(from: snapshot.startTime))
                Text(snapshot.id).font(.caption).foregroundStyle(.secondary).lineLimit(1)
            }
            Spacer()
            if snapshot.isFile {
                Button("Put Back…") { startFilePutBack(snapshot: snapshot, row: row) }
            } else {
                Toggle("Mount read-only", isOn: readOnlyBinding(snapshot, row: row))
                    .toggleStyle(.switch)
                    .labelsHidden()
            }
        }
        .padding(.leading, 28)
        .padding(.vertical, 2)
    }

    /// True when a read-write (non-pinned) FULL-source domain already exists for
    /// this source (subpath slices don't count); toggling adds or removes it via DomainModel.
    private func readWriteBinding(_ row: PickerSource) -> Binding<Bool> {
        Binding(
            get: { model.fullSourceReadWriteDomain(for: row.source) != nil },
            set: { isOn in
                if isOn {
                    model.addDomain(displayName: mountNameBinding(row).wrappedValue, source: row.source, readOnly: false)
                } else if let existing = model.fullSourceReadWriteDomain(for: row.source) {
                    requestUnmount(existing)
                }
            })
    }

    /// True when a domain pinned to this exact manifest already exists;
    /// toggling adds or removes it via DomainModel.addRestoreDomain.
    private func readOnlyBinding(_ snapshot: ManifestOut, row: PickerSource) -> Binding<Bool> {
        Binding(
            get: { model.domains.contains { $0.pinnedManifestID == snapshot.id } },
            set: { isOn in
                if isOn {
                    let name = "\(row.displayName) @ \(Self.dateFormatter.string(from: snapshot.startTime))"
                    model.addRestoreDomain(displayName: name, source: row.source, manifestID: snapshot.id)
                } else if let existing = model.domains.first(where: { $0.pinnedManifestID == snapshot.id }) {
                    requestUnmount(existing)
                }
            })
    }

    /// prompts/061: presents the destination picker for a file-rooted
    /// source's "Put Back…" button — an NSOpenPanel restricted to
    /// directories, its action button relabeled to match the wording of the
    /// existing Finder-facing "Put Back" custom action.
    private func startFilePutBack(snapshot: ManifestOut, row: PickerSource) {
        let panel = NSOpenPanel()
        panel.title = "Put Back"
        panel.message = "Choose where to put back “\(row.displayName)”."
        panel.canChooseDirectories = true
        panel.canChooseFiles = false
        panel.allowsMultipleSelection = false
        panel.canCreateDirectories = true
        panel.prompt = "Put Back"

        panel.begin { response in
            guard response == .OK, let destinationURL = panel.urls.first else { return }
            runFilePutBack(source: row.source, snapshot: snapshot, destinationURL: destinationURL)
        }
    }

    /// Runs off the main actor (Task.detached, same pattern PutBackView's
    /// own runPutBack uses) since both the cross-process graft and the
    /// content download can each take real time.
    private func runFilePutBack(source: String, snapshot: ManifestOut, destinationURL: URL) {
        putBackStatus = nil
        let progress = Progress(totalUnitCount: 1)
        putBackProgress = progress
        let rwDomains = model.domains.filter { !$0.readOnly }

        Task.detached {
            do {
                let message = try await FileRootedPutBack.run(
                    source: source, manifest: snapshot, destinationURL: destinationURL,
                    rwDomains: rwDomains, progress: progress)
                await MainActor.run {
                    putBackProgress = nil
                    putBackStatus = message
                }
            } catch {
                await MainActor.run {
                    putBackProgress = nil
                    putBackStatus = "Put Back failed: \(error.localizedDescription)"
                }
            }
        }
    }

    private func mountNameBinding(_ row: PickerSource) -> Binding<String> {
        Binding(
            get: { mountNames[row.id] ?? row.displayName },
            set: { mountNames[row.id] = $0 })
    }

    /// The source's last path component, e.g. a source
    /// `user@host:/Users/rjkroege/Documents` defaults to "Documents".
    private static func defaultMountName(for source: String) -> String {
        let path = source.split(separator: ":", maxSplits: 1).last.map(String.init) ?? source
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
