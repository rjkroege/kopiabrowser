import FileProvider
import KopiaExtension
import SwiftUI

/// prompts/116: the walk behind "Loss Check and Unmount". fileproviderd never
/// reports a new hard link to a clean file, so that name is in no snapshot, and
/// removing the domain deletes it. lstat only, the same walk as
/// gokopiafp/cmd/linkaudit. A dataless directory is not listed, since that would
/// fault it in.
struct HardLinkAudit {
    /// A file with two or more names inside the mount. The store holds at most
    /// one of them, and which one isn't visible from here. One name inside the
    /// mount and others outside it loses nothing, so isn't reported.
    struct LinkedFile: Identifiable, Equatable {
        let inode: UInt64
        let names: [String]

        var id: String { names[0] }
    }

    struct Failure: Identifiable, Equatable {
        let path: String
        let reason: String

        var id: String { path }
    }

    struct Result: Equatable {
        var entries = 0
        var skippedDataless = 0
        var linked: [LinkedFile] = []
        var failures: [Failure] = []

        /// Whether it's safe to unmount without asking. A directory that could
        /// not be read might hold links, so a failure is not clean.
        var isClean: Bool { linked.isEmpty && failures.isEmpty }

        /// Adds another domain's result, its paths marked with `prefix`.
        mutating func merge(_ other: Result, prefix: String) {
            entries += other.entries
            skippedDataless += other.skippedDataless
            linked += other.linked.map { LinkedFile(inode: $0.inode, names: $0.names.map { prefix + $0 }) }
            failures += other.failures.map { Failure(path: prefix + $0.path, reason: $0.reason) }
        }
    }

    private static let progressInterval = 256

    /// Returns nil if `isCancelled` became true during the walk. `progress`
    /// gets the number of entries seen so far, every so often.
    static func run(root: String,
                    progress: (Int) -> Void = { _ in },
                    isCancelled: () -> Bool = { false }) -> Result? {
        var result = Result()
        var namesByInode: [UInt64: [String]] = [:]

        var rootStat = stat()
        guard lstat(root, &rootStat) == 0 else {
            result.failures.append(Failure(path: root, reason: String(cString: strerror(errno))))
            return result
        }
        if rootStat.st_flags & UInt32(SF_DATALESS) != 0 {
            result.skippedDataless = 1
            return result
        }

        // Paths are relative to root; "" is root itself.
        var work = [""]

        while let dir = work.popLast() {
            if isCancelled() { return nil }

            let names: [String]
            do {
                names = try FileManager.default.contentsOfDirectory(atPath: dir.isEmpty ? root : root + "/" + dir)
            } catch {
                result.failures.append(Failure(path: dir.isEmpty ? root : dir, reason: error.localizedDescription))
                continue
            }

            for name in names {
                let relative = dir.isEmpty ? name : dir + "/" + name
                var st = stat()
                guard lstat(root + "/" + relative, &st) == 0 else {
                    result.failures.append(Failure(path: relative, reason: String(cString: strerror(errno))))
                    continue
                }

                result.entries += 1
                if result.entries % progressInterval == 0 {
                    progress(result.entries)
                }

                switch st.st_mode & S_IFMT {
                case S_IFDIR:
                    if st.st_flags & UInt32(SF_DATALESS) != 0 {
                        result.skippedDataless += 1
                    } else {
                        work.append(relative)
                    }
                case S_IFREG where st.st_nlink > 1:
                    namesByInode[st.st_ino, default: []].append(relative)
                default:
                    break
                }
            }
        }

        result.linked = namesByInode
            .filter { $0.value.count > 1 }
            .map { LinkedFile(inode: $0.key, names: $0.value.sorted()) }
            .sorted { $0.names[0] < $1.names[0] }

        return result
    }
}

/// What a loss check guards: unmounting one domain, or switching repositories,
/// which removes them all.
struct UnmountJob {
    let name: String
    let lossTitle: String
    let forceLabel: String
    let configs: [DomainConfig]

    static func unmount(_ config: DomainConfig) -> UnmountJob {
        UnmountJob(name: "“\(config.displayName)”",
                   lossTitle: "Unmounting “\(config.displayName)” could lose files",
                   forceLabel: "Force Unmount",
                   configs: [config])
    }

    static func repositorySwitch(_ configs: [DomainConfig]) -> UnmountJob {
        UnmountJob(name: "the mounted folders",
                   lossTitle: "Switching repositories could lose files",
                   forceLabel: "Force Switch",
                   configs: configs)
    }
}

/// The steps of removing domains from the UI (prompts/116): ask, optionally check
/// for files that would be lost, then go ahead.
@MainActor
final class UnmountController: ObservableObject {
    enum Phase {
        case idle
        case confirming(DomainConfig)
        case checking(UnmountJob, checked: Int)
        case report(UnmountJob, HardLinkAudit.Result)
    }

    @Published private(set) var phase: Phase = .idle

    var showsCheckSheet: Bool {
        switch phase {
        case .checking, .report: return true
        case .idle, .confirming: return false
        }
    }

    private let resolveRoot: (DomainConfig) async throws -> URL
    private var proceed: () -> Void = {}
    private var cancelled: () -> Void = {}
    private var check: Task<Void, Never>?

    init(resolveRoot: @escaping (DomainConfig) async throws -> URL = UnmountController.userVisibleRoot) {
        self.resolveRoot = resolveRoot
    }

