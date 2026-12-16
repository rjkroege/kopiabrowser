// prompts/075 Step 1: find domains whose backing content is gone from the
// repository. A pinned manifest can be deleted by retention or maintenance,
// and every snapshot of a source can be deleted with the kopia CLI. Both are
// normal events, so the picker shows the result as a state with a Remove
// action, not as an error.
//
// Pure: the picker gathers the listings, this decides. A domain is marked
// only from a listing that succeeded (feedback: never refuse or remove user
// data on a guess). The caller must not call `classify` at all when
// `repo.sources` failed, and passes snapshot lists only for the sources whose
// `snapshot.list` succeeded.

import Foundation
import KopiaExtension

enum BackingProblem: Equatable {
    /// A live domain (read-write or read-only): the source has no snapshots
    /// left in the repository.
    case sourceMissing
    /// A pinned domain: its manifest is not in the repository any more.
    case snapshotDeleted
    /// A live read-write domain whose source has no snapshots and whose
    /// commits the extension blocked: maintenance removed the contents the
    /// mount's unchanged files point at (E2).
    case contentsRemoved
    /// A live subpath domain (091) whose directory is not in the source's
    /// latest snapshot (prompts/142). Go holds a read-write one's commits.
    case subpathRemoved

    var title: String {
        switch self {
        case .sourceMissing: return "Source has no snapshots in the repository"
        case .snapshotDeleted: return "Snapshot deleted from the repository"
        case .contentsRemoved: return "Source's contents removed from the repository"
        case .subpathRemoved: return "Folder removed from the source's latest snapshot"
        }
    }

    /// What happens next, and what Remove costs, for this kind of domain.
    func detail(for config: DomainConfig) -> String {
        switch self {
        case .snapshotDeleted:
            return "Files already downloaded may still open until the repository's maintenance removes their contents. Nothing is lost by removing it."
        case .sourceMissing where config.readOnly:
            return "This read-only mount can't recreate the source. Nothing is lost by removing it."
        case .sourceMissing:
            return "The next edit saved from this mount recreates the source from its files. Remove runs the Loss Check first."
        case .subpathRemoved where config.readOnly:
            return "Another client deleted or renamed this folder in the source. The mount keeps showing what it had. Nothing is lost by removing it."
        case .subpathRemoved:
            return "Another client deleted or renamed this folder in the source. Edits from this mount stay on this Mac and are saved if the folder comes back. Remove runs the Loss Check first."
        case .contentsRemoved:
            return "Edits from this mount can't be saved: the repository's maintenance removed the files they build on. Copy out any files you need that are on this Mac. Remove runs the Loss Check first."
        }
    }

    /// Removal can skip the 116 loss check: the domain can hold no local
    /// edits (pinned, or read-only).
    func removalNeedsLossCheck(_ config: DomainConfig) -> Bool {
        !config.readOnly && config.pinnedManifestID == nil
    }
}

/// prompts/191: why a mounted read-write domain's edits aren't reaching
/// the repository, shown on its row with a button.
enum UploadProblem: Equatable {
    /// A commit failed; Go retries 4 minutes later, then every 30 minutes.
    case failing(since: Date?, error: String)
    /// The running commit has made no progress for a while.
    case slow(since: Date?)
    /// The user stopped uploads.
    case stopped

    /// The banner for no network, shown once for the whole app.
    static let offlineMessage = "No network connection available. Not uploading changes to the cloud."
    static let failingMessage = "Failed. Re-trying every 30 minutes..."
    static let slowMessage = "In-progress upload now very slow..."
    static let stoppedMessage = "Not uploading"
    static let stopButtonTitle = "Stop trying for now?"
    static let tryAgainButtonTitle = "Try again now"

    var message: String {
        switch self {
        case .failing: Self.failingMessage
        case .slow: Self.slowMessage
        case .stopped: Self.stoppedMessage
        }
    }

    /// The row's button: stop, except once stopped.
    var buttonTitle: String {
        self == .stopped ? Self.tryAgainButtonTitle : Self.stopButtonTitle
    }

