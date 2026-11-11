// Enumerators (prompts/design.md §6): directory listings come from the merged
// base+store view over the FFI (dir.enumerate registers base children, so
// every item leaves Go with a stable ID). The working-set enumerator carries
// the sync anchor (= base manifest ID); real change reporting arrives with
// polling in P6.

import FileProvider

/// `NSFileProviderPage` is a system- or provider-defined opaque cursor
/// (`NSFileProviderEnumerating.h`: max 500 bytes). We encode a plain byte
/// offset into whatever array is being paged. Anything that doesn't decode
/// to exactly 8 bytes — including the system's `initialPageSortedByDate`/
/// `initialPageSortedByName` sentinels — means "start at 0" (mirrors
/// fruitbasket-example's `NSFileProviderPage(_:)`/`toInt64()`).
extension NSFileProviderPage {
    init(offset: Int) {
        self.init(withUnsafeBytes(of: Int64(offset)) { Data($0) })
    }

    func offset() -> Int {
        guard rawValue.count == MemoryLayout<Int64>.size else { return 0 }
        var v: Int64 = 0
        _ = withUnsafeMutableBytes(of: &v) { rawValue.copyBytes(to: $0) }
        return Int(v)
    }
}

/// Bounds a single `didEnumerate(_:)` call to a fixed page size, regardless
/// of how large the source array is. `dir.enumerate` (design.md §3-Q2) has
/// no server-side pageToken — the whole child list always comes back from
/// Go/the store in one round trip (cheap: local, already-registered data,
/// not a fresh repo walk) — so this slices client-side, per design.md §6's
/// "page in the Swift layer if a directory is huge", which had never been
/// implemented (prompts/073). A directory mutated between two page fetches
/// of the same enumeration could in principle see an item skipped or
/// repeated once — no worse a guarantee than the unbounded single-call
/// version had, which offered no atomicity either.
enum EnumerationPaging {
    static func page<T>(_ items: [T], from page: NSFileProviderPage, pageSize: Int) -> (chunk: ArraySlice<T>, nextPage: NSFileProviderPage?) {
        let start = min(page.offset(), items.count)
        let end = min(start + pageSize, items.count)
        let next = end < items.count ? NSFileProviderPage(offset: end) : nil
        return (items[start..<end], next)
    }

    /// Splits `items` into consecutive slices of at most `size`, for
    /// `NSFileProviderChangeObserver.didUpdate(_:)`/`didDeleteItems(_:)`,
    /// which have the same 20,000-item-per-call hard cap `didEnumerate(_:)`
    /// does (prompts/078: `WorkingSetEnumerator.enumerateChanges` crashed
    /// live on a >20,000-item change batch from a large reorganization,
    /// the same assertion prompts/073 fixed for `DirectoryEnumerator`, just
    /// on the change-feed delivery calls instead of the initial listing).
    /// Unlike `page(_:from:pageSize:)`, callers may invoke
    /// `didUpdate`/`didDeleteItems` multiple times before one
    /// `finishEnumeratingChanges` — no cursor needed.
    static func chunks<T>(_ items: [T], size: Int) -> [ArraySlice<T>] {
        guard size > 0, !items.isEmpty else { return items.isEmpty ? [] : [items[...]] }
        return stride(from: 0, to: items.count, by: size).map { items[$0..<Swift.min($0 + size, items.count)] }
    }
}

final class DirectoryEnumerator: NSObject, NSFileProviderEnumerator {
    let ext: Extension
    let container: NSFileProviderItemIdentifier

    /// Fallback when the observer doesn't supply `suggestedPageSize` (its
    /// `@optional` ObjC declaration bridges to `Int?` in Swift — genuinely
    /// absent sometimes, not a crash risk to read) and a defensive ceiling
    /// on whatever value it does supply. Both comfortably under the system's
    /// hard cap of 100x suggestedPageSize (observed live as exactly 20,000 —
    /// the crash prompts/073 fixes).
    static let defaultPageSize = 2000
    static let hardCapPageSize = 19_999

