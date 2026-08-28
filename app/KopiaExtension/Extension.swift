// The NSFileProviderReplicatedExtension implementation (prompts/design.md §3, §6).
// P5 scope: full read-only browsing — items, enumeration, whole-file
// fetches, and ranged fetches via NSFileProviderPartialContentFetching so
// large media assets never fully materialize for previews (Q6). Mutations
// arrive in P7.

import FileProvider
import Foundation

/// Poll cadence for externally-created/thinned snapshots (design Q4).
private let pollInterval: TimeInterval = 15 * 60

public class Extension: NSObject, NSFileProviderReplicatedExtension, NSFileProviderPartialContentFetching, NSFileProviderCustomAction, NSFileProviderServicing {
    let domain: NSFileProviderDomain
    private let queue = DispatchQueue(label: "org.liqui.kopiabrowser.extension", attributes: .concurrent)

    private let sessionLock = NSLock()
    private var cachedSession: DomainSession?
    private var pollTimer: DispatchSourceTimer?

    // Cross-domain Put Back's process boundary (prompts/064 direction 7,
    // PutBackService.swift): created once and retained for this instance's
    // whole lifetime, not per-request, since the XPC listener it owns must
    // outlive any one supportedServiceSources call.
    private lazy var putBackService = PutBackServiceSource(ext: self)

    public required init(domain: NSFileProviderDomain) {
        self.domain = domain
        super.init()

        // Redirect the Go archive's stderr to a durable file FIRST, before any
        // FFI call can crash — a sandboxed appex otherwise discards the panic
        // traceback and the process just vanishes (crash-loops invisibly).
        if let logURL = Shared.logDir {
            try? FileManager.default.createDirectory(at: logURL, withIntermediateDirectories: true)
        }
        if let logPath = Shared.extensionLogPath?.path {
            KopiaFFI.setLogPath(logPath)
        }
        // Logging is optional (design §9.1): on by default in debug builds, off
        // in release so the shipped extension stays quiet unless asked.
        #if DEBUG
        KopiaFFI.setLoggingEnabled(true)
        #else
        KopiaFFI.setLoggingEnabled(false)
        #endif
        extLog.info("extension init for domain \(domain.identifier.rawValue, privacy: .public) pid \(ProcessInfo.processInfo.processIdentifier)")

        KopiaFFI.eventHandler = { [weak self] json in self?.handleGoEvent(json) }
        KopiaFFI.installEventCallback()
    }

    /// Go→Swift events (design §3-Q2 callback): a completed debounced snapshot
    /// re-signals the enumerators so the newly-clean items pick up their kopia
    /// content versions; a conflict is surfaced for the UI (Q8).
    ///
    /// Internal (not private) so tests can drive it directly with synthetic
    /// JSON instead of routing through the process-global KopiaFFI.eventHandler
    /// closure (see prompts/026-swift-test-coverage-70-percent.md P4). Behavior-preserving.
    func handleGoEvent(_ json: String) {
        extLog.info("go event: \(json, privacy: .public)")

        guard let data = json.data(using: .utf8),
              let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let kind = obj["kind"] as? String else {
            return
        }

        switch kind {
        case "snapshot.started", "snapshot.completed":
            // started: dirty items now report `uploading` → Finder spins them.
            // completed: items go clean → the pending/upload badge clears (P2).
            NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { _ in }
        case "conflict.detected":
            extLog.error("CONFLICT: \(obj["note"] as? String ?? "external snapshot advanced the source", privacy: .public)")
        default:
            break
        }
    }

    func session() throws -> DomainSession {
        sessionLock.lock()
        defer { sessionLock.unlock() }

        if let s = cachedSession {
            return s
        }

        extLog.info("opening session (no cached session) for \(self.domain.identifier.rawValue, privacy: .public)")
        let s = try DomainSession.open(domain: domain)
        extLog.info("session opened, handle \(s.handle)")
        cachedSession = s

        // A pinned-manifest domain's view never changes (prompts/054), so the
        // external-change poll timer has nothing to ever detect — skip it
        // entirely rather than firing it for a permanent no-op.
        if !s.isPinned {
            startPollTimerLocked()
        }

        return s
    }

    public func invalidate() {
        sessionLock.lock()
        defer { sessionLock.unlock() }
        extLog.info("invalidate for \(self.domain.identifier.rawValue, privacy: .public)")
        pollTimer?.cancel()
        pollTimer = nil
        cachedSession?.close()
        cachedSession = nil
    }