    /// The detail under the banner: since when, and the last error.
    var detail: String? {
        switch self {
        case .failing(let since, let error):
            let when = since.map { "Since \(Self.timeFormatter.string(from: $0))" }
            let parts = [when, error.isEmpty ? nil : error].compactMap { $0 }
            return parts.isEmpty ? nil : parts.joined(separator: ": ")
        case .slow(let since):
            return since.map { "No progress since \(Self.timeFormatter.string(from: $0))" }
        case .stopped:
            return "Changes are kept on this Mac."
        }
    }

    private static let timeFormatter: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .none
        f.timeStyle = .short
        return f
    }()
}

enum BackingCheck {
    /// prompts/191: the upload problem of each live read-write domain, by
    /// domain ID, from the App Group's upload states. A read-only or pinned
    /// domain never commits, so a stale entry for one is ignored.
    static func uploadProblems(domains: [DomainConfig],
                               states: [String: Shared.UploadState]) -> [String: UploadProblem] {
        var out: [String: UploadProblem] = [:]

        for cfg in domains where !cfg.readOnly && cfg.pinnedManifestID == nil {
            guard let st = states[cfg.id] else { continue }
            switch st.kind {
            case .failing: out[cfg.id] = .failing(since: st.since, error: st.error)
            case .slow: out[cfg.id] = .slow(since: st.since)
            case .stopped: out[cfg.id] = .stopped
            }
        }

        return out
    }

    /// - Parameters:
    ///   - domains: every configured domain.
    ///   - sources: the sources a successful `repo.sources` listed. kopia
    ///     lists a source only while it has at least one snapshot.
    ///   - snapshotIDs: manifest IDs per source, only for sources whose
    ///     `snapshot.list` succeeded. A pinned domain of a listed source
    ///     with no entry here is left unmarked.
    ///   - commitsBlocked: domain IDs whose extension blocked commits
    ///     (`Shared.commitsBlockedDomainIDs`). Only refines `.sourceMissing`.
    ///   - subpathMissing: domain IDs whose extension found the slice gone
    ///     from the latest snapshot (`Shared.subpathMissingDomainIDs`).
    ///     Applies to live subpath domains whose source is listed.
    /// - Returns: the problem for each affected domain, by domain ID.
    static func classify(domains: [DomainConfig], sources: Set<String>,
                         snapshotIDs: [String: Set<String>],
                         commitsBlocked: Set<String> = [],
                         subpathMissing: Set<String> = []) -> [String: BackingProblem] {
        var out: [String: BackingProblem] = [:]

        for cfg in domains {
            if let pinned = cfg.pinnedManifestID {
                if !sources.contains(cfg.source) {
                    out[cfg.id] = .snapshotDeleted
                } else if let ids = snapshotIDs[cfg.source], !ids.contains(pinned) {
                    out[cfg.id] = .snapshotDeleted
                }
            } else if !sources.contains(cfg.source) {
                out[cfg.id] = !cfg.readOnly && commitsBlocked.contains(cfg.id) ? .contentsRemoved : .sourceMissing
            } else if cfg.subpath?.isEmpty == false, subpathMissing.contains(cfg.id) {
                out[cfg.id] = .subpathRemoved
            }
        }

        return out
    }

    /// The sources whose snapshot lists `classify` needs: those of pinned
    /// domains whose source is still listed.
    static func sourcesNeedingSnapshots(domains: [DomainConfig], sources: Set<String>) -> Set<String> {
        Set(domains.filter { $0.pinnedManifestID != nil && sources.contains($0.source) }.map(\.source))
    }

    /// The source of a picker row's cache key: the source itself, or
    /// "source\0subpath[\0ro]" for a row attached under its source.
    static func source(ofRowKey key: String) -> String {
        String(key.split(separator: "\u{0}", maxSplits: 1, omittingEmptySubsequences: false).first ?? "")
    }

    /// prompts/176: a re-list replaces the cached snapshot rows of every
    /// source it listed, newest first, so a deleted snapshot's row goes away
    /// (its domain shows under Unavailable). A source the re-list didn't
    /// reach keeps its rows.
    static func refreshedSnapshotRows(_ cache: [String: [ManifestOut]],
                                      relisted: [String: [ManifestOut]]) -> [String: [ManifestOut]] {
        var out = cache
        for key in cache.keys {
            if let fresh = relisted[source(ofRowKey: key)] {
                out[key] = fresh.sorted { $0.startTime > $1.startTime }
            }
        }
        return out
    }
}
