// One open FFI session per FileProvider domain: resolves the domain's
// configuration (app-group defaults), the repository password (shared
// Keychain), opens the repo through libkopiafp, and owns the item-ID mapping
// between FileProvider identifiers and store item IDs.

import FileProvider
import Foundation
import os

let extLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "extension")

public struct DirEnumerateArgs: Encodable {
    let itemID: String
}

public struct ItemsResult: Decodable {
    let items: [FFIItem]
}

public struct ItemResult: Decodable {
    let item: FFIItem
}

/// item.create's answer to a reimport (`.mayAlreadyExist`): no item when a
/// file sent without contents matches nothing (prompts/154). `reimport`
/// says how a reimport was handled ("matched", "none" or "created"); nil
/// for a plain create. Go's own log is off in Release, so Swift logs it.
struct OptionalItemResult: Decodable {
    let item: FFIItem?
    let reimport: String?
}

/// `hierarchy.evictable`'s response (prompts/076): store item IDs under
/// the requested root, split by `gokopiafp/session/ops.go`'s
/// `opHierarchyEvictable` into files safe to attempt `evictItem` on
/// (`candidates`) versus dirty files pre-filtered out entirely
/// (`skippedDirty`) — see that op's doc comment for why the split happens
/// in Go rather than per-item in Swift.
public struct HierarchyEvictableResult: Decodable {
    let candidates: [String]
    let skippedDirty: [String]
}

public struct PollResult: Decodable {
    let added: [String]
    let removed: [String]
    let count: Int
    let changed: Bool

    enum CodingKeys: String, CodingKey { case added, removed, count, changed }

    // Tolerate a null or missing added/removed (an empty poll): decode them as
    // absent → empty, rather than failing the whole response.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        added = try c.decodeIfPresent([String].self, forKey: .added) ?? []
        removed = try c.decodeIfPresent([String].self, forKey: .removed) ?? []
        count = try c.decode(Int.self, forKey: .count)
        changed = try c.decode(Bool.self, forKey: .changed)
    }
}

final class DomainSession {
    let handle: UInt64
    let baseManifest: String
    let config: DomainConfig
    /// config.readOnly, or true when the KopiaWriter isn't available: without
    /// the writer every mount is read-only (prompts/124).
    let readOnly: Bool
    /// Where every call of this session goes: the KopiaWriter it was opened
    /// through, or nil for in-process. Fixed at open, so a session never
    /// splits across processes when KopiaFFI.transport changes (prompts/135).
    let transport: KopiaTransport?
    /// Opened through the KopiaWriter rather than in-process.
    var viaWriter: Bool { transport != nil }
    /// The items were last reported in the other mode (r/o vs r/w), so
    /// fileproviderd holds stale capabilities until the working-set feed
    /// re-reports them (prompts/135). The opener signals the working set.
    let capsResync: Bool
    /// The working-set feed owes fileproviderd changes from before this
    /// Provider (prompts/160): the opener signals the working set.
    let pendingChanges: Bool
    /// What the previous session owed fileproviderd when it died without a
    /// close (prompts/162, measurement only): the opener logs it.
    let feedLostAtCrash: FeedLoss?

    var isReadOnly: Bool { readOnly }
    /// Non-nil for a session pinned to one historical manifest (prompts/054's
    /// "Restore from…") — its view never changes, so callers skip the
    /// external-change poll timer for it (Extension.swift).
    var isPinned: Bool { config.pinnedManifestID != nil }

    /// Configured r/w but open read-only because the KopiaWriter didn't
    /// answer (prompts/135). The Provider keeps trying the writer while such
    /// a session is open, and reopens it through the writer when it answers.
    var isForcedReadOnly: Bool {
        Self.isForcedReadOnly(configReadOnly: config.readOnly, pinned: isPinned,
                              readOnly: readOnly, viaWriter: viaWriter)
    }

    /// isForcedReadOnly's rule. A configured-r/o or pinned domain is r/o
    /// anyway: it has no reason to move to the writer.
    static func isForcedReadOnly(configReadOnly: Bool, pinned: Bool, readOnly: Bool, viaWriter: Bool) -> Bool {
        readOnly && !configReadOnly && !pinned && !viaWriter
    }