    // MARK: polling (design Q4)

    private func startPollTimerLocked() {
        guard pollTimer == nil else { return }

        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + pollInterval, repeating: pollInterval)
        timer.setEventHandler { [weak self] in self?.pollAndRefresh() }
        timer.resume()
        pollTimer = timer
    }

    /// Poll for snapshot changes; on any change, signal the working set so the
    /// system asks the working-set enumerator for the delta, which adds new
    /// manifest folders and removes thinned ones (design Q4). Peeks with
    /// repo.poll (which does not consume the change feed) to avoid signaling
    /// when nothing changed.
    func pollAndRefresh() {
        do {
            let result = try session().poll()
            extLog.debug("poll: count=\(result.count) +\(result.added.count) -\(result.removed.count)")

            if result.changed {
                NSFileProviderManager(for: domain)?
                    .signalEnumerator(for: .workingSet) { error in
                        if let error { extLog.error("signal working set: \(error.localizedDescription, privacy: .public)") }
                    }
            }
        } catch {
            extLog.error("poll failed: \(error.localizedDescription, privacy: .public)")
        }
    }

    // MARK: metadata

    public func item(for identifier: NSFileProviderItemIdentifier,
                     request: NSFileProviderRequest,
                     completionHandler: @escaping (NSFileProviderItem?, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)
        extLog.info("item(for: \(identifier.rawValue, privacy: .public))")

        queue.async {
            if identifier == .trashContainer {
                completionHandler(nil, NSFileProviderError(.noSuchItem)) // no trash (Q9)
                return
            }

            do {
                let ffi = try self.session().item(identifier: identifier)
                extLog.info("item(for:) done item=\(identifier.rawValue, privacy: .public) name=\(ffi.name, privacy: .public)")
                completionHandler(self.makeItem(ffi), nil)
            } catch {
                extLog.error("item(for:) failed item=\(identifier.rawValue, privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, Self.mapError(error))
            }

            progress.completedUnitCount = 1
        }

        return progress
    }

    // MARK: content

    public func fetchContents(for itemIdentifier: NSFileProviderItemIdentifier,
                              version requestedVersion: NSFileProviderItemVersion?,
                              request: NSFileProviderRequest,
                              completionHandler: @escaping (URL?, NSFileProviderItem?, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)

        queue.async {
            // Brackets the whole round trip a caller (Finder, tar, ...) actually
            // waits on: item.get + scratch file + the full read loop, not just
            // the Go-side repo read. Compare against the `fetch` stats event's
            // inner Ms (prompts/design.md §9.1 / runbook §5) to localize where per-request
            // time goes — see runbook §2 "diagnosing per-request overhead".
            let reqStart = Date()
            extLog.info("fetchContents start item=\(itemIdentifier.rawValue, privacy: .public)")

            do {
                let session = try self.session()
                let storeID = DomainSession.storeID(itemIdentifier)
                let ffi = try session.item(identifier: itemIdentifier)

                // Drive Finder's circular download indicator: totalUnitCount is
                // the file size and session.read advances completedUnitCount per
                // chunk (P1). Guarantee it reaches 100% on success so a byte
                // count that falls short of the estimate never leaves Finder
                // showing a perpetually-downloading pie. Empty files complete at
                // once (total 1/1 rather than 0/0).
                progress.totalUnitCount = max(ffi.size, 1)

                let url: URL
                let bytesReported: Int64

                if ffi.size == 0 {
                    // An empty file has nothing to materialize — content.ensure
                    // would reject [0,1) against a 0-byte file (there's no such
                    // range to cover), so skip it entirely rather than padding
                    // the request length the way totalUnitCount above does.
                    url = try session.makeScratchFile(domain: self.domain)
                    bytesReported = 0
                } else if ffi.dirty == true {
                    // Dirty content can change under us via a concurrent local
                    // edit; it is never routed through the prefetch cache
                    // (prompts/018-prefetch-cache.md scope) — read the delta area
                    // directly, as before.
                    url = try session.makeScratchFile(domain: self.domain)
                    bytesReported = try session.read(itemID: storeID, offset: 0, length: ffi.size, into: url, progress: progress)
                } else {
                    // content.ensure(0, size) forces full materialization of a
                    // clean item — the fetchContents contract — but now through
                    // the shared sparse cache: a concurrent fetchPartialContents
                    // on the same item reuses the same growth, and a clone
                    // (not a fresh read) is what's handed to the completion
                    // handler (prompts/018-prefetch-cache.md).
                    let region = try session.ensureMaterialized(itemID: storeID, offset: 0, length: ffi.size)
                    url = try session.cloneForCompletionHandler(cachePath: region.cachePath, domain: self.domain)
                    bytesReported = region.regionEnd - region.regionStart
                }

                progress.completedUnitCount = progress.totalUnitCount

                let elapsedMs = Int(Date().timeIntervalSince(reqStart) * 1000)
                extLog.info("fetchContents done item=\(itemIdentifier.rawValue, privacy: .public) bytes=\(bytesReported) elapsed_ms=\(elapsedMs)")

                completionHandler(url, self.makeItem(ffi), nil)
            } catch {
                let elapsedMs = Int(Date().timeIntervalSince(reqStart) * 1000)
                extLog.error("fetchContents failed item=\(itemIdentifier.rawValue, privacy: .public) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, nil, Self.mapError(error))
            }
        }

        return progress
    }

    public func fetchPartialContents(for itemIdentifier: NSFileProviderItemIdentifier,
                                     version requestedVersion: NSFileProviderItemVersion,
                                     request: NSFileProviderRequest,
                                     minimalRange requestedRange: NSRange,
                                     aligningTo alignment: Int,
                                     options: NSFileProviderFetchContentsOptions,
                                     completionHandler: @escaping (URL?, NSFileProviderItem?, NSRange, NSFileProviderMaterializationFlags, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)

        queue.async {
            // Same round-trip bracket as fetchContents (see its comment). This is
            // the path a lazily-materialized sequential reader (e.g. `tar xzf`)
            // actually drives, one aligned block at a time — logging start/end
            // here is what shows whether it's the per-request overhead or the
            // repo read itself that dominates small-block throughput.
            let reqStart = Date()
            extLog.info("fetchPartialContents start item=\(itemIdentifier.rawValue, privacy: .public) requested=[\(requestedRange.location), \(requestedRange.location + requestedRange.length)) align=\(alignment)")

            do {
                let session = try self.session()
                let storeID = DomainSession.storeID(itemIdentifier)
                let ffi = try session.item(identifier: itemIdentifier)

                // align the requested range outward, clamped to file size
                let align = Int64(alignment)
                let start = (Int64(requestedRange.location) / align) * align
                let requestedEnd = Int64(requestedRange.location + requestedRange.length)
                let end = min(((requestedEnd + align - 1) / align) * align, ffi.size)
                let length = end - start

                progress.totalUnitCount = max(length, 1)

                let url: URL
                let reportedStart: Int64
                let reportedLength: Int64

                if ffi.dirty == true {
                    // Dirty content: unchanged direct read from the delta area
                    // (prompts/018-prefetch-cache.md scope — never cached).
                    url = try session.makeScratchFile(domain: self.domain)
                    let fh = try FileHandle(forWritingTo: url)
                    try fh.truncate(atOffset: UInt64(end))
                    try fh.close()

                    _ = try session.read(itemID: storeID, offset: start, length: length, into: url, progress: progress)
                    reportedStart = start
                    reportedLength = length
                } else {
                    // Materialize (or reuse an already-materialized) region
                    // covering [start,end) and hand back a clone of it. The
                    // completion handler reports the *whole* covering region,
                    // not just [start,end) — deliberately larger when more is
                    // already resident, per prompts/018-prefetch-cache.md: this is
                    // what collapses a sequential reader's request count
                    // instead of just answering each one a bit faster.
                    let region = try session.ensureMaterialized(itemID: storeID, offset: start, length: length)
                    url = try session.cloneForCompletionHandler(cachePath: region.cachePath, domain: self.domain)
                    reportedStart = region.regionStart
                    reportedLength = region.regionEnd - region.regionStart
                }

                // guarantee the indicator completes for this range (P1)
                progress.completedUnitCount = progress.totalUnitCount

                let elapsedMs = Int(Date().timeIntervalSince(reqStart) * 1000)
                extLog.info("fetchPartialContents done item=\(ffi.name, privacy: .public) aligned=[\(start), \(end)) region=[\(reportedStart), \(reportedStart + reportedLength)) elapsed_ms=\(elapsedMs)")

                completionHandler(url, self.makeItem(ffi),
                                  NSRange(location: Int(reportedStart), length: Int(reportedLength)),
                                  [], nil)
            } catch {
                let elapsedMs = Int(Date().timeIntervalSince(reqStart) * 1000)
                extLog.error("fetchPartialContents failed item=\(itemIdentifier.rawValue, privacy: .public) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, nil, NSRange(location: 0, length: 0), [], Self.mapError(error))
            }
        }

        return progress
    }

    // MARK: item construction

    func makeItem(_ ffi: FFIItem) -> Item {
        Item(ffi, readOnlyDomain: (try? session().isReadOnly) ?? true)
    }

    // MARK: mutations (design §7)

    public func createItem(basedOn itemTemplate: NSFileProviderItem,
                           fields: NSFileProviderItemFields,
                           contents url: URL?,
                           options: NSFileProviderCreateItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)

        queue.async {
            let parentID = DomainSession.storeID(itemTemplate.parentItemIdentifier)
            let isDir = itemTemplate.contentType?.conforms(to: .folder) ?? false
            extLog.info("createItem start name=\(itemTemplate.filename, privacy: .public) parent=\(parentID, privacy: .public) dir=\(isDir) hasContent=\(url != nil)")

            do {
                let session = try self.session()

                let ffi = try session.createItem(.init(
                    parentID: parentID,
                    name: itemTemplate.filename,
                    type: isDir ? "d" : "f",
                    contentPath: url?.path,
                    modTime: itemTemplate.contentModificationDate ?? nil))

                extLog.info("createItem done item=\(ffi.id, privacy: .public) name=\(ffi.name, privacy: .public) parent=\(ffi.parent, privacy: .public)")
                completionHandler(self.makeItem(ffi), [], false, nil)
            } catch {
                extLog.error("createItem failed name=\(itemTemplate.filename, privacy: .public) parent=\(parentID, privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, [], false, Self.mapError(error))
            }

            progress.completedUnitCount = 1
        }

        return progress
    }

    public func modifyItem(_ item: NSFileProviderItem,
                           baseVersion version: NSFileProviderItemVersion,
                           changedFields: NSFileProviderItemFields,
                           contents newContents: URL?,
                           options: NSFileProviderModifyItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)

        queue.async {
            let itemID = DomainSession.storeID(item.itemIdentifier)
            let renaming = changedFields.contains(.filename)
            let reparenting = changedFields.contains(.parentItemIdentifier)
            let newParentID = reparenting ? DomainSession.storeID(item.parentItemIdentifier) : nil
            extLog.info("modifyItem start item=\(itemID, privacy: .public) fields=\(changedFields.rawValue) rename=\(renaming) name=\(item.filename, privacy: .public) reparent=\(reparenting) newParent=\(newParentID ?? "-", privacy: .public) contents=\(changedFields.contains(.contents))")

            do {
                let session = try self.session()

                var args = DomainSession.ModifyArgs(itemID: itemID)

                if renaming {
                    args.newName = item.filename
                }
                if let newParentID {
                    args.newParentID = newParentID
                }
                if changedFields.contains(.contents), let path = newContents?.path {
                    args.contentPath = path
                    args.modTime = item.contentModificationDate ?? nil
                }

                let ffi = try session.modifyItem(args)
                extLog.info("modifyItem done item=\(ffi.id, privacy: .public) name=\(ffi.name, privacy: .public) parent=\(ffi.parent, privacy: .public)")
                completionHandler(self.makeItem(ffi), [], false, nil)
            } catch {
                extLog.error("modifyItem failed item=\(itemID, privacy: .public) rename=\(renaming) reparent=\(reparenting) newParent=\(newParentID ?? "-", privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, [], false, Self.mapError(error))
            }

            progress.completedUnitCount = 1
        }

        return progress
    }

    public func deleteItem(identifier itemIdentifier: NSFileProviderItemIdentifier,
                           baseVersion version: NSFileProviderItemVersion,
                           options: NSFileProviderDeleteItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)

        queue.async {
            let itemID = DomainSession.storeID(itemIdentifier)
            let recursive = options.contains(.recursive)
            extLog.info("deleteItem start item=\(itemID, privacy: .public) recursive=\(recursive)")

            do {
                try self.session().deleteItem(itemID, recursive: recursive)
                extLog.info("deleteItem done item=\(itemID, privacy: .public) recursive=\(recursive)")
                completionHandler(nil)
            } catch {
                extLog.error("deleteItem failed item=\(itemID, privacy: .public) recursive=\(recursive) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(Self.mapError(error))
            }

            progress.completedUnitCount = 1
        }

        return progress
    }

    // MARK: custom actions (design Q4 "Fetch now")

    public func performAction(identifier actionIdentifier: NSFileProviderExtensionActionIdentifier,
                              onItemsWithIdentifiers itemIdentifiers: [NSFileProviderItemIdentifier],
                              completionHandler: @escaping (Error?) -> Void) -> Progress {
        extLog.info("performAction \(actionIdentifier.rawValue, privacy: .public) on \(itemIdentifiers.count) item(s): \(itemIdentifiers.map { $0.rawValue }.joined(separator: ","), privacy: .public)")
        switch actionIdentifier.rawValue {
        case "org.liqui.kopiabrowser.action.FetchNow":
            queue.async {
                self.pollAndRefresh()
                extLog.info("performAction FetchNow done")
                completionHandler(nil)
            }
        case "org.liqui.kopiabrowser.action.PutBack":
            queue.async {
                do {
                    let session = try self.session()

                    // Gate in Swift, using the App-Group-shared mount table
                    // (prompts/064 direction 7) BEFORE calling into Go at
                    // all: DomainConfig.loadAll() already reflects exactly
                    // the domains fileproviderd currently has registered —
                    // DomainModel.swift (the app) only appends/removes an
                    // entry inside NSFileProviderManager.add/.remove's own
                    // success completion handler. This replaces the old
                    // Go-side Manager.readWriteSibling lookup, which was a
                    // process-local map that could never see another
                    // domain's process (this issue's whole root cause).
                    guard let sibling = DomainConfig.loadAll().first(where: {
                        $0.source == session.config.source && !$0.readOnly
                    }) else {
                        extLog.error("performAction PutBack: no read-write sibling domain configured for source \(session.config.source, privacy: .public)")
                        completionHandler(NSError(
                            domain: NSFileProviderErrorDomain,
                            code: NSFileProviderError.noSuchItem.rawValue,
                            userInfo: [NSLocalizedDescriptionKey:
                                "no open read-write domain for \"\(session.config.source)\" — open it first"]))
                        return
                    }

                    let siblingDomain = NSFileProviderDomain(
                        identifier: NSFileProviderDomainIdentifier(rawValue: sibling.id),
                        displayName: sibling.displayName)

                    for id in itemIdentifiers {
                        let resolved = try session.putBackResolve(DomainSession.storeID(id))
                        try Self.acceptPutBack(dirPath: resolved.dirPath, dirEntryJSON: resolved.dirEntry,
                                               into: siblingDomain)
                    }

                    // The sibling's own process signals its own .workingSet
                    // right after grafting (PutBackReceiver, PutBackService.swift)
                    // — it no longer needs this (pinned) process to do it,
                    // since the graft now runs entirely inside the
                    // destination's own process to begin with.
                    extLog.info("performAction PutBack done \(itemIdentifiers.count) item(s)")
                    completionHandler(nil)
                } catch {
                    extLog.error("performAction PutBack failed: \(error.localizedDescription, privacy: .public)")
                    completionHandler(Self.mapError(error))
                }
            }
        case "org.liqui.kopiabrowser.action.SnapshotNow":
            queue.async {
                do {
                    let id = try self.session().snapshotNow()
                    extLog.info("performAction SnapshotNow done manifest=\(id, privacy: .public)")
                    NSFileProviderManager(for: self.domain)?.signalEnumerator(for: .workingSet) { _ in }
                    completionHandler(nil)
                } catch {
                    extLog.error("performAction SnapshotNow failed: \(error.localizedDescription, privacy: .public)")
                    completionHandler(Self.mapError(error))
                }
            }
        default:
            completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        }

        return Progress()
    }

    /// Carries one resolved put-back item across the process boundary to
    /// siblingDomain's own process (prompts/064 direction 7) via
    /// NSFileProviderServicing/getService, and blocks synchronously (this
    /// runs off the main thread already, inside performAction's queue.async)
    /// until the sibling's PutBackReceiver replies — performAction itself
    /// stays a normal synchronous call from Finder's point of view.
    private static func acceptPutBack(dirPath: String, dirEntryJSON: String,
                                       into siblingDomain: NSFileProviderDomain) throws {
        let sem = DispatchSemaphore(value: 0)
        var outcome: Result<Void, Error> = .failure(
            NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue,
                    userInfo: [NSLocalizedDescriptionKey: "put-back to \(siblingDomain.displayName) never completed"]))

        NSFileProviderManager(for: siblingDomain)?.getService(
            named: NSFileProviderServiceName(rawValue: Shared.putBackServiceName),
            for: .rootContainer
        ) { service, error in
            guard let service else {
                outcome = .failure(error ?? NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue))
                sem.signal()
                return
            }

            service.getFileProviderConnection { connection, connError in
                guard let connection else {
                    outcome = .failure(connError ?? NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue))
                    sem.signal()
                    return
                }

                connection.remoteObjectInterface = NSXPCInterface(with: PutBackReceiving.self)
                connection.resume()

                let proxy = connection.remoteObjectProxyWithErrorHandler { xpcError in
                    outcome = .failure(xpcError)
                    sem.signal()
                } as? PutBackReceiving

                proxy?.acceptPutBack(dirPath: dirPath, dirEntryJSON: dirEntryJSON) { itemJSON, code, message in
                    connection.invalidate()
                    if let code {
                        outcome = .failure(KopiaFFI.FFIError(code: code, message: message ?? ""))
                    } else {
                        outcome = .success(())
                    }
                    sem.signal()
                }
            }
        }

        // Bounded, not indefinite: a sibling domain fileproviderd fails to
        // route to (Concern 1, prompts/064) must surface as an error, not
        // hang performAction forever.
        if sem.wait(timeout: .now() + 10) == .timedOut {
            throw NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue,
                          userInfo: [NSLocalizedDescriptionKey: "put-back to \(siblingDomain.displayName) timed out"])
        }

        if case .failure(let err) = outcome {
            throw err
        }
    }

    // MARK: services (prompts/064 direction 7)

    public func supportedServiceSources(for itemIdentifier: NSFileProviderItemIdentifier,
                                        completionHandler: @escaping ([NSFileProviderServiceSource]?, Error?) -> Void) -> Progress {
        completionHandler([putBackService], nil)
        return Progress()
    }

    // MARK: enumeration

    public func enumerator(for containerItemIdentifier: NSFileProviderItemIdentifier,
                           request: NSFileProviderRequest) throws -> NSFileProviderEnumerator {
        extLog.info("enumerator(for: \(containerItemIdentifier.rawValue, privacy: .public))")
        if containerItemIdentifier == .workingSet {
            return WorkingSetEnumerator(ext: self)
        }

        if containerItemIdentifier == .trashContainer {
            return EmptyEnumerator() // no trash (Q9)
        }

        return DirectoryEnumerator(ext: self, container: containerItemIdentifier)
    }

    // MARK: errors

    static func mapError(_ error: Error) -> Error {
        if let ffi = error as? KopiaFFI.FFIError {
            switch ffi.code {
            case "not-found":
                return NSFileProviderError(.noSuchItem)
            case "bad-handle", "bad-password", "repo-not-found":
                // credentials/config problem the user must fix in the app
                return NSFileProviderError(.notAuthenticated)
            case "read-only":
                return NSFileProviderError(.noSuchItem) // mutation on a read-only item
            case "repo-unreachable":
                return NSFileProviderError(.serverUnreachable)
            case "not-empty":
                // A non-recursive delete rejected because the directory still has
                // registered children. Permanent until the caller recurses or
                // empties it first — mapping this to .serverUnreachable (the old
                // default) told fileproviderd the domain was transiently down,
                // which drove an endless backoff retry loop instead of a clean,
                // final rejection (the 2026-08-11 "pi-game-boy" incident).
                return NSFileProviderError(.directoryNotEmpty)
            case "already-exists":
                // A create/rename target name is already occupied. Also a
                // permanent, non-retryable rejection — same reasoning as above.
                return NSFileProviderError(.filenameCollision)
            default:
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.serverUnreachable.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: ffi.localizedDescription])
            }
        }

        return error
    }
}
