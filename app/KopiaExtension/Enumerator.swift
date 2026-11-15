// Enumerators (prompts/design.md §6): directory listings come from the merged
// base+store view over the FFI (dir.enumerate registers base children, so
// every item leaves Go with a stable ID). The working-set enumerator carries
// the sync anchor (= base manifest ID); real change reporting arrives with
// polling in P6.

import FileProvider

/// `NSFileProviderPage` is a system- or provider-defined opaque cursor
/// (`NSFileProviderEnumerating.h`: max 500 bytes). Ours is the last name a
/// page sent, as UTF-8 bytes after a prefix (prompts/164 decision 16; it was
/// an offset). Anything else (the system's `initialPageSortedByDate`/
/// `initialPageSortedByName`, an empty page, an offset page from an older
/// build) means "start at the beginning", which can repeat children but
/// never skips one.
extension NSFileProviderPage {
    private static let afterNamePrefix = Data("kfp-after:".utf8)
    /// Room for the prefix under the header's 500 bytes. A name is at most
    /// 255 bytes on APFS; a longer one is cut, which resumes at the cut
    /// prefix: that name is repeated, nothing skipped.
    private static let maxNameBytes = 500 - afterNamePrefix.count

    init(afterName name: String) {
        self.init(Self.afterNamePrefix + Data(name.utf8.prefix(Self.maxNameBytes)))
    }

    /// The name this page resumes after, as UTF-8 bytes, or nil to start at
    /// the beginning.
    func afterName() -> Data? {
        let prefix = Self.afterNamePrefix
        guard rawValue.count > prefix.count, rawValue.starts(with: prefix) else { return nil }
        return rawValue.dropFirst(prefix.count)
    }
}

/// Bounds a single `didEnumerate(_:)` call to a fixed page size, regardless
/// of how large the source array is. `dir.enumerate` (design.md §3-Q2) has
/// no server-side pageToken — the whole child list always comes back from
/// Go/the store in one round trip (cheap: local, already-registered data,
/// not a fresh repo walk) — so this slices client-side, per design.md §6's
/// "page in the Swift layer if a directory is huge" (prompts/073).
///
/// Pages are keyed by name (prompts/164 decision 16): `items` must be sorted
/// by `byteOrder` of their names, which are unique (one directory), and a
/// page resumes at the first name after the last one sent. A list that
/// changed between pages (a new `DirectoryEnumerator` resumed from a saved
/// page) then neither repeats nor skips a child, whatever was created or
/// deleted before the page.
enum EnumerationPaging {
    /// Names in UTF-8 byte order: Go's order (`opDirEnumerate` sorts by
    /// string bytes), and a total order on what a page stores. Swift's own
    /// String `<` compares normalized scalars, which can disagree.
    static func byteOrder(_ a: String, _ b: String) -> Bool {
        a.utf8.lexicographicallyPrecedes(b.utf8)
    }