    /// Whether opening a session for `config` should wait for the KopiaWriter
    /// (WriterRetryPolicy) before falling back to in-process r/o.
    static func wantsWriter(_ config: DomainConfig?) -> Bool {
        guard let config else { return false }
        return !config.readOnly && config.pinnedManifestID == nil
    }

    private init(handle: UInt64, baseManifest: String, config: DomainConfig, readOnly: Bool, capsResync: Bool,
                 pendingChanges: Bool, feedLostAtCrash: FeedLoss? = nil, transport: KopiaTransport?) {
        self.handle = handle
        self.baseManifest = baseManifest
        self.config = config
        self.readOnly = readOnly
        self.capsResync = capsResync
        self.pendingChanges = pendingChanges
        self.feedLostAtCrash = feedLostAtCrash
        self.transport = transport
    }

    /// FileProvider identifier ↔ store item ID mapping. The store root has
    /// the fixed ID "root".
    static func storeID(_ identifier: NSFileProviderItemIdentifier) -> String {
        identifier == .rootContainer ? "root" : identifier.rawValue
    }

    static func fpID(_ storeID: String) -> NSFileProviderItemIdentifier {
        storeID == "root" ? .rootContainer : NSFileProviderItemIdentifier(storeID)
    }

    /// Sets the picker's backing flags from repo.open's answer (prompts/188).
    /// The events that set them (source.missing / source.restored /
    /// commit.blocked, Extension.handleGoEvent) reach no one while no
    /// Provider holds the writer session, so every open re-reads the state.
    /// nil (an answer without the field) leaves the flag as it is.
    static func applyBackingState(domainID: String, subpathMissing: Bool?, commitsBlocked: Bool?) {
        if let missing = subpathMissing, missing != Shared.subpathMissingDomainIDs.contains(domainID) {
            extLog.info("repo.open: subpath missing \(missing) for \(domainID, privacy: .public) (was not reported by an event)")
            Shared.setSubpathMissing(domainID, missing)
        }
        if let blocked = commitsBlocked, blocked != Shared.commitsBlockedDomainIDs.contains(domainID) {
            extLog.info("repo.open: commits blocked \(blocked) for \(domainID, privacy: .public) (was not reported by an event)")
            Shared.setCommitsBlocked(domainID, blocked)
        }
    }

    /// prompts/191: sets the app's upload state from repo.open's answer:
    /// failing or stopped, and null clears either. A slow commit is left as
    /// it is: it is running in the writer, which reports its end. The events
    /// that set the state may have gone to no Provider.
    static func applyCommitFailing(domainID: String, _ failing: CommitFailureOut?) {
        let current = Shared.uploadStates[domainID]
        let state = failing?.uploadState
        if state == nil, current?.kind == .slow { return }
        if current?.kind.rawValue != state {
            extLog.info("repo.open: upload state \(state ?? "ok", privacy: .public) for \(domainID, privacy: .public)")
        }
        Shared.setUploadState(domainID, state: state, since: failing?.since, error: failing?.error)
    }

