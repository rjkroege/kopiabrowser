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

    var title: String {
        switch self {
        case .sourceMissing: return "Source has no snapshots in the repository"
        case .snapshotDeleted: return "Snapshot deleted from the repository"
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
        }
    }

    /// Removal can skip the 116 loss check: the domain can hold no local
    /// edits (pinned, or read-only).
    func removalNeedsLossCheck(_ config: DomainConfig) -> Bool {
        !config.readOnly && config.pinnedManifestID == nil
    }
}

enum BackingCheck {
    /// - Parameters:
    ///   - domains: every configured domain.
    ///   - sources: the sources a successful `repo.sources` listed. kopia
    ///     lists a source only while it has at least one snapshot.
    ///   - snapshotIDs: manifest IDs per source, only for sources whose
    ///     `snapshot.list` succeeded. A pinned domain of a listed source
    ///     with no entry here is left unmarked.
    /// - Returns: the problem for each affected domain, by domain ID.
    static func classify(domains: [DomainConfig], sources: Set<String>,
                         snapshotIDs: [String: Set<String>]) -> [String: BackingProblem] {
        var out: [String: BackingProblem] = [:]

        for cfg in domains {
            if let pinned = cfg.pinnedManifestID {
                if !sources.contains(cfg.source) {
                    out[cfg.id] = .snapshotDeleted
                } else if let ids = snapshotIDs[cfg.source], !ids.contains(pinned) {
                    out[cfg.id] = .snapshotDeleted
                }
            } else if !sources.contains(cfg.source) {
                out[cfg.id] = .sourceMissing
            }
        }

        return out
    }

    /// The sources whose snapshot lists `classify` needs: those of pinned
    /// domains whose source is still listed.
    static func sourcesNeedingSnapshots(domains: [DomainConfig], sources: Set<String>) -> Set<String> {
        Set(domains.filter { $0.pinnedManifestID != nil && sources.contains($0.source) }.map(\.source))
    }
}