    static func page<T>(_ items: [T], name: (T) -> String, from page: NSFileProviderPage, pageSize: Int) -> (chunk: ArraySlice<T>, nextPage: NSFileProviderPage?) {
        var start = 0
        if let after = page.afterName() {
            // First index whose name sorts after `after` (binary search).
            var hi = items.count
            while start < hi {
                let mid = (start + hi) / 2
                if after.lexicographicallyPrecedes(name(items[mid]).utf8) {
                    hi = mid
                } else {
                    start = mid + 1
                }
            }
        }
        let end = min(start + max(pageSize, 1), items.count)
        let next = end < items.count ? NSFileProviderPage(afterName: name(items[end - 1])) : nil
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
        extLog.info("dir.enumerateItems start container=\(self.container.rawValue, privacy: .public) resume=\(page.afterName() != nil)")
        queue.async {
            do {
                let items: [FFIItem]
                let session: DomainSession
                if let cached = self.cachedItems {
                    session = cached.session
                    items = cached.items
                } else {
                    session = try self.ext.session()
                    // Sorted here, not trusted from Go: Go appends a `.git`
                    // directory's sentinel after its sorted children, and name
                    // pages need the list in byteOrder (prompts/164 decision 16).
                    items = try session.enumerate(container: self.container)
                        .sorted { EnumerationPaging.byteOrder($0.name, $1.name) }
                    self.cachedItems = (session, items)
                }
                let (chunk, nextPage) = EnumerationPaging.page(items, name: \.name, from: page, pageSize: Self.pageSize(for: observer))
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
        // own since prompts/054 (only the change feed below), and the
        // starting list stays empty (prompts/164 decision 18). Logged at
        // .error so the call is kept in the persisted log (prompts/150 D).
        extLog.error("workingSet.enumerateItems called")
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
        let from = String(data: anchor.rawValue, encoding: .utf8)
        DispatchQueue.global().async {
            // Never answer .syncAnchorExpired here without a backoff:
            // fileproviderd re-enumerates and calls this again at once, with
            // no backoff of its own (prompts/144, 080 E14(e): 21,178 calls in
            // 89 s). This Debug-only fault is the only place our code returns it.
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
                let batchSize = Faults.feedBatchSize ?? DirectoryEnumerator.resolvedSize(observer.suggestedBatchSize)
                let session = try self.ext.session()
                let changes = try session.workingSetChanges(batchSize: batchSize, from: from)
                // prompts/162: a non-empty reply and its finish are logged at
                // .error (kept in a Release build), so cmd/feedloss counts
                // a reply that never finished, and Go's gap report says which
                // replies fileproviderd never got.
                let line = FeedLog.reply(changes, batchSize: batchSize, from: from)
                if let gap = changes.gap {
                    extLog.error("\(FeedLog.gap(gap), privacy: .public)")
                }
                if FeedLog.isEmpty(changes) {
                    extLog.info("\(line, privacy: .public)")
                } else {
                    extLog.error("\(line, privacy: .public)")
                    Faults.exitAfterFeedReply(changes)
                }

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
                if !FeedLog.isEmpty(changes) {
                    extLog.error("\(FeedLog.finished(changes.anchor), privacy: .public)")
                }
                // No per-container signalEnumerator for rebase changes (044
                // had one): NSFileProviderManager.h, "When using
                // NSFileProviderReplicatedExtension, only call this method with
                // NSFileProviderWorkingSetContainerItemIdentifier. Other
                // container identifiers are ignored." The didUpdate above
                // carries each changed item with its parent, which is what
                // made 044's live check pass (prompts/147).
            } catch {
                extLog.error("workingSet.enumerateChanges failed: \(error.localizedDescription, privacy: .public) from=\(from ?? "-", privacy: .public)")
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

/// The working-set feed's measurement lines (prompts/162), one place so the
/// counting tool (gokopiafp/cmd/feedloss) and its tests share the format.
/// Every non-empty reply gets a `reply` line and, once
/// finishEnumeratingChanges returns, a `finished` line, both at .error. A
/// reply line with no finished line from the same process means the Provider
/// died (or the observer call never returned) between the two.
enum FeedLog {
    static func isEmpty(_ c: DomainSession.WorkingSetChanges) -> Bool {
        (c.added?.isEmpty ?? true) && (c.removed?.isEmpty ?? true)
    }

    /// The `workingSet.changes` line (runbook §0.1), with the anchors and
    /// rebase counts appended.
    static func reply(_ c: DomainSession.WorkingSetChanges, batchSize: Int, from: String?) -> String {
        "workingSet.changes: +\(c.added?.count ?? 0) -\(c.removed?.count ?? 0)\(c.more == true ? " (more)" : "") batch \(batchSize)"
            + " anchor=\(c.anchor) from=\(from ?? "-") fromRebase=\(c.fromRebase ?? 0) rebaseMarked=\(c.rebaseMarked ?? 0)"
    }

    static func finished(_ anchor: String) -> String {
        "workingSet.finished anchor=\(anchor)"
    }

    /// W2 when the lost reply carried no rebase change, "W2 W3" when it did.
    static func gap(_ g: FeedGap) -> String {
        if g.ahead == true {
            return "FEED GAP ahead from=\(g.from) built=\(g.built)"
        }
        return "FEED GAP \(g.fromRebase > 0 ? "W2 W3" : "W2") from=\(g.from) built=\(g.built)"
            + " lost +\(g.updated) -\(g.removed) fromRebase=\(g.fromRebase)"
    }

    static func lostAtCrash(_ l: FeedLoss) -> String {
        "FEED LOST AT CRASH \(l.fromRebase > 0 ? "W3" : "pending") +\(l.updated) -\(l.removed) fromRebase=\(l.fromRebase)"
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