    static func open(domain: NSFileProviderDomain) throws -> DomainSession {
        guard let config = DomainConfig.find(id: domain.identifier.rawValue) else {
            extLog.error("no DomainConfig for domain \(domain.identifier.rawValue, privacy: .public)")
            throw NSFileProviderError(.notAuthenticated)
        }

        guard let stateDir = Shared.stateDir(for: config.id) else {
            throw NSFileProviderError(.providerNotFound)
        }

        try FileManager.default.createDirectory(at: stateDir, withIntermediateDirectories: true)

        // prompts/124: r/w only through the KopiaWriter, which reads the
        // repository record from the Keychain itself. In-process, the
        // connection comes from the Keychain and is passed to the Go side in
        // memory: there is no config file (prompts/095, 096).
        // Unit tests drive r/w sessions in-process, as before the writer.
        // Read once: the session keeps this transport for its whole life.
        let transport = KopiaFFI.transport
        let readOnly = config.readOnly || !(transport != nil || Shared.isRunningTests)
        let args: RepoOpenArgs
        if transport != nil {
            args = RepoOpenArgs(writerInjectedSource: config.source, stateDir: stateDir.path,
                                readOnly: readOnly, manifestID: config.pinnedManifestID, subpath: config.subpath)
        } else {
            guard let spec = RepositoryStore.openSpec() else {
                extLog.error("no repository connection in the keychain — connect a repository in the app first")
                throw NSFileProviderError(.notAuthenticated)
            }
            if readOnly && !config.readOnly {
                extLog.info("writer not available: mounting \(config.displayName, privacy: .public) read-only")
            }
            args = RepoOpenArgs(config: spec.config, password: spec.password, source: config.source,
                                stateDir: stateDir.path, readOnly: readOnly,
                                manifestID: config.pinnedManifestID, subpath: config.subpath)
        }

        let result: RepoOpenResult
        do {
            result = try KopiaFFI.call(op: "repo.open", via: transport, args: args)
        } catch {
            // Log the underlying open failure (bad password, unreachable
            // backend, unregistered storage type, …) to our subsystem so
            // tools/diagnose.sh can surface it; the framework only shows a
            // truncated string in Finder. Password is never logged.
            extLog.error("repo.open failed for \(config.displayName, privacy: .public) source \(config.source, privacy: .public): \(error.localizedDescription, privacy: .public)")
            throw error
        }

        extLog.info("opened domain \(config.displayName, privacy: .public) handle \(result.handle) base \(result.baseManifest, privacy: .public)")
        applyBackingState(domainID: config.id, subpathMissing: result.subpathMissing,
                          commitsBlocked: result.commitsBlocked)
        applyCommitFailing(domainID: config.id, result.commitFailing)

        return DomainSession(handle: result.handle, baseManifest: result.baseManifest, config: config,
                             readOnly: readOnly, capsResync: result.capsResync ?? false,
                             pendingChanges: result.pendingChanges ?? false,
                             feedLostAtCrash: result.feedLostAtCrash, transport: transport)
    }

