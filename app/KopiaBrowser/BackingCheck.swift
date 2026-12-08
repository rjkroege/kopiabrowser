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

/// prompts/191: why a mounted domain's edits aren't reaching the repository.
/// Not a backing problem: the domain stays in its row, with a note (and,
/// for a failure, a button to try again).
enum UploadProblem: Equatable {
    /// The KopiaWriter reports no network. `unsavedEdits`: this read-write
    /// domain has edits waiting for it.
    case offline(unsavedEdits: Bool)
    /// A read-write domain's commits failed with the network up until Go
    /// gave up retrying.
    case commitFailing(since: Date?, error: String)

    static let offlineEditsMessage = "No network. Changes are saved on this Mac and KopiaBrowser will upload them when the network is back."
    static let offlineReadsMessage = "No network. Files not yet downloaded can't be opened until the network is back."
    static let retryButtonTitle = "Network should be fixed, please try again"

    /// The warning for `.commitFailing`: "Changes not saved to the
    /// repository since HH:MM: <error>".
    static func failingMessage(since: Date?, error: String) -> String {
        let when = since.map { " since \(timeFormatter.string(from: $0))" } ?? ""
        return "Changes not saved to the repository\(when): \(error)"
    }

    private static let timeFormatter: DateFormatter = {
        let f = DateFormatter()
        f.dateStyle = .none
        f.timeStyle = .short
        return f
    }()
}

enum BackingCheck {
    /// prompts/191: the upload note for each domain, by domain ID.
    ///
    /// - With no network every domain gets `.offline`; only a read-write
    ///   one can have unsaved edits.
    /// - Otherwise a live read-write domain in `commitFailing` (Go gave up
    ///   retrying) gets `.commitFailing`. A read-only or pinned domain never
    ///   commits, so a stale entry for one is ignored.
    static func uploadProblems(domains: [DomainConfig],
                               commitFailing: [String: Shared.CommitFailing],
                               waitingOffline: Set<String>,
                               networkUnavailable: Bool) -> [String: UploadProblem] {
        var out: [String: UploadProblem] = [:]

        for cfg in domains {
            let readWrite = !cfg.readOnly && cfg.pinnedManifestID == nil
            if networkUnavailable {
                out[cfg.id] = .offline(unsavedEdits: readWrite && waitingOffline.contains(cfg.id))
            } else if readWrite, let f = commitFailing[cfg.id] {
                out[cfg.id] = .commitFailing(since: f.since, error: f.error)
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