    nonisolated static func userVisibleRoot(of config: DomainConfig) async throws -> URL {
        let domain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: config.id),
            displayName: config.displayName)

        guard let manager = NSFileProviderManager(for: domain) else {
            throw CocoaError(.fileNoSuchFile)
        }

        return try await manager.getUserVisibleURL(for: .rootContainer)
    }

    /// Asks about unmounting one domain.
    func request(_ config: DomainConfig, remove: @escaping (DomainConfig) -> Void) {
        proceed = { remove(config) }
        cancelled = {}
        phase = .confirming(config)
    }

    /// Cancel at any step. A running check stops, and nothing is removed.
    func cancel() {
        check?.cancel()
        check = nil
        phase = .idle
        cancelled()
    }

    /// Goes ahead without checking, or despite what a check found.
    func force() {
        check?.cancel()
        check = nil
        phase = .idle
        proceed()
    }

    /// Checks the domain `request` asked about.
    func checkAndUnmount(_ config: DomainConfig) {
        run(.unmount(config))
    }

    /// Checks `job`'s domains, then calls `proceed` if clean, otherwise reports.
    func check(_ job: UnmountJob, proceed: @escaping () -> Void, cancelled: @escaping () -> Void) {
        self.proceed = proceed
        self.cancelled = cancelled
        run(job)
    }

    private func run(_ job: UnmountJob) {
        check?.cancel()
        phase = .checking(job, checked: 0)

        check = Task { [weak self, resolveRoot] in
            var result = HardLinkAudit.Result()

            for config in job.configs {
                let prefix = job.configs.count > 1 ? "\(config.displayName): " : ""

                let root: URL
                do {
                    root = try await resolveRoot(config)
                } catch {
                    guard !Task.isCancelled else { return }
                    appLog.error("unmount check: no root for \(config.displayName, privacy: .public): \(error.localizedDescription, privacy: .public)")
                    result.failures.append(.init(path: config.displayName, reason: error.localizedDescription))
                    continue
                }

                let base = result.entries
                let walk = Task.detached(priority: .utility) { () -> HardLinkAudit.Result? in
                    let scoped = root.startAccessingSecurityScopedResource()
                    defer { if scoped { root.stopAccessingSecurityScopedResource() } }

                    return HardLinkAudit.run(
                        root: root.path,
                        progress: { checked in
                            Task { @MainActor [weak self] in self?.report(checked: base + checked) }
                        },
                        isCancelled: { Task.isCancelled })
                }

                let one = await withTaskCancellationHandler {
                    await walk.value
                } onCancel: {
                    walk.cancel()
                }

                guard !Task.isCancelled, let one else { return }
                result.merge(one, prefix: prefix)
                self?.report(checked: result.entries)
            }

            guard let self, !Task.isCancelled else { return }
            appLog.info("unmount check: \(job.name, privacy: .public) entries=\(result.entries) linked=\(result.linked.count) skippedDataless=\(result.skippedDataless) failed=\(result.failures.count)")
            self.check = nil

            if result.isClean {
                self.phase = .idle
                self.proceed()
            } else {
                self.phase = .report(job, result)
            }
        }
    }

    private func report(checked: Int) {
        if case .checking(let job, _) = phase {
            phase = .checking(job, checked: checked)
        }
    }
}

/// The progress and loss report steps of UnmountController, shown as a sheet.
struct UnmountCheckSheet: View {
    @ObservedObject var controller: UnmountController

    var body: some View {
        Group {
            switch controller.phase {
            case .checking(let job, let checked):
                checking(job, checked: checked)
            case .report(let job, let result):
                report(job, result)
            case .idle, .confirming:
                EmptyView()
            }
        }
        .padding()
    }

    /// The total isn't known without listing the tree, so the bar is
    /// indeterminate and the count shows that it is moving.
    private func checking(_ job: UnmountJob, checked: Int) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Text("Checking \(job.name) for files that would be lost…").font(.headline)
            ProgressView().progressViewStyle(.linear)
            Text("\(checked) items checked").font(.caption).foregroundStyle(.secondary)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { controller.cancel() }
                    .keyboardShortcut(.cancelAction)
            }
        }
        .frame(width: 420)
    }

    private func report(_ job: UnmountJob, _ result: HardLinkAudit.Result) -> some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(job.lossTitle).font(.headline)

            if !result.linked.isEmpty {
                Text("These files have more than one hard link. Only one name of each is stored in the repository. Unmounting deletes the other names, and they are in no snapshot.")
                    .fixedSize(horizontal: false, vertical: true)
            }
            if !result.failures.isEmpty {
                Text("These could not be checked, so they may hold such files.")
                    .fixedSize(horizontal: false, vertical: true)
            }

            ScrollView {
                LazyVStack(alignment: .leading, spacing: 8) {
                    ForEach(result.linked) { file in
                        VStack(alignment: .leading, spacing: 0) {
                            ForEach(file.names, id: \.self) { Text($0) }
                        }
                    }
                    ForEach(result.failures) { failure in
                        Text("\(failure.path): \(failure.reason)")
                    }
                }
                .font(.system(.caption, design: .monospaced))
                .textSelection(.enabled)
                .frame(maxWidth: .infinity, alignment: .leading)
            }

            if !result.linked.isEmpty {
                Text("To keep a name, give it its own copy (`cp -p f f.new && mv f.new f`) and wait for a snapshot.")
                    .font(.caption)
                    .foregroundStyle(.secondary)
                    .fixedSize(horizontal: false, vertical: true)
            }

            HStack {
                Spacer()
                Button("Cancel", role: .cancel) { controller.cancel() }
                    .keyboardShortcut(.cancelAction)
                Button(job.forceLabel, role: .destructive) { controller.force() }
            }
        }
        .frame(width: 560, height: 420)
    }
}