    /// One `DirectoryEnumerator` instance serves every page of one
    /// enumeration (the system calls `enumerator(for:)` once, then
    /// `enumerateItems` repeatedly against that same instance until
    /// `invalidate()`), so caching the fetched child list here — instead of
    /// re-fetching the whole thing from Go on every page — turns pagination
    /// from O(pages x directory size) back into O(directory size), and as a
    /// bonus gives every page of one enumeration a consistent snapshot
    /// (previously each page's independent refetch could in principle skip
    /// or repeat an item mutated mid-enumeration). Mutated only from
    /// `queue` below, never the global concurrent queue, since the
    /// framework's own pagination contract (sequential: wait for
    /// `finishEnumerating(upTo:)` before requesting the next page) isn't
    /// something our code enforces on its own. The session that listed them
    /// is kept too: every page gets its capabilities (prompts/146).
    private var cachedItems: (session: DomainSession, items: [FFIItem])?
    private let queue = DispatchQueue(label: "org.liqui.kopiabrowser.enumerator")

    init(ext: Extension, container: NSFileProviderItemIdentifier) {
        self.ext = ext
        self.container = container
        super.init()
    }

    func invalidate() {
        queue.async { self.cachedItems = nil }
    }

    static func pageSize(for observer: NSFileProviderEnumerationObserver) -> Int {
        resolvedSize(observer.suggestedPageSize)
    }

    /// Shared with `WorkingSetEnumerator.enumerateChanges`
    /// (`NSFileProviderChangeObserver.suggestedBatchSize` — a different
    /// property on a different protocol, same clamp/fallback logic).
    static func resolvedSize(_ suggested: Int?) -> Int {
        guard let suggested, suggested > 0 else { return defaultPageSize }
        return min(suggested, hardCapPageSize)
    }

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        extLog.info("dir.enumerateItems start container=\(self.container.rawValue, privacy: .public) offset=\(page.offset())")
        queue.async {
            do {
                let items: [FFIItem]
                let session: DomainSession
                if let cached = self.cachedItems {
                    session = cached.session
                    items = cached.items
                } else {
                    session = try self.ext.session()
                    items = try session.enumerate(container: self.container)
                    self.cachedItems = (session, items)
                }
                let (chunk, nextPage) = EnumerationPaging.page(items, from: page, pageSize: Self.pageSize(for: observer))
                if !chunk.isEmpty {
                    observer.didEnumerate(chunk.map { self.ext.makeItem($0, from: session) })
                }
                observer.finishEnumerating(upTo: nextPage)
                extLog.info("dir.enumerateItems done container=\(self.container.rawValue, privacy: .public) count=\(chunk.count) total=\(items.count) nextPage=\(nextPage != nil)")
            } catch {
                extLog.error("dir.enumerateItems failed container=\(self.container.rawValue, privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                observer.finishEnumeratingWithError(Extension.mapError(error))
            }
        }
    }

    func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
        // Changes reach fileproviderd through the working set only. No call to
        // this was found in the host's persisted log (prompts/150, 120 C), so
        // it's logged at .error, which the log store keeps longer than .info
        // (.info lines survived less than a day there), to notice one. The answer stays "no changes". Don't answer .syncAnchorExpired
        // here without a backoff: fileproviderd retries it at once (prompts/144).
        extLog.error("dir.enumerateChanges called container=\(self.container.rawValue, privacy: .public) anchorBytes=\(anchor.rawValue.count) (unexpected; answering no changes, prompts/150)")
        observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
    }
}

/// The working set is the push channel for mutable-top item churn: upload-state
/// transitions (dirty→uploading→clean, clearing the "waiting to upload" badge)
/// and rebaseToLatest's external-change fast-forward (design Q3, adds and
/// removes). Before prompts/054 it also carried the `.snapshots`
/// manifest-set folder listing; that half is gone along with `.snapshots`
/// itself. Signaling this enumerator (app Refresh, custom action, 15-min
/// timer) is what drives Finder to pick up externally-made changes.
final class WorkingSetEnumerator: NSObject, NSFileProviderEnumerator {
    let ext: Extension

    init(ext: Extension) {
        self.ext = ext
        super.init()
    }

