// Enumerators (prompts/design.md §6): directory listings come from the merged
// base+store view over the FFI (dir.enumerate registers base children, so
// every item leaves Go with a stable ID). The working-set enumerator carries
// the sync anchor (= base manifest ID); real change reporting arrives with
// polling in P6.

import FileProvider

final class DirectoryEnumerator: NSObject, NSFileProviderEnumerator {
    let ext: Extension
    let container: NSFileProviderItemIdentifier

    init(ext: Extension, container: NSFileProviderItemIdentifier) {
        self.ext = ext
        self.container = container
        super.init()
    }

    func invalidate() {}

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        extLog.info("dir.enumerateItems start container=\(self.container.rawValue, privacy: .public)")
        DispatchQueue.global().async {
            do {
                let items = try self.ext.session().enumerate(container: self.container)
                if !items.isEmpty {
                    observer.didEnumerate(items.map(self.ext.makeItem))
                }
                observer.finishEnumerating(upTo: nil)
                extLog.info("dir.enumerateItems done container=\(self.container.rawValue, privacy: .public) count=\(items.count)")
            } catch {
                extLog.error("dir.enumerateItems failed container=\(self.container.rawValue, privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                observer.finishEnumeratingWithError(Extension.mapError(error))
            }
        }
    }

    func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
        // no external-change detection yet (P6): report no changes
        extLog.info("dir.enumerateChanges container=\(self.container.rawValue, privacy: .public) (no-op, P6)")
        observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
    }
}

/// The working set is the change channel for the `.snapshots/` history tree
/// (design Q4): when the source's manifest set changes (a new snapshot, or
/// thinning removing one), enumerateChanges reports the added folder items and
/// the removed folder item IDs, with a sync anchor that is a fingerprint of
/// the manifest set. Signaling this enumerator (app Refresh, custom action,
/// 15-min timer) is what drives Finder to add/remove the timestamped folders.
final class WorkingSetEnumerator: NSObject, NSFileProviderEnumerator {
    let ext: Extension

    init(ext: Extension) {
        self.ext = ext
        super.init()
    }

    func invalidate() {}

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        // The working set holds the `.snapshots` folders so the system can
        // track their comings and goings; recording this as the reported
        // baseline aligns the change feed with the system's view.
        extLog.info("workingSet.enumerateItems")
        DispatchQueue.global().async {
            do {
                let items = try self.ext.session().snapshotBaseline()
                if !items.isEmpty {
                    observer.didEnumerate(items.map(self.ext.makeItem))
                }
                observer.finishEnumerating(upTo: nil)
            } catch {
                observer.finishEnumeratingWithError(Extension.mapError(error))
            }
        }
    }

    func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
        extLog.info("workingSet.enumerateChanges")
        DispatchQueue.global().async {
            do {
                let changes = try self.ext.session().snapshotChanges()
                extLog.info("workingSet.changes: prev=\(changes.prevCount) live=\(changes.liveCount) +\(changes.added?.count ?? 0) -\(changes.removed?.count ?? 0)")

                if let added = changes.added, !added.isEmpty {
                    observer.didUpdate(added.map(self.ext.makeItem))
                }

                if let removed = changes.removed, !removed.isEmpty {
                    observer.didDeleteItems(withIdentifiers: removed.map { NSFileProviderItemIdentifier(rawValue: $0) })
                }

                observer.finishEnumeratingChanges(
                    upTo: NSFileProviderSyncAnchor(Data(changes.anchor.utf8)), moreComing: false)

                // Externally-added/removed/updated content lands in store.bbolt via
                // rebaseToLatest above, but FileProvider only re-lists a container
                // once told to: signal each directory whose listing changed so it
                // actually shows up live, not just after a restart
                // (prompts/044-rebase-does-not-signal-live-enumerator.md).
                if let touched = changes.touchedContainers, !touched.isEmpty {
                    extLog.info("workingSet.changes: signaling \(touched.count) touched container(s)")
                    for id in touched {
                        NSFileProviderManager(for: self.ext.domain)?
                            .signalEnumerator(for: DomainSession.fpID(id)) { error in
                                if let error {
                                    extLog.error("signal container \(id, privacy: .public): \(error.localizedDescription, privacy: .public)")
                                }
                            }
                    }
                }
            } catch {
                extLog.error("workingSet.enumerateChanges failed: \(error.localizedDescription, privacy: .public)")
                observer.finishEnumeratingWithError(Extension.mapError(error))
            }
        }
    }

    func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
        let sig = (try? ext.session().snapshotAnchor()) ?? "0"
        extLog.info("workingSet.currentSyncAnchor \(sig, privacy: .public)")
        completionHandler(NSFileProviderSyncAnchor(Data(sig.utf8)))
    }
}

final class EmptyEnumerator: NSObject, NSFileProviderEnumerator {
    func invalidate() {}

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        observer.finishEnumerating(upTo: nil)
    }

    func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
        observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
    }
}
