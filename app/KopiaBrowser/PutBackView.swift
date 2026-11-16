// prompts/063, "Fourth proposal" (2026-08-28): cross-domain Put Back driven
// entirely from KopiaBrowser's own File menu, not through Finder or any app
// extension — sidesteps the abandoned FileProviderUI and Share Extension
// attempts this issue tried first (see that file's Notes for the full
// history of why both failed).
//
// Flow: pick a source domain (any domain, not just read-write ones — a
// pinned "Restore from…" read-only domain is the common case) -> pick a
// destination read-write domain -> pick files/directories via NSOpenPanel
// rooted at the source domain's live mount path, reusing the system file
// picker instead of custom browsing UI. Reuses PutBackXPC.resolve/.accept
// (PutBackService.swift, prompts/064) unchanged, called this time from the
// APP's own process via NSFileProviderManager.getIdentifierForUserVisibleFile
// — the documented, primary case for this API family, unlike the Share
// Extension's case which had no documentation either way and still had to
// be verified live.
//
// Pathing: preserves the source item's original relative path in the
// destination (via opPutBackResolve's dirPath, unchanged) rather than
// grafting at the destination's root — unlike the removed Share Extension,
// this flow always has an explicit, named source domain, so "the same
// relative path" is well-defined here in a way it wasn't for an arbitrary
// Finder selection. This is also the first live (non-go-test) caller of
// opPutBackResolve/tipDirForPath's missing-hierarchy recreation
// (prompts/062), closing that issue's still-open live-verification gap.

import FileProvider
import KopiaExtension
import OSLog
import SwiftUI

private let putBackLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "putback")

struct PutBackView: View {
    @ObservedObject var model: DomainModel
    @Environment(\.dismiss) private var dismiss

    private enum Step {
        case pickSource
        case pickDestination(source: DomainConfig)
        case working(String)
        case result(String)
    }

    @State private var step: Step = .pickSource

    var body: some View {
        VStack(alignment: .leading, spacing: 16) {
            Text("Put Back…").font(.headline)

            switch step {
            case .pickSource:
                Text("Choose the domain to put files back from.")
                    .font(.callout).foregroundStyle(.secondary)
                domainList(model.domains, emptyMessage: "No domains are open yet.") { picked in
                    step = .pickDestination(source: picked)
                }
            case .pickDestination(let source):
                Text("Choose the read-write domain to put files back into.")
                    .font(.callout).foregroundStyle(.secondary)
                let rw = model.domains.filter { !$0.readOnly }
                domainList(rw, emptyMessage: "No read-write domain is open — open or add one first.") { picked in
                    chooseFilesAndRun(source: source, destination: picked)
                }
            case .working(let message):
                HStack(spacing: 10) {
                    ProgressView().controlSize(.small)
                    Text(message)
                }
            case .result(let message):
                ScrollView {
                    Text(message)
                        .font(.callout)
                        .textSelection(.enabled)
                        .frame(maxWidth: .infinity, alignment: .leading)
                }
                .frame(maxHeight: 200)
            }

            HStack {
                Spacer()
                Button("Close") { dismiss() }
                    .keyboardShortcut(.cancelAction)
            }
        }
        .padding(20)
        .frame(width: 460)
    }

    private func domainList(_ configs: [DomainConfig], emptyMessage: String,
                            onPick: @escaping (DomainConfig) -> Void) -> some View {
        Group {
            if configs.isEmpty {
                Text(emptyMessage).font(.callout).foregroundStyle(.secondary)
            } else {
                List(configs) { cfg in
                    Button {
                        onPick(cfg)
                    } label: {
                        HStack {
                            Image(systemName: "externaldrive.fill")
                            VStack(alignment: .leading) {
                                Text(cfg.displayName)
                                Text(cfg.source).font(.caption).foregroundStyle(.secondary)
                            }
                            Spacer()
                        }
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                }
                .frame(height: 220)
            }
        }
    }

    /// Resolves the source domain's live mount path (Concern 3, prompts/063:
    /// a domain's mounted folder name is not guaranteed to match its
    /// user-editable `displayName`, so this asks FileProvider directly
    /// rather than guessing) and presents NSOpenPanel rooted there.
    private func chooseFilesAndRun(source: DomainConfig, destination: DomainConfig) {
        let sourceDomain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: source.id), displayName: source.displayName)

        step = .working("Locating \(source.displayName)’s mounted folder…")

