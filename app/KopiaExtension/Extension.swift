// The NSFileProviderReplicatedExtension implementation (design.md §3, §6).
// P5 scope: full read-only browsing — items, enumeration, whole-file
// fetches, and ranged fetches via NSFileProviderPartialContentFetching so
// large media assets never fully materialize for previews (Q6). Mutations
// arrive in P7.

import FileProvider
import Foundation

/// Container identifier of the read-only `.snapshots` history tree (design Q3).
let snapshotsContainer = NSFileProviderItemIdentifier(".snapshots")

/// Poll cadence for externally-created/thinned snapshots (design Q4).
private let pollInterval: TimeInterval = 15 * 60

public class Extension: NSObject, NSFileProviderReplicatedExtension, NSFileProviderPartialContentFetching, NSFileProviderCustomAction {
    let domain: NSFileProviderDomain
    private let queue = DispatchQueue(label: "org.liqui.kopiabrowser.extension", attributes: .concurrent)

    private let sessionLock = NSLock()
    private var cachedSession: DomainSession?
    private var pollTimer: DispatchSourceTimer?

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
        extLog.info("extension init for domain \(domain.identifier.rawValue, privacy: .public) pid \(ProcessInfo.processInfo.processIdentifier)")

        KopiaFFI.eventHandler = { [weak self] json in self?.handleGoEvent(json) }
        KopiaFFI.installEventCallback()
    }

    /// Go→Swift events (design §3-Q2 callback): a completed debounced snapshot
    /// re-signals the enumerators so the newly-clean items pick up their kopia
    /// content versions; a conflict is surfaced for the UI (Q8).
    private func handleGoEvent(_ json: String) {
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
        startPollTimerLocked()

        return s
    }

    public func invalidate() {
        sessionLock.lock()
        defer { sessionLock.unlock() }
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

        queue.async {
            if identifier == .trashContainer {
                completionHandler(nil, NSFileProviderError(.noSuchItem)) // no trash (Q9)
                return
            }

            do {
                let ffi = try self.session().item(identifier: identifier)
                completionHandler(self.makeItem(ffi), nil)
            } catch {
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

                let url = try session.makeScratchFile(domain: self.domain)
                _ = try session.read(itemID: storeID, offset: 0, length: ffi.size, into: url, progress: progress)

                progress.completedUnitCount = progress.totalUnitCount
                completionHandler(url, self.makeItem(ffi), nil)
            } catch {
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

                // the fetched range must sit at its true offset; the file
                // must be at least `end` bytes (sparse elsewhere is fine)
                let url = try session.makeScratchFile(domain: self.domain)
                let fh = try FileHandle(forWritingTo: url)
                try fh.truncate(atOffset: UInt64(end))
                try fh.close()

                _ = try session.read(itemID: storeID, offset: start, length: length, into: url, progress: progress)

                // guarantee the indicator completes for this range (P1)
                progress.completedUnitCount = progress.totalUnitCount
                extLog.debug("partial fetch \(ffi.name, privacy: .public) [\(start), \(end))")

                completionHandler(url, self.makeItem(ffi),
                                  NSRange(location: Int(start), length: Int(length)),
                                  [], nil)
            } catch {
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
            do {
                let session = try self.session()
                let isDir = itemTemplate.contentType?.conforms(to: .folder) ?? false

                let ffi = try session.createItem(.init(
                    parentID: DomainSession.storeID(itemTemplate.parentItemIdentifier),
                    name: itemTemplate.filename,
                    type: isDir ? "d" : "f",
                    contentPath: url?.path,
                    modTime: itemTemplate.contentModificationDate ?? nil))

                completionHandler(self.makeItem(ffi), [], false, nil)
            } catch {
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
            do {
                let session = try self.session()

                var args = DomainSession.ModifyArgs(itemID: DomainSession.storeID(item.itemIdentifier))

                if changedFields.contains(.filename) {
                    args.newName = item.filename
                }
                if changedFields.contains(.parentItemIdentifier) {
                    args.newParentID = DomainSession.storeID(item.parentItemIdentifier)
                }
                if changedFields.contains(.contents), let path = newContents?.path {
                    args.contentPath = path
                    args.modTime = item.contentModificationDate ?? nil
                }

                let ffi = try session.modifyItem(args)
                completionHandler(self.makeItem(ffi), [], false, nil)
            } catch {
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
            do {
                try self.session().deleteItem(DomainSession.storeID(itemIdentifier))
                completionHandler(nil)
            } catch {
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
                completionHandler(nil)
            }
        case "org.liqui.kopiabrowser.action.SnapshotNow":
            queue.async {
                do {
                    let id = try self.session().snapshotNow()
                    extLog.info("manual snapshot \(id, privacy: .public)")
                    NSFileProviderManager(for: self.domain)?.signalEnumerator(for: .workingSet) { _ in }
                    completionHandler(nil)
                } catch {
                    completionHandler(Self.mapError(error))
                }
            }
        case "org.liqui.kopiabrowser.action.RemoveDownload":
            queue.async { self.removeDownload(itemIdentifiers, completionHandler: completionHandler) }
        default:
            completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        }

        return Progress()
    }

    /// "Remove Download" (followup P0): evict the selected items so they revert
    /// to dataless placeholders and free local disk, without touching the
    /// repository. Folders recurse — every materialized *file* beneath a
    /// selected folder is evicted (directories hold no bytes, so only files are
    /// evicted). Best-effort: a per-item failure (e.g. an item that was never
    /// downloaded) is logged, not surfaced, so freeing space never "fails".
    private func removeDownload(_ identifiers: [NSFileProviderItemIdentifier],
                               completionHandler: @escaping (Error?) -> Void) {
        var files: [NSFileProviderItemIdentifier] = []
        var seen = Set<String>()

        func collect(_ id: NSFileProviderItemIdentifier) {
            let storeID = DomainSession.storeID(id)
            // Skip the read-only history tree — never a user "download" (Q3).
            if storeID == ".snapshots" || storeID.hasPrefix("snap:") { return }
            guard seen.insert(storeID).inserted else { return }

            do {
                let ffi = try self.session().item(identifier: id)
                if ffi.type == "d" {
                    let kids = try self.session().enumerate(container: id)
                    extLog.debug("Remove Download: folder \(ffi.name, privacy: .public) has \(kids.count) child(ren)")
                    for kid in kids { collect(DomainSession.fpID(kid.id)) }
                } else if ffi.type == "f" {
                    files.append(id)
                }
            } catch {
                extLog.error("Remove Download: collect \(id.rawValue, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
            }
        }

        for id in identifiers { collect(id) }

        guard let manager = NSFileProviderManager(for: domain) else {
            extLog.error("Remove Download: no NSFileProviderManager for domain")
            completionHandler(NSFileProviderError(.providerNotFound))
            return
        }

        extLog.info("Remove Download: collected \(files.count) file(s) to evict: \(files.map { $0.rawValue }.joined(separator: ","), privacy: .public)")

        let group = DispatchGroup()
        let lock = NSLock()
        var failures = 0
        var firstError: Error?

        for id in files {
            group.enter()
            manager.evictItem(identifier: id) { error in
                if let error {
                    let ns = error as NSError
                    extLog.error("Remove Download: evict \(id.rawValue, privacy: .public) FAILED: \(ns.localizedDescription, privacy: .public) [\(ns.domain, privacy: .public) \(ns.code)]")
                    lock.lock()
                    failures += 1
                    if firstError == nil { firstError = error }
                    lock.unlock()
                } else {
                    extLog.info("Remove Download: evict \(id.rawValue, privacy: .public) OK")
                }
                group.leave()
            }
        }
        group.wait()

        extLog.info("Remove Download: done — \(files.count - failures)/\(files.count) evicted, \(failures) failed")

        // If every eviction failed, surface the error so Finder shows feedback
        // rather than a silent no-op; partial success stays best-effort.
        completionHandler(files.isEmpty || failures < files.count ? nil : firstError)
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
            default:
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.serverUnreachable.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: ffi.localizedDescription])
            }
        }

        return error
    }
}