    func close() {
        try? KopiaFFI.callVoid(op: "repo.close", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
    }

    /// Let go of a KopiaWriter session without closing it (prompts/156):
    /// it keeps its store, connection and debounce, and the next Provider
    /// adopts it. The writer closes it on domain removal, on exit, or after
    /// 30 min with no Provider and nothing to commit.
    func detach() {
        try? KopiaFFI.callVoid(op: "repo.detach", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
    }

    /// What the Provider's invalidate() does with its session: detach a
    /// writer session, close an in-process one (its store is in this
    /// process, which is about to exit).
    func release() {
        if viaWriter { detach() } else { close() }
    }

    func item(identifier: NSFileProviderItemIdentifier) throws -> FFIItem {
        let result: ItemResult = try KopiaFFI.call(
            op: "item.get", handle: handle, via: transport,
            args: ["itemID": Self.storeID(identifier)])

        return result.item
    }

    func enumerate(container: NSFileProviderItemIdentifier) throws -> [FFIItem] {
        let result: ItemsResult = try KopiaFFI.call(
            op: "dir.enumerate", handle: handle, via: transport,
            args: DirEnumerateArgs(itemID: Self.storeID(container)))

        return result.items
    }

    /// prompts/076: the recursive-descendant listing behind the
    /// `EvictHierarchy` custom action (Extension.swift). One round trip
    /// for a whole subtree — `gokopiafp/session/ops.go`'s
    /// `opHierarchyEvictable` walks `Store.ChildrenOf` entirely in Go, not
    /// via N `dir.enumerate` calls — returning candidate item IDs already
    /// pre-filtered to exclude dirty (un-snapshotted) files.
    func evictableDescendants(of identifier: NSFileProviderItemIdentifier) throws -> HierarchyEvictableResult {
        try KopiaFFI.call(
            op: "hierarchy.evictable", handle: handle, via: transport,
            args: DirEnumerateArgs(itemID: Self.storeID(identifier)))
    }

    /// `debug.subtree`'s response (prompts/151): every registered item under
    /// a root, with its path relative to the root, built as `item.get` builds
    /// it. Read-only; backs the "Audit Subtree" custom action.
    struct SubtreeResult: Decodable {
        struct Entry: Decodable {
            let path: String
            let item: FFIItem
        }

        let rootPath: String
        let items: [Entry]
        let truncated: Bool
    }

    func subtree(of identifier: NSFileProviderItemIdentifier) throws -> SubtreeResult {
        try KopiaFFI.call(
            op: "debug.subtree", handle: handle, via: transport,
            args: DirEnumerateArgs(itemID: Self.storeID(identifier)))
    }

    struct PrefetchEvictArgs: Encodable {
        let itemIDs: [String]
    }

    /// prompts/076's second half, added 2026-09-14 after live use showed a
    /// bulk eviction reclaimed far less disk than expected: `evictItem`
    /// only frees the FileProvider-managed materialized copy. It has no
    /// knowledge of `gokopiafp`'s own separate prefetch cache
    /// (prompts/018), which can independently hold a large resident copy
    /// of the same content. Called once per root, after `evictItem`'s
    /// completion handlers report which candidates actually succeeded.
    func evictFromPrefetchCache(itemIDs: [String]) throws {
        guard !itemIDs.isEmpty else { return }
        try KopiaFFI.callVoid(op: "prefetch.evict", handle: handle, via: transport, args: PrefetchEvictArgs(itemIDs: itemIDs))
    }

    /// Re-list the source's snapshots and report what changed (design Q4).
    @discardableResult
    func poll() throws -> PollResult {
        try KopiaFFI.call(op: "repo.poll", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
    }

    // MARK: mutations (design §7)

    struct CreateArgs: Encodable {
        let parentID: String
        let name: String
        let type: String // "f", "d", or "s"
        var contentPath: String?
        var modTime: Date?
        var symlinkTarget: String?
        var packageType: String?
        /// Extended attributes from the template (prompts/112).
        var xattrs: [String: Data]?
        /// The owner's rwx bits from the template's fileSystemFlags; Go
        /// derives the group/other bits (prompts/111).
        var userMode: UInt32?
        /// createItem's `.mayAlreadyExist`: Go first matches the item to the
        /// record it may already be (prompts/164 decision 6). size is the
        /// template's documentSize, for a file sent without contents.
        var mayAlreadyExist: Bool?
        var size: Int64?
    }

    struct ModifyArgs: Encodable {
        let itemID: String
        var contentPath: String?
        var newName: String?
        var newParentID: String?
        var modTime: Date?
        var packageType: String?
        /// Replaces the whole set when present (an empty dictionary clears it).
        var xattrs: [String: Data]?
        /// Replaces only the owner's rwx bits; Go keeps group/other.
        var userMode: UInt32?
    }

    func createItem(_ args: CreateArgs) throws -> FFIItem {
        guard let item = try createOrMatchItem(args).item else {
            throw KopiaFFI.FFIError(code: "op-failed", message: "item.create answered no item")
        }
        return item
    }

    /// item.create, where a reimport (`mayAlreadyExist`) of a file without
    /// contents that matches nothing answers no item (prompts/154).
    func createOrMatchItem(_ args: CreateArgs) throws -> OptionalItemResult {
        var args = args
        let staged = try args.contentPath.map(stageContent)
        defer { staged.map(unstage) }
        if let staged { args.contentPath = staged }

        return try KopiaFFI.call(op: "item.create", handle: handle, via: transport, args: args)
    }

    func modifyItem(_ args: ModifyArgs) throws -> FFIItem {
        var args = args
        let staged = try args.contentPath.map(stageContent)
        defer { staged.map(unstage) }
        if let staged { args.contentPath = staged }

        let r: ItemResult = try KopiaFFI.call(op: "item.modify", handle: handle, via: transport, args: args)
        return r.item
    }

    /// With the writer, FileProvider's temp file is cloned into the App Group
    /// container, where the sandboxed writer can read it; Go copies it into
    /// the store's delta area before the call returns.
    private func stageContent(_ path: String) throws -> String {
        viaWriter ? try WriterClient.stageForWriter(path) : path
    }

    private func unstage(_ staged: String) {
        guard viaWriter else { return }
        try? FileManager.default.removeItem(atPath: staged)
    }

    struct DeleteArgs: Encodable {
        let itemID: String
        var recursive: Bool = false
        /// The content version fileproviderd deletes (baseVersion); nil or
        /// empty is not checked. Out of date → "refused" (prompts/164
        /// decision 8).
        var baseVersion: String?
    }

    func deleteItem(_ itemID: String, recursive: Bool, baseVersion: String? = nil) throws {
        try KopiaFFI.callVoid(op: "item.delete", handle: handle, via: transport,
                              args: DeleteArgs(itemID: itemID, recursive: recursive, baseVersion: baseVersion))
    }

    /// history.putback.resolve's {dirPath, dirEntry} response — dirEntry
    /// travels as an opaque JSON string (gokopiafp/session/putback.go), never
    /// decoded here, only carried across the process boundary to the sibling
    /// domain's own process (prompts/064 direction 7).
    struct PutBackResolution: Decodable {
        let dirPath: String
        let dirEntry: String
    }

    /// Resolves an item in this (pinned, read-only) session to the relative
    /// path and DirEntry a sibling read-write domain's own process would need
    /// to graft it ("Put Back" custom action, prompts/054). Does not touch
    /// the sibling at all — see Extension.swift's PutBack case, which carries
    /// the result to that domain's own process via
    /// NSFileProviderServicing/getService and calls putBackAccept there.
    func putBackResolve(_ itemID: String) throws -> PutBackResolution {
        try KopiaFFI.call(op: "history.putback.resolve", handle: handle, via: transport, args: ["itemID": itemID])
    }

    struct PutBackAcceptArgs: Encodable {
        let dirPath: String
        let dirEntry: String
    }

    /// Grafts a DirEntry — resolved by another (pinned) session's
    /// putBackResolve, possibly in a different OS process — into THIS
    /// session's own mutable top at dirPath. Only ever called against a
    /// session already open in this process (the XPC-exported
    /// PutBackReceiver in PutBackService.swift), never across a handle
    /// belonging to another session.
    func putBackAccept(dirPath: String, dirEntry: String) throws -> FFIItem {
        let r: ItemResult = try KopiaFFI.call(
            op: "history.putback.accept", handle: handle, via: transport,
            args: PutBackAcceptArgs(dirPath: dirPath, dirEntry: dirEntry))
        return r.item
    }

    struct SnapshotResult: Decodable {
        struct Manifest: Decodable { let id: String }
        let manifest: Manifest
    }

    @discardableResult
    func snapshotNow() throws -> String {
        let r: SnapshotResult = try KopiaFFI.call(
            op: "snapshot.create", handle: handle, via: transport, args: ["trigger": "manual"])
        return r.manifest.id
    }

    struct StopResult: Decodable { let dirty: Int }

    /// prompts/191: the app's "Stop trying for now?": Go ends a running
    /// commit and commits nothing on its own until a manual commit or the
    /// network coming back. Returns the number of items left unsaved.
    @discardableResult
    func stopUploads() throws -> Int {
        let r: StopResult = try KopiaFFI.call(op: "snapshot.stop", handle: handle, via: transport, args: [String: String]())
        return r.dirty
    }

    struct WorkingSetAnchor: Decodable { let anchor: String }
    struct WorkingSetChanges: Decodable {
        let added: [FFIItem]?
        let removed: [String]?
        let anchor: String
        /// More batches of a capability re-report follow (prompts/135):
        /// finish with moreComing so fileproviderd asks again right away.
        let more: Bool?
        /// prompts/162 (measurement only): the request came from an anchor
        /// other than the newest one built, so the replies after it were lost.
        let gap: FeedGap?
        /// IDs a rebase marked since the last reply.
        let rebaseMarked: Int?
        /// How many of this reply's IDs a rebase marked.
        let fromRebase: Int?
    }

    /// Working-set sync anchor: a generation counter that only advances when
    /// there is pending item churn to report (upload-state transitions,
    /// rebase-driven adds/removes — prompts/054 dropped the
    /// `.snapshots` manifest-set anchor this used to be).
    func workingSetAnchor() throws -> String {
        let r: WorkingSetAnchor = try KopiaFFI.call(op: "workingset.anchor", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
        return r.anchor
    }

    /// The working set's initial item baseline — always empty (prompts/054:
    /// there is no more `.snapshots` folder set to seed).
    func workingSetBaseline() throws -> [FFIItem] {
        let r: ItemsResult = try KopiaFFI.call(op: "workingset.baseline", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
        return r.items
    }

    struct WorkingSetChangesArgs: Encodable {
        /// The change observer's suggestedBatchSize, resolved
        /// (DirectoryEnumerator.resolvedSize). Bounds a capability re-report
        /// batch; Go falls back to 1000 without it (prompts/135).
        let batchSize: Int
        /// The anchor fileproviderd asks from; Go reports a gap when it is
        /// behind the newest one built (prompts/162).
        let from: String?
    }

    /// Working-set change feed: pending upload-state transitions and
    /// rebase-driven additions/removals.
    func workingSetChanges(batchSize: Int, from: String? = nil) throws -> WorkingSetChanges {
        try KopiaFFI.call(op: "workingset.changes", handle: handle, via: transport,
                          args: WorkingSetChangesArgs(batchSize: batchSize, from: from))
    }

    /// Lists snapshot manifests for `source` (defaults to this session's own
    /// source) — the data source for the repository picker's snapshot tree
    /// (prompts/054's "Restore from…").
    func listSnapshots(source: String? = nil) throws -> [ManifestOut] {
        let r: SnapshotListResult
        if let source {
            r = try KopiaFFI.call(op: "snapshot.list", handle: handle, via: transport, args: ["source": source])
        } else {
            r = try KopiaFFI.call(op: "snapshot.list", handle: handle, via: transport, args: nil as KopiaFFI.Nothing?)
        }
        return r.manifests
    }

    /// Reads [offset, offset+length) into the file at url (which must exist)
    /// at the same offset. Returns the number of bytes actually read.
    func read(itemID: String, offset: Int64, length: Int64, into url: URL, progress: Progress) throws -> Int64 {
        let fh = try FileHandle(forWritingTo: url)
        defer { try? fh.close() }

        let chunkSize = 4 << 20
        var buf = [UInt8](repeating: 0, count: chunkSize)
        var done: Int64 = 0

        while done < length {
            if progress.isCancelled {
                throw CocoaError(.userCancelled)
            }

            let want = Int(min(Int64(chunkSize), length - done))

            let n = try buf.withUnsafeMutableBytes { raw in
                try KopiaFFI.read(via: transport, handle: handle, itemID: itemID, offset: offset + done,
                                  into: UnsafeMutableRawBufferPointer(rebasing: raw[0..<want]))
            }

            if n == 0 {
                break // EOF
            }

            try fh.seek(toOffset: UInt64(offset + done))
            try fh.write(contentsOf: buf[0..<n])
            done += Int64(n)
            progress.completedUnitCount = done
        }

        return done
    }

    /// Ensures [offset, offset+length) of a clean item's content is resident
    /// in the prefetch cache's sparse file (prompts/018-prefetch-cache.md),
    /// growing or creating a region as needed, and returns the cache file
    /// path plus the *whole* covering region — deliberately generous, so the
    /// caller can report more than was asked and cut down future round trips.
    /// Dirty items are rejected Go-side (CodeUnimplemented); callers should
    /// only reach this for clean file items.
    ///
    /// Go clones the sparse file into a fresh scratch URL (returned as `url`)
    /// before it returns, for the FileProvider completion handler. Same-volume
    /// APFS clones are cheap regardless of size, and the pattern Apple DTS
    /// recommends for handing out repeated views of a file that's still being
    /// filled in (cited in prompts/018-prefetch-cache.md). Cloning Go-side,
    /// while the cache entry is held, lets the byte cap (prompts/132) evict
    /// the entry right after without racing this caller. The destination must
    /// not exist, so this doesn't use makeScratchFile (which pre-creates one).
    ///
    /// The sandboxed writer can't create files in FileProvider's temp dir, so
    /// with the writer Go clones into the App Group container and this moves
    /// the clone over (a rename: both are on the Data volume).
    ///
    /// `alignment`: see ContentEnsureArgs (fetchPartialContents passes it).
    /// `requestID`: cancellable with cancelRequest (prompts/190).
    func ensureMaterialized(itemID: String, offset: Int64, length: Int64, alignment: Int64? = nil,
                            requestID: String? = nil,
                            domain: NSFileProviderDomain) throws -> (region: ContentEnsureResult, url: URL) {
        let dest = scratchDirectory(domain: domain).appendingPathComponent(UUID().uuidString)
        let region: ContentEnsureResult = try writeForProvider(at: dest) { target in
            try KopiaFFI.call(op: "content.ensure", handle: handle, requestID: requestID, via: transport,
                              args: ContentEnsureArgs(itemID: itemID, offset: offset, length: length,
                                                      alignment: alignment, destPath: target))
        }
        return (region, dest)
    }

    /// Cancels the call sent with `requestID` (prompts/190): Go cancels its
    /// context, and package.materialize / content.ensure stop and remove
    /// what they wrote. Sent where the session lives (the writer or
    /// in-process). Never call it on the thread blocked on that call.
    func cancelRequest(_ requestID: String) {
        do {
            try KopiaFFI.callVoid(op: "request.cancel", via: transport, args: ["requestId": requestID])
        } catch {
            extLog.error("request.cancel \(requestID, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    /// Runs `op` with a path for Go to create a file or directory tree at,
    /// and leaves the result at `dest`. In-process that is `dest` itself.
    /// The sandboxed writer can't write FileProvider's temp dir (prompts/132,
    /// 139), so with the writer Go writes into the App Group container and
    /// this moves the result over (a rename: both are on the Data volume);
    /// on failure it removes whatever Go left there.
    private func writeForProvider<R>(at dest: URL, _ op: (String) throws -> R) throws -> R {
        guard viaWriter else { return try op(dest.path) }

        let target = try WriterClient.outgoingPath()
        do {
            let r = try op(target)
            try FileManager.default.moveItem(atPath: target, toPath: dest.path)
            return r
        } catch {
            try? FileManager.default.removeItem(atPath: target)
            throw error
        }
    }

    private func scratchDirectory(domain: NSFileProviderDomain) -> URL {
        if let manager = NSFileProviderManager(for: domain),
           let tmp = try? manager.temporaryDirectoryURL() {
            return tmp
        }

        return FileManager.default.temporaryDirectory
    }

    /// Writes a package's whole tree into a fresh scratch directory for a
    /// fetchContents completion handler (prompts/074). Through the writer,
    /// via the App Group container like ensureMaterialized (prompts/139).
    /// `requestID`: cancellable with cancelRequest (prompts/190).
    func materializePackage(itemID: String, requestID: String? = nil, domain: NSFileProviderDomain) throws -> URL {
        struct Args: Encodable { let itemID: String; let destPath: String }

        let url = scratchDirectory(domain: domain).appendingPathComponent(UUID().uuidString)
        let _: ItemResult = try writeForProvider(at: url) { target in
            try KopiaFFI.call(op: "package.materialize", handle: handle, requestID: requestID, via: transport,
                              args: Args(itemID: itemID, destPath: target))
        }

        return url
    }

    /// A scratch file suitable for handing to FileProvider completion
    /// handlers (same volume as the user-visible tree).
    func makeScratchFile(domain: NSFileProviderDomain) throws -> URL {
        let url = scratchDirectory(domain: domain).appendingPathComponent(UUID().uuidString)
        FileManager.default.createFile(atPath: url.path, contents: nil)

        return url
    }
}
