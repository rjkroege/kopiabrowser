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
        KopiaFFI.eventHandler = { extLog.info("go event: \($0, privacy: .public)") }
        KopiaFFI.installEventCallback()
    }

    func session() throws -> DomainSession {
        sessionLock.lock()
        defer { sessionLock.unlock() }

        if let s = cachedSession {
            return s
        }

        let s = try DomainSession.open(domain: domain)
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
                completionHandler(Item(ffi), nil)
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

                progress.totalUnitCount = ffi.size

                let url = try session.makeScratchFile(domain: self.domain)
                _ = try session.read(itemID: storeID, offset: 0, length: ffi.size, into: url, progress: progress)

                completionHandler(url, Item(ffi), nil)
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

                progress.totalUnitCount = length

                // the fetched range must sit at its true offset; the file
                // must be at least `end` bytes (sparse elsewhere is fine)
                let url = try session.makeScratchFile(domain: self.domain)
                let fh = try FileHandle(forWritingTo: url)
                try fh.truncate(atOffset: UInt64(end))
                try fh.close()

                _ = try session.read(itemID: storeID, offset: start, length: length, into: url, progress: progress)

                extLog.debug("partial fetch \(ffi.name, privacy: .public) [\(start), \(end))")

                completionHandler(url, Item(ffi),
                                  NSRange(location: Int(start), length: Int(length)),
                                  [], nil)
            } catch {
                completionHandler(nil, nil, NSRange(location: 0, length: 0), [], Self.mapError(error))
            }
        }

        return progress
    }

    // MARK: mutations (P7)

    public func createItem(basedOn itemTemplate: NSFileProviderItem,
                           fields: NSFileProviderItemFields,
                           contents url: URL?,
                           options: NSFileProviderCreateItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        return Progress()
    }

    public func modifyItem(_ item: NSFileProviderItem,
                           baseVersion version: NSFileProviderItemVersion,
                           changedFields: NSFileProviderItemFields,
                           contents newContents: URL?,
                           options: NSFileProviderModifyItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        completionHandler(nil, [], false, NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        return Progress()
    }

    public func deleteItem(identifier itemIdentifier: NSFileProviderItemIdentifier,
                           baseVersion version: NSFileProviderItemVersion,
                           options: NSFileProviderDeleteItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (Error?) -> Void) -> Progress {
        completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        return Progress()
    }

    // MARK: custom actions (design Q4 "Fetch now")

    public func performAction(identifier actionIdentifier: NSFileProviderExtensionActionIdentifier,
                              onItemsWithIdentifiers itemIdentifiers: [NSFileProviderItemIdentifier],
                              completionHandler: @escaping (Error?) -> Void) -> Progress {
        switch actionIdentifier.rawValue {
        case "org.liqui.kopiabrowser.action.FetchNow":
            queue.async {
                self.pollAndRefresh()
                completionHandler(nil)
            }
        default:
            completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        }

        return Progress()
    }

    // MARK: enumeration

    public func enumerator(for containerItemIdentifier: NSFileProviderItemIdentifier,
                           request: NSFileProviderRequest) throws -> NSFileProviderEnumerator {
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
            case "bad-handle":
                return NSFileProviderError(.providerNotFound)
            default:
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.serverUnreachable.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: ffi.localizedDescription])
            }
        }

        return error
    }
}