    func invalidate() {}

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        // Nothing to seed: the working set has no first-class items of its
        // own since prompts/054 (only the change feed below).
        extLog.info("workingSet.enumerateItems")
        DispatchQueue.global().async {
            do {
                let session = try self.ext.session()
                let items = try session.workingSetBaseline()
                if !items.isEmpty {
                    observer.didEnumerate(items.map { self.ext.makeItem($0, from: session) })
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
            if Faults.anchorExpired {
                observer.finishEnumeratingWithError(NSFileProviderError(.syncAnchorExpired))
                return
            }
            do {
                // Go pages each reply to at most batchSize IDs and sets `more`
                // while changes stay pending (prompts/161; the capability
                // re-report, prompts/135, shares the page). One reply is one
                // finish, which the header calls a batch and caps at 100x the
                // suggested size. moreComing makes fileproviderd ask again
                // from this reply's anchor.
                let batchSize = DirectoryEnumerator.resolvedSize(observer.suggestedBatchSize)
                let session = try self.ext.session()
                let changes = try session.workingSetChanges(batchSize: batchSize)
                extLog.info("workingSet.changes: +\(changes.added?.count ?? 0) -\(changes.removed?.count ?? 0)\(changes.more == true ? " (more)" : "", privacy: .public) batch \(batchSize)")

                if let added = changes.added, !added.isEmpty {
                    for chunk in EnumerationPaging.chunks(added, size: batchSize) {
                        observer.didUpdate(chunk.map { self.ext.makeItem($0, from: session) })
                    }
                }

                if let removed = changes.removed, !removed.isEmpty {
                    let ids = removed.map { NSFileProviderItemIdentifier(rawValue: $0) }
                    for chunk in EnumerationPaging.chunks(ids, size: batchSize) {
                        observer.didDeleteItems(withIdentifiers: Array(chunk))
                    }
                }

                WorkingSetAnchorWatermark.handOut(changes.anchor, domain: self.ext.domain.identifier.rawValue)
                observer.finishEnumeratingChanges(
                    upTo: NSFileProviderSyncAnchor(Data(changes.anchor.utf8)), moreComing: changes.more ?? false)
                // No per-container signalEnumerator for rebase changes (044
                // had one): NSFileProviderManager.h, "When using
                // NSFileProviderReplicatedExtension, only call this method with
                // NSFileProviderWorkingSetContainerItemIdentifier. Other
                // container identifiers are ignored." The didUpdate above
                // carries each changed item with its parent, which is what
                // made 044's live check pass (prompts/147).
            } catch {
                extLog.error("workingSet.enumerateChanges failed: \(error.localizedDescription, privacy: .public)")
                observer.finishEnumeratingWithError(Extension.mapError(error))
            }
        }
    }

    /// Never an anchor behind one already handed out (invariant I5, 121 item
    /// 3, prompts/147). When the session won't open, answer the highest
    /// anchor this process has handed out for the domain, else nil; the old
    /// "0" fallback went backwards. Off the caller's thread: session() can
    /// wait about 30 s for the writer (prompts/135).
    func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
        let domainID = ext.domain.identifier.rawValue
        DispatchQueue.global().async {
            let sig: String?
            do {
                sig = WorkingSetAnchorWatermark.handOut(try self.ext.session().workingSetAnchor(), domain: domainID)
            } catch {
                sig = WorkingSetAnchorWatermark.last(domain: domainID)
                extLog.error("workingSet.currentSyncAnchor: no session (\(error.localizedDescription, privacy: .public)); answering \(sig ?? "nil", privacy: .public)")
            }
            extLog.info("workingSet.currentSyncAnchor \(sig ?? "nil", privacy: .public)")
            completionHandler(sig.map { NSFileProviderSyncAnchor(Data($0.utf8)) })
        }
    }
}

/// The highest working-set anchor this process has handed to fileproviderd,
/// per domain: the fallback for currentSyncAnchor when the session won't
/// open (prompts/147). Go's anchor is a decimal generation, persisted before
/// it is returned (session/snapshots.go bumpChangeAnchor).
enum WorkingSetAnchorWatermark {
    private static let lock = NSLock()
    private static var highest: [String: String] = [:]

    /// Records anchor as handed out for domain and returns it unchanged.
    @discardableResult
    static func handOut(_ anchor: String, domain: String) -> String {
        lock.lock()
        defer { lock.unlock() }
        if let prev = highest[domain], let p = Int64(prev), let a = Int64(anchor), a < p {
            return anchor
        }
        highest[domain] = anchor
        return anchor
    }

    static func last(domain: String) -> String? {
        lock.lock()
        defer { lock.unlock() }
        return highest[domain]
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