        NSFileProviderManager(for: sourceDomain)?.getUserVisibleURL(for: .rootContainer) { url, error in
            Task { @MainActor in
                guard let url else {
                    putBackLog.error("getUserVisibleURL failed for \(source.displayName, privacy: .public): \(error?.localizedDescription ?? "nil", privacy: .public)")
                    step = .result("Couldn’t find \(source.displayName)’s mounted folder: \(error?.localizedDescription ?? "unknown error")")
                    return
                }
                putBackLog.info("resolved mount root for \(source.displayName, privacy: .public): \(url.path, privacy: .public)")
                presentOpenPanel(rootURL: url, source: source, sourceDomain: sourceDomain, destination: destination)
            }
        }
    }

    @MainActor
    private func presentOpenPanel(rootURL: URL, source: DomainConfig, sourceDomain: NSFileProviderDomain,
                                  destination: DomainConfig) {
        let panel = NSOpenPanel()
        panel.title = "Put Back from \(source.displayName)"
        panel.directoryURL = rootURL
        panel.allowsMultipleSelection = true
        panel.canChooseFiles = true
        panel.canChooseDirectories = true
        panel.canCreateDirectories = false

        panel.begin { response in
            guard response == .OK, !panel.urls.isEmpty else {
                Task { @MainActor in step = .pickDestination(source: source) }
                return
            }
            runPutBack(urls: panel.urls, source: source, sourceDomain: sourceDomain, destination: destination)
        }
    }

    private func runPutBack(urls: [URL], source: DomainConfig, sourceDomain: NSFileProviderDomain,
                            destination: DomainConfig) {
        step = .working("Putting back \(urls.count) item(s) into \(destination.displayName)…")

        let destDomain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: destination.id), displayName: destination.displayName)

        Task.detached {
            var succeeded = 0
            var failures: [String] = []

            for url in urls {
                do {
                    let (itemID, domainID) = try await Self.identifierForUserVisibleFile(at: url)
                    guard domainID.rawValue == sourceDomain.identifier.rawValue else {
                        putBackLog.error("resolved \(url.lastPathComponent, privacy: .public) to domain \(domainID.rawValue, privacy: .public), expected \(sourceDomain.identifier.rawValue, privacy: .public)")
                        failures.append("\(url.lastPathComponent): not part of \(source.displayName)")
                        continue
                    }

                    let resolved = try PutBackXPC.resolve(itemIdentifier: itemID, on: sourceDomain)
                    let dirPath: String
                    switch PutBackPath.destinationDirPath(resolved.dirPath, from: source, into: destination) {
                    case .success(let p):
                        dirPath = p
                    case .failure(let outside):
                        putBackLog.error("put back \(url.lastPathComponent, privacy: .public): \(outside.message, privacy: .public)")
                        failures.append("\(url.lastPathComponent): \(outside.message)")
                        continue
                    }
                    try PutBackXPC.accept(dirPath: dirPath, dirEntryJSON: resolved.dirEntryJSON, into: destDomain)
                    putBackLog.info("put back \(url.lastPathComponent, privacy: .public) dirPath=\(resolved.dirPath, privacy: .public) as \(dirPath, privacy: .public) into \(destination.displayName, privacy: .public)")
                    succeeded += 1
                } catch {
                    putBackLog.error("put back failed for \(url.lastPathComponent, privacy: .public): \(error.localizedDescription, privacy: .public)")
                    failures.append("\(url.lastPathComponent): \(error.localizedDescription)")
                }
            }

            let summary = Self.summarize(succeeded: succeeded, failures: failures, destination: destination.displayName)
            await MainActor.run { step = .result(summary) }
        }
    }

    /// Pure (no I/O), so it's unit-testable without a live app<->extension
    /// round trip — everything else in this file needs a real domain.
    /// `nonisolated`: called from the Task.detached background work below,
    /// not the main actor `body` implicitly isolates PutBackView's members to.
    nonisolated static func summarize(succeeded: Int, failures: [String], destination: String) -> String {
        var lines: [String] = []
        if succeeded > 0 {
            lines.append("Put back \(succeeded) item\(succeeded == 1 ? "" : "s") into \(destination).")
        }
        if !failures.isEmpty {
            lines.append("Failed:")
            lines.append(contentsOf: failures.map { "  • \($0)" })
        }
        if lines.isEmpty {
            lines.append("Nothing was put back.")
        }
        return lines.joined(separator: "\n")
    }

    private static func identifierForUserVisibleFile(at url: URL) async throws
        -> (NSFileProviderItemIdentifier, NSFileProviderDomainIdentifier) {
        try await withCheckedThrowingContinuation { cont in
            NSFileProviderManager.getIdentifierForUserVisibleFile(at: url) { itemID, domainID, error in
                if let error {
                    cont.resume(throwing: error)
                } else if let itemID, let domainID {
                    cont.resume(returning: (itemID, domainID))
                } else {
                    cont.resume(throwing: NSError(
                        domain: NSFileProviderErrorDomain, code: NSFileProviderError.noSuchItem.rawValue,
                        userInfo: [NSLocalizedDescriptionKey: "\(url.lastPathComponent) is not a FileProvider item"]))
                }
            }
        }
    }
}

#Preview {
    PutBackView(model: DomainModel())
}

/// prompts/173: opPutBackResolve answers the item's parent relative to the
/// source domain's root, and history.putback.accept resolves it from the
/// destination's root. A slice (prompts/091) is rooted at its subpath, and a
/// "Restore from…" pin mounts the whole source, so the path has to be moved
/// from one root to the other: without this a file from a pin of /a put back
/// into the slice "lifestages" landed under lifestages/lifestages/.
enum PutBackPath {
    struct Outside: Error, Equatable {
        let message: String
    }

    /// dirPath (relative to source's root) as a path relative to
    /// destination's root. Domains of different kopia sources share no
    /// layout, so the path is kept as it is (the behaviour before 173). A
    /// path outside the destination slice fails: there is nowhere in that
    /// slice to put it.
    static func destinationDirPath(_ dirPath: String, from source: DomainConfig,
                                   into destination: DomainConfig) -> Result<String, Outside> {
        guard source.source == destination.source else {
            return .success(dirPath)
        }

        let full = join(source.subpath, dirPath)
        let slice = trimmed(destination.subpath ?? "")

        if slice.isEmpty {
            return .success(full)
        }
        if full == slice {
            return .success("")
        }
        if full.hasPrefix(slice + "/") {
            return .success(String(full.dropFirst(slice.count + 1)))
        }

        let shown = full.isEmpty ? "the top of the source" : "“\(full)”"
        return .failure(Outside(message: "it was in \(shown), which is outside \(destination.displayName)’s folder “\(slice)”"))
    }

    private static func join(_ a: String?, _ b: String) -> String {
        [trimmed(a ?? ""), trimmed(b)].filter { !$0.isEmpty }.joined(separator: "/")
    }

    private static func trimmed(_ p: String) -> String {
        p.trimmingCharacters(in: CharacterSet(charactersIn: "/"))
    }
}
