// The NSFileProviderReplicatedExtension implementation (prompts/design.md §3, §6).
// P5 scope: full read-only browsing — items, enumeration, whole-file
// fetches, and ranged fetches via NSFileProviderPartialContentFetching so
// large media assets never fully materialize for previews (Q6). Mutations
// arrive in P7.

import FileProvider
import Foundation
import os
import UniformTypeIdentifiers

/// Poll cadence for externally-created/thinned snapshots (design Q4).
private let pollInterval: TimeInterval = 15 * 60

public class Extension: NSObject, NSFileProviderReplicatedExtension, NSFileProviderPartialContentFetching, NSFileProviderCustomAction, NSFileProviderServicing {
    let domain: NSFileProviderDomain
    private let queue = DispatchQueue(label: "org.liqui.kopiabrowser.extension", attributes: .concurrent)

    /// Dedicated queue for prompts/076's EvictHierarchy action, deliberately
    /// separate from `queue` above: a bulk eviction sweep can mean thousands
    /// of sequenced `evictItem` calls (with a blocking semaphore wait as
    /// part of that sequencing), and `queue` is what every live FileProvider
    /// request (fetchContents/createItem/etc.) dispatches onto. Isolating
    /// the sweep here means it can never compete with real request traffic
    /// for `queue`'s thread-pool slots — the same class of risk
    /// `queue_wait_ms` already tracks (prompts/087/090).
    private let evictionQueue = DispatchQueue(label: "org.liqui.kopiabrowser.eviction")

    /// Milliseconds since `start`, for the "start"/"done"/"failed" timing lines
    /// throughout this file (queue_wait_ms/elapsed_ms — prompts/090).
    private static func elapsedMs(since start: Date) -> Int {
        Int(Date().timeIntervalSince(start) * 1000)
    }

    private let sessionLock = NSLock()
    private var cachedSession: DomainSession?

    /// Tests only (prompts/149): runs in fetchContents/fetchPartialContents
    /// after the item.get and before the bytes are read, with the item that
    /// item.get returned. Lets a test edit the item in between.
    var fetchHookBeforeRead: ((FFIItem) -> Void)?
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
        let rev = Bundle.main.object(forInfoDictionaryKey: "KopiaGitRevision") as? String ?? "unknown"
        extLog.info("extension init for domain \(domain.identifier.rawValue, privacy: .public) pid \(ProcessInfo.processInfo.processIdentifier) rev \(rev, privacy: .public)")

        KopiaFFI.eventHandler = { [weak self] json in self?.handleGoEvent(json) }
        KopiaFFI.installEventCallback()
        KopiaFFI.installPackageTypeLookup()
        KopiaFFI.badHandleHandler = { handle, via in
            Self.writerLock.lock()
            let all = Self.live.allObjects
            Self.writerLock.unlock()
            for e in all { e.sessionClosedUnderUs(handle: handle, transport: via) }
        }

        Self.writerLock.lock()
        Self.live.add(self)
        Self.writerLock.unlock()
    }

    // MARK: the KopiaWriter (prompts/124, 135)

    /// Every Extension instance in this process, for the writer-loss reset
    /// and the move to the writer.
    private static let live = NSHashTable<Extension>.weakObjects()
    private static let writerLock = NSLock()
    /// Serializes connect attempts, which can take a whole retry window: a
    /// domain opening meanwhile waits for that answer instead of starting
    /// its own. Taken before writerLock, never under it.
    private static let connectLock = NSLock()
    /// When the last connect attempt gave up, under writerLock.
    private static var lastWriterFailure: Date?
    /// Sessions open in-process read-only although their domain is
    /// configured r/w (DomainSession.isForcedReadOnly), under writerLock.
    private static var forcedReadOnlySessions = 0
    /// Tries the writer while forcedReadOnlySessions > 0, under writerLock.
    private static var writerRetryTimer: DispatchSourceTimer?
    private static let writerRetryQueue = DispatchQueue(label: "org.liqui.kopiabrowser.writer-retry")
    /// Least time between failed attempts before a session open, and the
    /// background retry's period.
    static let writerRetryInterval: TimeInterval = 30

    /// Route new sessions to the KopiaWriter when it answers; otherwise they
    /// open in-process, where every mount is read-only. Tried before opening
    /// a session: with `WriterRetryPolicy()` (about 30 s) for a domain
    /// configured r/w, so a slow writer start doesn't flip the mount to r/o,
    /// and with one hello for the rest. After a failed attempt, session opens
    /// skip it for writerRetryInterval (`throttled`); the background retry
    /// doesn't.
    ///
    /// Each session keeps the transport it was opened with, so open sessions
    /// are unaffected; install() then moves the forced-r/o ones.
    static func connectWriterIfNeeded(policy: WriterRetryPolicy, throttled: Bool = true) {
        guard !Shared.isRunningTests else { return }
        connectLock.lock()
        defer { connectLock.unlock() }

        writerLock.lock()
        let skip = KopiaFFI.transport != nil
            || (throttled && lastWriterFailure.map { Date().timeIntervalSince($0) < writerRetryInterval } ?? false)
        writerLock.unlock()
        if skip { return }

        let (client, attempts) = policy.run { WriterClient.connect(timeout: $0) }
        guard let client else {
            writerLock.lock()
            lastWriterFailure = Date()
            writerLock.unlock()
            extLog.info("KopiaWriter not available after \(attempts) attempt(s): new sessions run in-process, read-only")
            return
        }
        if attempts > 1 {
            extLog.info("KopiaWriter answered on attempt \(attempts)")
        }
        install(client)
    }

    /// Make the writer the transport for new sessions, then move every
    /// forced-r/o in-process session to it (reopenThroughWriter). The pass
    /// runs on every install, and asynchronously: the caller may hold its own
    /// sessionLock, and a session that opened in-process just before this
    /// is only visible once its opener lets go of that lock.
    private static func install(_ client: WriterClient) {
        client.onInterrupted = {
            writerLock.lock()
            let all = live.allObjects
            writerLock.unlock()
            for e in all { e.writerLost() }
        }

        writerLock.lock()
        KopiaFFI.transport = client
        lastWriterFailure = nil
        writerRetryTimer?.cancel()
        writerRetryTimer = nil
        let forced = forcedReadOnlySessions
        let all = live.allObjects
        writerLock.unlock()

        if forced > 0 {
            extLog.info("KopiaWriter answered: moving \(forced) read-only in-process session(s) to it")
        }
        DispatchQueue.global(qos: .utility).async {
            for e in all { e.reopenThroughWriter() }
        }
    }

    /// Count forced-r/o sessions; run the background retry while any is open.
    private static func noteSession(_ s: DomainSession, opened: Bool) {
        guard s.isForcedReadOnly else { return }
        writerLock.lock()
        defer { writerLock.unlock() }
        forcedReadOnlySessions += opened ? 1 : -1

        if forcedReadOnlySessions <= 0 {
            forcedReadOnlySessions = 0
            writerRetryTimer?.cancel()
            writerRetryTimer = nil
        } else if writerRetryTimer == nil, KopiaFFI.transport == nil {
            let t = DispatchSource.makeTimerSource(queue: writerRetryQueue)
            t.schedule(deadline: .now() + writerRetryInterval, repeating: writerRetryInterval)
            t.setEventHandler { retryWriterInBackground() }
            t.resume()
            writerRetryTimer = t
        }
    }

    /// The background retry: one hello per tick while a forced-r/o session
    /// is open.
    private static func retryWriterInBackground() {
        writerLock.lock()
        let done = KopiaFFI.transport != nil || forcedReadOnlySessions == 0
        if done {
            writerRetryTimer?.cancel()
            writerRetryTimer = nil
        }
        writerLock.unlock()
        if done { return }

        connectWriterIfNeeded(policy: .single, throttled: false)
    }

    /// The writer is the transport now: close this domain's forced-r/o
    /// in-process session and have fileproviderd ask again, which opens a
    /// r/w session through the writer. That open returns capsResync, so
    /// noteModeChanged re-reports the items r/w and lifts the
    /// .cannotSynchronize back-off on writes refused meanwhile. A domain
    /// configured r/o, or pinned, keeps its in-process session: it is r/o
    /// either way, and its next session opens through the writer.
    func reopenThroughWriter() {
        sessionLock.lock()
        guard KopiaFFI.transport != nil, let s = cachedSession, s.isForcedReadOnly else {
            sessionLock.unlock()
            return
        }
        pollTimer?.cancel()
        pollTimer = nil
        cachedSession = nil
        // In-process, and under sessionLock: its store is closed before the
        // writer can open it.
        s.close()
        sessionLock.unlock()
        Self.noteSession(s, opened: false)

        extLog.info("KopiaWriter is back: closed the read-only session for \(self.domain.identifier.rawValue, privacy: .public); reopening through the writer")
        NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { error in
            if let error { extLog.error("signal working set: \(error.localizedDescription, privacy: .public)") }
        }
    }

    /// The writer died and took this domain's session with it. Forget the
    /// handle (it's gone, so no repo.close) and let FileProvider re-ask;
    /// the next request opens a fresh session, and launchd restarts the
    /// writer on that first message. In-process sessions are unaffected.
    func writerLost() {
        sessionLock.lock()
        let had = cachedSession?.viaWriter == true
        if had {
            pollTimer?.cancel()
            pollTimer = nil
            cachedSession = nil
        }
        sessionLock.unlock()

        guard had else { return }
        extLog.error("KopiaWriter went away; dropped the session for \(self.domain.identifier.rawValue, privacy: .public)")
        NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { _ in }
    }

    /// A call answered `bad-handle`: the session (handle, transport) was
    /// closed under a request that already held it (prompts/167):
    /// reopenThroughWriter closed the in-process session, or repo.closeDomain
    /// or a reconfiguring repo.open closed the writer session. If it is still
    /// the cached one, forget it without repo.close (it's gone), so the next
    /// request opens a fresh session. Matching the transport as well as the
    /// handle keeps a late in-process failure from dropping a writer session
    /// that happens to have the same number.
    func sessionClosedUnderUs(handle: UInt64, transport: KopiaTransport?) {
        sessionLock.lock()
        guard let s = cachedSession, s.handle == handle, s.transport === transport else {
            sessionLock.unlock()
            return
        }
        pollTimer?.cancel()
        pollTimer = nil
        cachedSession = nil
        sessionLock.unlock()
        Self.noteSession(s, opened: false)

        extLog.error("session \(handle) for \(self.domain.identifier.rawValue, privacy: .public) was closed under us (bad-handle); dropped it, the next request reopens")
        NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { _ in }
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

        // prompts/191: the app's upload warnings. The KopiaWriter applies
        // the same events for sessions no Provider holds.
        Shared.applyUploadEvent(domainID: domain.identifier.rawValue, obj)

        switch kind {
        case "snapshot.failed":
            extLog.error("SNAPSHOT FAILED: attempts=\(String(describing: obj["attempts"] ?? "-"), privacy: .public) gaveUp=\(String(describing: obj["gaveUp"] ?? "-"), privacy: .public) nextRetryIn=\(obj["nextRetryIn"] as? String ?? "-", privacy: .public): \(obj["error"] as? String ?? "", privacy: .public)")
        case "snapshot.started", "snapshot.completed":
            // started: dirty items now report `uploading` → Finder spins them.
            // completed: items go clean → the pending/upload badge clears (P2).
            NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { _ in }
        case "conflict.detected":
            extLog.error("CONFLICT: \(obj["note"] as? String ?? "external snapshot advanced the source", privacy: .public)")
        case "source.missing":
            // prompts/075: the app's picker shows it; logged here once per
            // transition (Go reports each transition once).
            if obj["what"] as? String == "subpath" {
                Shared.setSubpathMissing(domain.identifier.rawValue, true)
            }
            extLog.error("BACKING MISSING: \(obj["what"] as? String ?? "?", privacy: .public) \(obj["source"] as? String ?? "?", privacy: .public) manifest=\(obj["manifest"] as? String ?? "", privacy: .public) is not in the repository")
        case "source.restored":
            if obj["what"] as? String == "subpath" {
                Shared.setSubpathMissing(domain.identifier.rawValue, false)
            } else {
                Shared.setCommitsBlocked(domain.identifier.rawValue, false)
            }
            extLog.info("backing restored: \(obj["what"] as? String ?? "?", privacy: .public) \(obj["source"] as? String ?? "?", privacy: .public)")
        case "commit.blocked":
            // prompts/075 E2: Go stopped committing; the picker says why.
            Shared.setCommitsBlocked(domain.identifier.rawValue, true)
            extLog.error("COMMITS BLOCKED: \(obj["source"] as? String ?? "?", privacy: .public): \(obj["error"] as? String ?? "", privacy: .public)")
        case "rename.parked.unresolved":
            // prompts/158, decision 23: an item parked under a temporary name
            // (another item was renamed onto its name) never got its own
            // rename. Go committed it under the temporary name and reports
            // it through the working set, so it isn't lost.
            extLog.error("PARKED ITEM NEVER RENAMED: item=\(obj["itemID"] as? String ?? "?", privacy: .public) left \(obj["parkedFrom"] as? String ?? "?", privacy: .public) and stays as \(obj["name"] as? String ?? "?", privacy: .public) under \(obj["parentID"] as? String ?? "?", privacy: .public)")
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

        // A r/w domain waits up to WriterRetryPolicy's window for the writer
        // rather than opening r/o at once (prompts/135); the mode, and so
        // any capability re-report, is decided only after that.
        let wantsWriter = DomainSession.wantsWriter(DomainConfig.find(id: domain.identifier.rawValue))
        Self.connectWriterIfNeeded(policy: wantsWriter ? WriterRetryPolicy() : .single)
        extLog.info("opening session (no cached session) for \(self.domain.identifier.rawValue, privacy: .public)")
        let s = try DomainSession.open(domain: domain)
        extLog.info("session opened, handle \(s.handle) via \(s.viaWriter ? "KopiaWriter" : (s.isReadOnly ? "in-process (read-only)" : "in-process"), privacy: .public)\(s.isForcedReadOnly ? "; retrying the writer every \(Int(Self.writerRetryInterval)) s" : "", privacy: .public)")
        cachedSession = s
        Self.noteSession(s, opened: true)
        if let lost = s.feedLostAtCrash {
            // prompts/162: measurement only; the changes are gone.
            extLog.error("\(FeedLog.lostAtCrash(lost), privacy: .public) domain=\(self.domain.identifier.rawValue, privacy: .public)")
        }
        if s.capsResync {
            noteModeChanged(s)
        } else if s.pendingChanges {
            // prompts/160: changes from before this Provider (persisted at the
            // last close, or held by the adopted writer session). The feed
            // delivers them once fileproviderd asks.
            extLog.info("session has pending working-set changes for \(self.domain.identifier.rawValue, privacy: .public); signalling the working set")
            NSFileProviderManager(for: domain)?.signalEnumerator(for: .workingSet) { error in
                if let error { extLog.error("signal working set: \(error.localizedDescription, privacy: .public)") }
            }
        }

        // A pinned-manifest domain's view never changes (prompts/054), so the
        // external-change poll timer has nothing to ever detect — skip it
        // entirely rather than firing it for a permanent no-op.
        if !s.isPinned {
            startPollTimerLocked()
        }

        return s
    }

    /// The session opened in the other mode than the items were last
    /// reported in (prompts/135): r/w configured but r/o because the
    /// KopiaWriter is off, or back. fileproviderd still holds the old
    /// capabilities, so a shell write into a r/o mount would succeed on disk
    /// and be retried forever. Signal the working set: its feed re-reports
    /// every item with the new capabilities. Back in r/w, also lift the
    /// back-off on items refused with .cannotSynchronize while r/o, so they
    /// upload now.
    private func noteModeChanged(_ s: DomainSession) {
        extLog.info("capabilities changed for \(self.domain.identifier.rawValue, privacy: .public): now \(s.isReadOnly ? "read-only" : "read-write", privacy: .public); re-reporting items")
        guard let manager = NSFileProviderManager(for: domain) else { return }
        manager.signalEnumerator(for: .workingSet) { error in
            if let error { extLog.error("signal working set: \(error.localizedDescription, privacy: .public)") }
        }
        if !s.isReadOnly {
            manager.signalErrorResolved(NSFileProviderError(.cannotSynchronize)) { error in
                if let error { extLog.error("signalErrorResolved: \(error.localizedDescription, privacy: .public)") }
            }
        }
    }

    public func invalidate() {
        sessionLock.lock()
        defer { sessionLock.unlock() }
        extLog.info("invalidate for \(self.domain.identifier.rawValue, privacy: .public)")
        pollTimer?.cancel()
        pollTimer = nil
        if let s = cachedSession {
            Self.noteSession(s, opened: false)
            // prompts/156: a KopiaWriter session outlives this Provider. Detach
            // it (no flush, no upload wait under sessionLock); the next
            // Provider adopts it. An in-process session closes, which persists
            // its pending working-set changes for the next open (prompts/160).
            extLog.info("invalidate: \(s.viaWriter ? "detaching" : "closing", privacy: .public) session \(s.handle)")
            s.release()
        }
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

            if Faults.itemNotFound(DomainSession.storeID(identifier)) {
                completionHandler(nil, NSFileProviderError(.noSuchItem))
                return
            }

            do {
                let session = try self.session()
                let ffi = try session.item(identifier: identifier)
                extLog.info("item(for:) done item=\(identifier.rawValue, privacy: .public) name=\(ffi.name, privacy: .public)")
                completionHandler(self.makeItem(ffi, from: session), nil)
            } catch {
                extLog.error("item(for:) failed item=\(identifier.rawValue, privacy: .public) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, Self.mapError(error))
            }

            progress.completedUnitCount = 1
        }

        return progress
    }

    // MARK: content

    /// How many times a fetch reads before giving up on an item that keeps
    /// changing under it (fetchConsistently).
    static let fetchAttempts = 3

    /// The bytes a fetch hands fileproviderd must match the item it hands
    /// back (prompts/120 invariant I8; the header: "If some content is
    /// returned, the item must have the corresponding version"). Reads are
    /// not ordered against edits, commits or rebases, so the item can change
    /// between the item.get and the read: an edit makes the read return the
    /// new generation's bytes (or, between two kfp_read chunks, a mix of
    /// two), a rebase the new Base's (prompts/149,
    /// gokopiafp/session/fetch_fidelity_test.go).
    ///
    /// So: item.get, read, item.get again. If the content version or size
    /// moved, the bytes may belong to either version, so they're dropped and
    /// the fetch starts over. A read that fails while the item changed (a
    /// replaced delta file, content.ensure refusing an item that just went
    /// dirty) is retried the same way. A commit in between keeps the version
    /// (prompts/050) and the bytes, so it costs no retry. Gives up after
    /// fetchAttempts with `.serverUnreachable`, which fileproviderd retries.
    func fetchConsistently<R>(_ op: String, session: DomainSession, identifier: NSFileProviderItemIdentifier,
                              resultURL: (R) -> URL, read: (FFIItem) throws -> R) throws -> (R, FFIItem) {
        func sameContent(_ a: FFIItem, _ b: FFIItem) -> Bool {
            a.version == b.version && a.size == b.size && a.type == b.type
        }

        for attempt in 1...Self.fetchAttempts {
            let before = try session.item(identifier: identifier)
            fetchHookBeforeRead?(before)

            let result: R
            do {
                result = try read(before)
            } catch {
                guard attempt < Self.fetchAttempts,
                      let now = try? session.item(identifier: identifier), !sameContent(before, now) else {
                    throw error
                }

                extLog.info("\(op, privacy: .public) item=\(identifier.rawValue, privacy: .public) changed during a failed read (version \(before.version, privacy: .public) size \(before.size) -> version \(now.version, privacy: .public) size \(now.size)), attempt \(attempt)/\(Self.fetchAttempts): \(error.localizedDescription, privacy: .public)")
                continue
            }

            let after = try session.item(identifier: identifier)
            if sameContent(before, after) {
                return (result, after)
            }

            try? FileManager.default.removeItem(at: resultURL(result))
            extLog.info("\(op, privacy: .public) item=\(identifier.rawValue, privacy: .public) changed during the read (version \(before.version, privacy: .public) size \(before.size) -> version \(after.version, privacy: .public) size \(after.size)), attempt \(attempt)/\(Self.fetchAttempts)")
        }

        extLog.error("\(op, privacy: .public) item=\(identifier.rawValue, privacy: .public) kept changing during \(Self.fetchAttempts) reads; failing the fetch for fileproviderd to retry")
        throw NSFileProviderError(.serverUnreachable)
    }

    /// fetchPartialContents' result: the file, the range to report, and the
    /// aligned request (for the log).
    struct PartialFetch {
        let url: URL
        let start: Int64
        let length: Int64
        let alignedStart: Int64
        let alignedEnd: Int64
    }

    /// fileproviderd's minimal range rounded outward to `align` and clamped
    /// to [0, size]. A request at or past EOF becomes the last aligned block
    /// up to EOF, never a negative length. Same as Go's alignedRequest
    /// (gokopiafp/session/partialrange.go), whose property test covers it.
    static func alignedRequest(size: Int64, location: Int64, length: Int64, align: Int64) -> (start: Int64, end: Int64) {
        let loc = max(location, 0)
        let start = min(loc / align * align, size / align * align)
        let end = max(min((loc + max(length, 0) + align - 1) / align * align, size), start)
        return (start, end)
    }

    /// Serves the current version whatever `requestedVersion` names, and
    /// never fails with `.versionNoLongerAvailable` (prompts/163, decision
    /// 10): the header leaves requestedVersion nullable and has no strict
    /// option here, and we hold only the current version. The item returned
    /// is the one the bytes belong to (fetchConsistently).
    public func fetchContents(for itemIdentifier: NSFileProviderItemIdentifier,
                              version requestedVersion: NSFileProviderItemVersion?,
                              request: NSFileProviderRequest,
                              completionHandler: @escaping (URL?, NSFileProviderItem?, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)
        let dispatchedAt = Date()

        queue.async {
            // Brackets the whole round trip a caller (Finder, tar, ...) actually
            // waits on: item.get + scratch file + the full read loop, not just
            // the Go-side repo read. Compare against the `fetch` stats event's
            // inner Ms (prompts/design.md §9.1 / runbook §5) to localize where per-request
            // time goes — see runbook §2 "diagnosing per-request overhead".
            // queue_wait_ms (prompts/090) isolates time spent queued on
            // `queue` before this closure even started, so a large residual
            // in (elapsed_ms - internal repo Ms) that ISN'T queue_wait_ms
            // points outside our code entirely (XPC/fileproviderd), not at
            // our own dispatch-queue backpressure.
            let queueWaitMs = Self.elapsedMs(since: dispatchedAt)
            let reqStart = Date()
            extLog.info("fetchContents start item=\(itemIdentifier.rawValue, privacy: .public) queue_wait_ms=\(queueWaitMs)")
            if Faults.fetchError(DomainSession.storeID(itemIdentifier)) {
                completionHandler(nil, nil, NSFileProviderError(.serverUnreachable))
                return
            }

            // prompts/187: one fetch of an item at a time, from content.ensure
            // through the completion handler, so fileproviderd gets the
            // item's replies in the order Go chose them. A reply computed
            // against stale knowledge of what it holds can leave the file
            // unreadable until a remount.
            let itemLock = Self.itemLocks.acquire(DomainSession.storeID(itemIdentifier))
            defer { Self.itemLocks.release(itemLock) }

            do {
                let session = try self.session()
                let storeID = DomainSession.storeID(itemIdentifier)

                // prompts/190: when fileproviderd (or Finder) cancels, Go
                // stops the download and removes what it wrote. Sent from
                // another queue: this one is blocked on the call.
                let requestID = UUID().uuidString
                progress.cancellationHandler = {
                    extLog.info("fetchContents cancelled item=\(itemIdentifier.rawValue, privacy: .public) request=\(requestID, privacy: .public)")
                    DispatchQueue.global(qos: .userInitiated).async { session.cancelRequest(requestID) }
                }
                defer { progress.cancellationHandler = nil }

                // The item handed back is the one the bytes belong to
                // (fetchConsistently, prompts/149).
                let ((url, bytesReported), ffi) = try self.fetchConsistently(
                    "fetchContents", session: session, identifier: itemIdentifier, resultURL: { $0.0 }
                ) { ffi -> (URL, Int64) in
                    // A cancel between attempts: don't start another.
                    if progress.isCancelled {
                        throw CocoaError(.userCancelled)
                    }

                    // Drive Finder's circular download indicator: totalUnitCount is
                    // the file size and session.read advances completedUnitCount per
                    // chunk (P1). Guarantee it reaches 100% on success so a byte
                    // count that falls short of the estimate never leaves Finder
                    // showing a perpetually-downloading pie. Empty files complete at
                    // once (total 1/1 rather than 0/0).
                    progress.totalUnitCount = max(ffi.size, 1)

                    // ffi.type is "f", "d" or "s". fileproviderd never fetches a
                    // plain folder (it enumerates it) nor a symlink (its target
                    // rides on the item, prompts/065), so only packages and files
                    // get here; a stray plain "d" would fail in content.ensure.
                    if ffi.type == "d" && ffi.packageType != nil {
                        // A package is fetched whole, as a directory (prompts/074).
                        return (try session.materializePackage(itemID: storeID, requestID: requestID, domain: self.domain), 0)
                    } else if ffi.size == 0 {
                        // An empty file has nothing to materialize — content.ensure
                        // would reject [0,1) against a 0-byte file (there's no such
                        // range to cover), so skip it entirely rather than padding
                        // the request length the way totalUnitCount above does.
                        return (try session.makeScratchFile(domain: self.domain), 0)
                    } else if ffi.dirty == true {
                        // Dirty content can change under us via a concurrent local
                        // edit; it is never routed through the prefetch cache
                        // (prompts/018-prefetch-cache.md scope) — read the delta area
                        // directly, as before.
                        let url = try session.makeScratchFile(domain: self.domain)
                        return (url, try session.read(itemID: storeID, offset: 0, length: ffi.size, into: url, progress: progress))
                    } else {
                        // content.ensure(0, size) forces full materialization of a
                        // clean item — the fetchContents contract — but now through
                        // the shared sparse cache: a concurrent fetchPartialContents
                        // on the same item reuses the same growth, and a clone
                        // (not a fresh read) is what's handed to the completion
                        // handler (prompts/018-prefetch-cache.md).
                        let (region, clone) = try session.ensureMaterialized(itemID: storeID, offset: 0, length: ffi.size,
                                                                             requestID: requestID, domain: self.domain)
                        return (clone, region.regionEnd - region.regionStart)
                    }
                }

                progress.completedUnitCount = progress.totalUnitCount

                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.info("fetchContents done item=\(itemIdentifier.rawValue, privacy: .public) bytes=\(bytesReported) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")

                completionHandler(url, self.makeItem(ffi, from: session), nil)
            } catch {
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.error("fetchContents failed item=\(itemIdentifier.rawValue, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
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
        let dispatchedAt = Date()

        queue.async {
            // Same round-trip bracket as fetchContents (see its comment). This is
            // the path a lazily-materialized sequential reader (e.g. `tar xzf`)
            // actually drives, one aligned block at a time — logging start/end
            // here is what shows whether it's the per-request overhead or the
            // repo read itself that dominates small-block throughput.
            // queue_wait_ms: see fetchContents' comment (prompts/090).
            let queueWaitMs = Self.elapsedMs(since: dispatchedAt)
            let reqStart = Date()
            extLog.info("fetchPartialContents start item=\(itemIdentifier.rawValue, privacy: .public) requested=[\(requestedRange.location), \(requestedRange.location + requestedRange.length)) align=\(alignment) queue_wait_ms=\(queueWaitMs)")
            if Faults.fetchError(DomainSession.storeID(itemIdentifier)) {
                completionHandler(nil, nil, NSRange(), [], NSFileProviderError(.serverUnreachable))
                return
            }

            // prompts/187: one fetch of an item at a time, from content.ensure
            // through the completion handler, so fileproviderd gets the
            // item's replies in the order Go chose them. A reply computed
            // against stale knowledge of what it holds can leave the file
            // unreadable until a remount.
            let itemLock = Self.itemLocks.acquire(DomainSession.storeID(itemIdentifier))
            defer { Self.itemLocks.release(itemLock) }

            do {
                let session = try self.session()
                let storeID = DomainSession.storeID(itemIdentifier)
                let align = max(Int64(alignment), 1)

                // The item handed back is the one the bytes belong to
                // (fetchConsistently, prompts/149).
                let (fetched, ffi) = try self.fetchConsistently(
                    "fetchPartialContents", session: session, identifier: itemIdentifier, resultURL: { $0.url }
                ) { ffi -> PartialFetch in
                    // .strictVersioning: "any other content version than the
                    // requested one will be discarded. If the provider cannot
                    // supply this version, it should fail with
                    // NSFileProviderErrorVersionNoLongerAvailable" (prompts/163,
                    // decision 9). We hold only the current version, so a
                    // mismatch fails before reading. An edit during the read
                    // makes fetchConsistently start over, and the next attempt
                    // fails here. Without the flag (the first materialization
                    // of a dataless file) the current version is served.
                    if options.contains(.strictVersioning),
                       self.makeItem(ffi, from: session).itemVersion.contentVersion != requestedVersion.contentVersion {
                        extLog.info("fetchPartialContents item=\(itemIdentifier.rawValue, privacy: .public) strict version mismatch (have \(ffi.version, privacy: .public)); versionNoLongerAvailable")
                        throw NSFileProviderError(.versionNoLongerAvailable)
                    }

                    // Align the requested range outward, clamped to the file;
                    // a request at or past EOF becomes the last aligned block
                    // up to EOF. Mirrors Go's alignedRequest (session/partialrange.go),
                    // which does this for the clean path below.
                    let (start, end) = Self.alignedRequest(size: ffi.size, location: Int64(requestedRange.location),
                                                           length: Int64(requestedRange.length), align: align)
                    let length = end - start

                    progress.totalUnitCount = max(length, 1)

                    if ffi.size == 0 {
                        // An empty file has nothing to fetch: hand back an empty
                        // scratch file for [0,0), as fetchContents does. Going
                        // through the prefetch cache here used to return a cache
                        // path that was never created (prompts/136).
                        return PartialFetch(url: try session.makeScratchFile(domain: self.domain),
                                            start: 0, length: 0, alignedStart: start, alignedEnd: end)
                    } else if ffi.dirty == true {
                        // Dirty content: a direct read from the delta area
                        // (prompts/018-prefetch-cache.md scope — never cached),
                        // of the whole file. fileproviderd rejects a partial
                        // reply under 32 MiB for good (prompts/187), and the
                        // prefetch cache's reply rule doesn't cover dirty items.
                        let url = try session.makeScratchFile(domain: self.domain)
                        progress.totalUnitCount = max(ffi.size, 1)
                        _ = try session.read(itemID: storeID, offset: 0, length: ffi.size, into: url, progress: progress)
                        return PartialFetch(url: url, start: 0, length: ffi.size, alignedStart: start, alignedEnd: end)
                    } else {
                        // Materialize the range Go chose and hand back a clone.
                        // Go aligns the request (prompts/149) and picks the range
                        // to report from what fileproviderd already holds
                        // (prefetch.ReplyRange, prompts/187): at least 32 MiB,
                        // never below or inside a held range without covering
                        // it. It is reported exactly as returned; any other
                        // range can leave the file unreadable until a remount.
                        let (region, clone) = try session.ensureMaterialized(
                            itemID: storeID, offset: Int64(requestedRange.location), length: Int64(requestedRange.length),
                            alignment: align, domain: self.domain)
                        return PartialFetch(url: clone, start: region.regionStart,
                                            length: region.regionEnd - region.regionStart,
                                            alignedStart: start, alignedEnd: end)
                    }
                }
                let url = fetched.url, reportedStart = fetched.start, reportedLength = fetched.length
                let start = fetched.alignedStart, end = fetched.alignedEnd

                // guarantee the indicator completes for this range (P1)
                progress.completedUnitCount = progress.totalUnitCount

                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.info("fetchPartialContents done item=\(ffi.name, privacy: .public) aligned=[\(start), \(end)) region=[\(reportedStart), \(reportedStart + reportedLength)) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")

                // .knownSparseRanges marks the whole file materialized; the
                // header ignores it unless the range is [0, EOF], so it is set
                // exactly then (prompts/163, decision 11).
                let flags: NSFileProviderMaterializationFlags =
                    reportedStart == 0 && reportedLength == ffi.size ? .knownSparseRanges : []

                completionHandler(url, self.makeItem(ffi, from: session),
                                  NSRange(location: Int(reportedStart), length: Int(reportedLength)),
                                  flags, nil)
            } catch {
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.error("fetchPartialContents failed item=\(itemIdentifier.rawValue, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(nil, nil, NSRange(location: 0, length: 0), [], Self.mapError(error))
            }
        }

        return progress
    }

    /// Per-item fetch serialization (prompts/187).
    static let itemLocks = ItemLocks()

    // MARK: item construction

    /// The Item for ffi, with the capabilities of the session that answered
    /// it. Never session() again: that can fail, or wait ~30 s for the
    /// writer (prompts/135), and a read-only answer for a r/w item is never
    /// corrected, since capsMode records only the session's own mode
    /// (121 item 12, prompts/146).
    func makeItem(_ ffi: FFIItem, from session: DomainSession) -> Item {
        Item(ffi, readOnlyDomain: session.isReadOnly)
    }

    // MARK: mutations (design §7)

    /// Whether an incoming `createItem` request describes a directory.
    /// prompts/074: `itemTemplate.contentType?.conforms(to: .folder)` alone
    /// is unreliable — macOS's UTType machinery can resolve an unfamiliar
    /// directory extension (e.g. the old-style Cocoa nib-bundle extension
    /// `.nib`) to a dynamic UTType that conforms to neither `.folder` nor
    /// even `.directory`. Confirmed live: a real on-disk directory named
    /// "MainMenu.nib" was asked to be created as `type: "f"`, and the Go
    /// write path failed permanently (EISDIR) trying to read directory
    /// content as a file — an un-throttled retry loop that starved
    /// `fileproviderd` machine-wide for 13+ hours.
    static func isDirectory(contentType: UTType?, url: URL?) -> Bool {
        if let url,
           let values = try? url.resourceValues(forKeys: [.isDirectoryKey]),
           let isDir = values.isDirectory {
            return isDir
        }

        return contentType?.conforms(to: .folder) ?? false
    }

    /// Whether an incoming `createItem` request describes a symlink.
    /// prompts/085 Bug 1: the framework never hands a byte-stream `contents:`
    /// URL for a symlink template — a symlink's "content" is its target path,
    /// not a stream — so `url` is always nil here and the old file-branch
    /// fallback tried (and permanently failed) to open that nil path as file
    /// content, feeding an unthrottled retry storm. `symlinkTargetPath` is the
    /// framework-provided signal (same property Item.swift already surfaces
    /// on the read path, prompts/065) and is authoritative when present.
    static func isSymlink(contentType: UTType?, symlinkTargetPath: String?) -> Bool {
        if symlinkTargetPath != nil {
            return true
        }

        return contentType?.conforms(to: .symbolicLink) ?? false
    }

    /// Copies the item's extended attributes, Finder tags and the owner's
    /// permission bits into create/modify arguments when fileproviderd says
    /// they are among the fields it sent (prompts/112, 111). current is the
    /// stored xattr set (empty for a create): the xattrs fileproviderd never
    /// sees are kept (Item.mergedXattrs). Logs what arrives, which is how the
    /// live check sees which xattrs fileproviderd syncs and how tags arrive.
    static func applyMetadata(from item: NSFileProviderItem, fields: NSFileProviderItemFields,
                              current: [String: Data],
                              xattrs: inout [String: Data]?, userMode: inout UInt32?) {
        let received: [String: Data]? = item.extendedAttributes ?? nil
        let tagData: Data? = item.tagData ?? nil

        if let merged = Item.mergedXattrs(current: current, extendedAttributes: received, tagData: tagData, fields: fields) {
            xattrs = merged
            let receivedNames = (received ?? [:]).keys.sorted().joined(separator: ",")
            let tagPrefix = tagData.map { String(decoding: $0.prefix(6), as: UTF8.self) } ?? "-"
            extLog.info("item metadata fields=\(fields.rawValue) xattrs=\(fields.contains(.extendedAttributes)) received=\(receivedNames, privacy: .public) tagData=\(fields.contains(.tagData)) tagBytes=\(tagData?.count ?? 0) storedTagBytes=\(merged[Item.userTagsXattr]?.count ?? 0) tagPrefix=\(tagPrefix, privacy: .public) stored=\(merged.keys.sorted().joined(separator: ","), privacy: .public)")
        }

        if fields.contains(.fileSystemFlags), let flags = item.fileSystemFlags ?? nil {
            userMode = Item.userMode(flags)
        }
    }

    public func createItem(basedOn itemTemplate: NSFileProviderItem,
                           fields: NSFileProviderItemFields,
                           contents url: URL?,
                           options: NSFileProviderCreateItemOptions = [],
                           request: NSFileProviderRequest,
                           completionHandler: @escaping (NSFileProviderItem?, NSFileProviderItemFields, Bool, Error?) -> Void) -> Progress {
        let progress = Progress(totalUnitCount: 1)
        let dispatchedAt = Date()

        queue.async {
            // queue_wait_ms/elapsed_ms (prompts/090): this write path had no
            // timing at all before — unlike the fetch methods, which log both
            // via the same fields for the same reason (see fetchContents).
            let queueWaitMs = Self.elapsedMs(since: dispatchedAt)
            let reqStart = Date()

            let parentID = DomainSession.storeID(itemTemplate.parentItemIdentifier)
            let isDir = Self.isDirectory(contentType: itemTemplate.contentType, url: url)
            // itemTemplate.symlinkTargetPath is an @optional ObjC protocol
            // property returning String? — Swift bridges that as String??
            // (outer optional: accessor present at all; inner: nil target).
            // Flatten with `?? nil` rather than double-unwrapping by hand.
            let symlinkTargetPath: String? = itemTemplate.symlinkTargetPath ?? nil
            let isSymlink = !isDir && Self.isSymlink(contentType: itemTemplate.contentType, symlinkTargetPath: symlinkTargetPath)
            let type = isDir ? "d" : (isSymlink ? "s" : "f")
            // Folders never come with contents; a directory that does is a
            // package handed over whole (prompts/074).
            let packageType = isDir && url != nil ? (itemTemplate.contentType?.identifier ?? UTType.package.identifier) : nil
            let mayAlreadyExist = options.contains(.mayAlreadyExist)
            // .deletionConflicted: the template carries the ID of the item we
            // deleted; the re-created item gets a new ID like any create.
            // Item IDs are never reused (prompts/164 decision 7).
            let deletionConflicted = options.contains(.deletionConflicted)
            // A reimport (.mayAlreadyExist) is rare and is what prompts/154
            // has to see live: logged at .error, which the log store keeps
            // (.info lines don't last a day on the host, prompts/150).
            let startLevel: OSLogType = mayAlreadyExist ? .error : .info
            extLog.log(level: startLevel, "createItem start name=\(itemTemplate.filename, privacy: .public) parent=\(parentID, privacy: .public) type=\(type, privacy: .public) hasContent=\(url != nil) mayAlreadyExist=\(mayAlreadyExist) deletionConflicted=\(deletionConflicted) templateID=\(itemTemplate.itemIdentifier.rawValue, privacy: .public) queue_wait_ms=\(queueWaitMs)")

            do {
                let session = try self.session()

                var args = DomainSession.CreateArgs(
                    parentID: parentID,
                    name: itemTemplate.filename,
                    type: type,
                    contentPath: url?.path,
                    modTime: itemTemplate.contentModificationDate ?? nil,
                    symlinkTarget: isSymlink ? symlinkTargetPath : nil,
                    packageType: packageType)
                Self.applyMetadata(from: itemTemplate, fields: fields, current: [:],
                                   xattrs: &args.xattrs, userMode: &args.userMode)
                if mayAlreadyExist {
                    args.mayAlreadyExist = true
                    let size: NSNumber? = itemTemplate.documentSize ?? nil
                    args.size = size?.int64Value
                }

                let answer = try session.createOrMatchItem(args)
                guard let ffi = answer.item else {
                    // A reimport of a file without contents (dataless on
                    // disk) that matches no item: the header asks for a nil
                    // item, with no error (prompts/154).
                    let elapsedMs = Self.elapsedMs(since: reqStart)
                    extLog.error("createItem done name=\(itemTemplate.filename, privacy: .public) parent=\(parentID, privacy: .public) reimport=\(answer.reimport ?? "?", privacy: .public) (unmatched, no item) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")
                    completionHandler(nil, [], false, nil)
                    progress.completedUnitCount = 1
                    return
                }

                let elapsedMs = Self.elapsedMs(since: reqStart)
                if let reimport = answer.reimport {
                    extLog.error("createItem done item=\(ffi.id, privacy: .public) name=\(ffi.name, privacy: .public) parent=\(ffi.parent, privacy: .public) reimport=\(reimport, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")
                } else {
                    extLog.info("createItem done item=\(ffi.id, privacy: .public) name=\(ffi.name, privacy: .public) parent=\(ffi.parent, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")
                }
                // stillPendingFields is always empty: every field is stored or
                // answered as stored, never a partial pending set (164
                // decision 5).
                completionHandler(self.makeItem(ffi, from: session), [], false, nil)
            } catch {
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.error("createItem failed name=\(itemTemplate.filename, privacy: .public) parent=\(parentID, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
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
        let dispatchedAt = Date()

        queue.async {
            // queue_wait_ms/elapsed_ms: see createItem's comment (prompts/090).
            let queueWaitMs = Self.elapsedMs(since: dispatchedAt)
            let reqStart = Date()

            let itemID = DomainSession.storeID(item.itemIdentifier)
            let renaming = changedFields.contains(.filename)
            let reparenting = changedFields.contains(.parentItemIdentifier)
            let newParentID = reparenting ? DomainSession.storeID(item.parentItemIdentifier) : nil
            extLog.info("modifyItem start item=\(itemID, privacy: .public) fields=\(changedFields.rawValue) rename=\(renaming) name=\(item.filename, privacy: .public) reparent=\(reparenting) newParent=\(newParentID ?? "-", privacy: .public) contents=\(changedFields.contains(.contents)) queue_wait_ms=\(queueWaitMs)")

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
                    args.packageType = item.contentType?.identifier
                } else if changedFields.contains(.contentModificationDate) {
                    // A date alone (`touch -t`, fields=192): Go stores it on
                    // its own. Dropped before, so the answer carried the old
                    // date and fileproviderd put it back on disk (prompts/143).
                    args.modTime = item.contentModificationDate ?? nil
                }
                // The xattr merge keeps the xattrs fileproviderd never sees,
                // so it needs what is stored now.
                let syncsXattrs = changedFields.contains(.extendedAttributes) || changedFields.contains(.tagData)
                let current = syncsXattrs ? (try session.item(identifier: item.itemIdentifier).xattrs ?? [:]) : [:]
                Self.applyMetadata(from: item, fields: changedFields, current: current,
                                   xattrs: &args.xattrs, userMode: &args.userMode)

                let ffi = try session.modifyItem(args)
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.info("modifyItem done item=\(ffi.id, privacy: .public) name=\(ffi.name, privacy: .public) parent=\(ffi.parent, privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")
                // stillPendingFields is always empty, never a partial set: a
                // strict subset asks fileproviderd to retry those fields
                // (the 119 loop shape); only the whole changedFields means
                // "unsupported". Fields we don't store (creationDate,
                // lastUsedDate, favoriteRank, typeAndCreator, hidden) are
                // answered as stored (164 decision 5).
                completionHandler(self.makeItem(ffi, from: session), [], false, nil)
            } catch {
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.error("modifyItem failed item=\(itemID, privacy: .public) rename=\(renaming) reparent=\(reparenting) newParent=\(newParentID ?? "-", privacy: .public) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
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
        let dispatchedAt = Date()

        queue.async {
            // queue_wait_ms/elapsed_ms: see createItem's comment (prompts/090).
            let queueWaitMs = Self.elapsedMs(since: dispatchedAt)
            let reqStart = Date()

            let itemID = DomainSession.storeID(itemIdentifier)
            let recursive = options.contains(.recursive)
            // The version fileproviderd deletes: when a rebase has changed a
            // clean file since, Go refuses (.deletionRejected), so another
            // client's edit isn't dropped by a stale delete (prompts/164
            // decision 8). A fault-injected version (Debug) isn't ours.
            var baseVersion: String? = String(decoding: version.contentVersion, as: UTF8.self)
            if baseVersion == "fault-stale" {
                baseVersion = nil
            }
            extLog.info("deleteItem start item=\(itemID, privacy: .public) recursive=\(recursive) baseVersion=\(baseVersion ?? "-", privacy: .public) queue_wait_ms=\(queueWaitMs)")

            var session: DomainSession?
            do {
                let s = try self.session()
                session = s
                try s.deleteItem(itemID, recursive: recursive, baseVersion: baseVersion)
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.info("deleteItem done item=\(itemID, privacy: .public) recursive=\(recursive) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs)")
                completionHandler(nil)
            } catch {
                let elapsedMs = Self.elapsedMs(since: reqStart)
                extLog.error("deleteItem failed item=\(itemID, privacy: .public) recursive=\(recursive) queue_wait_ms=\(queueWaitMs) elapsed_ms=\(elapsedMs) error=\(error.localizedDescription, privacy: .public)")
                completionHandler(self.mapDeleteError(error, itemIdentifier: itemIdentifier, session: session))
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
                    let rwDomains = DomainConfig.loadAll().filter { !$0.readOnly }

                    guard let (sibling, graftAtRoot) = Self.resolvePutBackDestination(
                        rwDomains: rwDomains, matchingSource: session.config.source) else {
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
                        let dirPath = graftAtRoot ? "" : resolved.dirPath
                        try PutBackXPC.accept(dirPath: dirPath, dirEntryJSON: resolved.dirEntry,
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
        case "org.liqui.kopiabrowser.action.AuditSubtree":
            // prompts/151 (120 sub-prompt Z): read-only. Off `queue`: it
            // waits on fileproviderd's materialized and pending enumerators.
            DispatchQueue.global(qos: .utility).async {
                do {
                    let url = try self.auditSubtree(itemIdentifiers.first ?? .rootContainer)
                    extLog.info("performAction AuditSubtree done: \(url.path, privacy: .public)")
                    completionHandler(nil)
                } catch {
                    extLog.error("performAction AuditSubtree failed: \(error.localizedDescription, privacy: .public)")
                    completionHandler(Self.mapError(error))
                }
            }
        case "org.liqui.kopiabrowser.action.EvictHierarchy":
            // Real progress, not the placeholder every other action here
            // returns: this can mean thousands of evictItem calls, so
            // Finder should show actual completion, not an indeterminate
            // spinner. totalUnitCount starts at 1 (unknown yet) and is
            // corrected below once each root's candidate count is known —
            // Progress supports updating totalUnitCount after creation,
            // this isn't a snapshot taken at return time.
            let progress = Progress(totalUnitCount: 1)

            // Off `queue` deliberately (see evictionQueue's own doc
            // comment): a bulk sweep must never contend with live
            // FileProvider request traffic for the same thread pool.
            evictHierarchy(itemIdentifiers, progress: progress, completionHandler: completionHandler)

            return progress
        default:
            completionHandler(NSError(domain: NSCocoaErrorDomain, code: NSFeatureUnsupportedError))
        }

        return Progress()
    }

    /// prompts/076's EvictHierarchy action: evict every evictable item under
    /// each identifier, then drop their prefetch cache entries. Shared by
    /// performAction and the app's `--evict-hierarchy <path>` scripting hook
    /// (prompts/179's guest check), so a shell can run the real action.
    func evictHierarchy(_ itemIdentifiers: [NSFileProviderItemIdentifier], progress: Progress,
                        report: ((String) -> Void)? = nil,
                        completionHandler: @escaping (Error?) -> Void) {
        evictionQueue.async {
            do {
                let session = try self.session()
                var evicted = 0, failed = 0, skippedDirty = 0, hardLinked = 0
                var folderSelected = false

                for identifier in itemIdentifiers {
                    let result = try session.evictableDescendants(of: identifier)
                    folderSelected = folderSelected || result.candidates != [identifier.rawValue]
                    skippedDirty += result.skippedDirty.count
                    progress.totalUnitCount += Int64(result.candidates.count)

                    let group = DispatchGroup()
                    // Was a bare `8`, invented with no real justification
                    // (a comment cited prompts/079/089 as precedent, but
                    // neither actually specifies a number — found live,
                    // 2026-09-14/15, after 8 turned out to sustain only
                    // ~3.2 evictItem/sec against real fileproviderd
                    // load, ~9.5h to work through one large selection).
                    // `DirectoryEnumerator.defaultPageSize` is this
                    // project's actual established precedent for "how
                    // much to hand fileproviderd at once" (falls back
                    // from `observer.suggestedPageSize`/`suggestedBatchSize`
                    // when the OS doesn't specify one) — evictItem has
                    // no equivalent OS-suggested batch size to honor, so
                    // reusing that constant here is a deliberate match
                    // to established convention, not a fresh guess.
                    let inFlight = DispatchSemaphore(value: DirectoryEnumerator.defaultPageSize)
                    let tally = NSLock()
                    var evictedIDs: [String] = []
                    var hardLinkedIDs: [String] = []

                    for candidateID in result.candidates {
                        inFlight.wait()
                        group.enter()

                        NSFileProviderManager(for: self.domain)?.evictItem(
                            identifier: DomainSession.fpID(candidateID)) { error in
                            tally.lock()
                            // A no-op on an already-dataless file is
                            // assumed to report success too (not
                            // independently confirmed — no known
                            // distinct error code for "already
                            // evicted" to key a third bucket off) —
                            // folded into "evicted" either way.
                            if let error {
                                failed += 1
                                let linked = Self.isHardLinkEvictionError(error)
                                if linked {
                                    hardLinked += 1
                                    hardLinkedIDs.append(candidateID)
                                }
                                let nsError = error as NSError
                                extLog.error("performAction EvictHierarchy: evictItem failed item=\(candidateID, privacy: .public) domain=\(nsError.domain, privacy: .public) code=\(nsError.code) hardLinked=\(linked) error=\(error.localizedDescription, privacy: .public)")
                            } else {
                                evicted += 1
                                evictedIDs.append(candidateID)
                            }
                            tally.unlock()

                            progress.completedUnitCount += 1
                            inFlight.signal()
                            group.leave()
                        }
                    }

                    group.wait()

                    self.logHardLinkedItems(hardLinkedIDs)

                    // prompts/076's 2026-09-14 fix: evictItem only frees
                    // the FileProvider-managed copy. Without this, the
                    // prefetch cache's own resident copy (if any) of
                    // every "evicted" file keeps consuming disk
                    // completely independent of what just happened
                    // above — confirmed live (a 33GB prefetch cache
                    // barely shrank after a real bulk eviction).
                    do {
                        try session.evictFromPrefetchCache(itemIDs: evictedIDs)
                    } catch {
                        extLog.error("performAction EvictHierarchy: prefetch cache cleanup failed: \(error.localizedDescription, privacy: .public)")
                    }
                }

                extLog.info("performAction EvictHierarchy done: evicted=\(evicted) skippedDirty=\(skippedDirty) failed=\(failed) hardLinked=\(hardLinked)")
                report?("evicted=\(evicted) skippedDirty=\(skippedDirty) failed=\(failed) hardLinked=\(hardLinked)")
                completionHandler(hardLinked > 0 ? Self.hardLinkEvictionError(Self.hardLinkEvictionMessage(count: hardLinked, evicted: evicted, folderSelected: folderSelected)) : nil)
            } catch {
                extLog.error("performAction EvictHierarchy failed: \(error.localizedDescription, privacy: .public)")
                completionHandler(Self.mapError(error))
            }
        }
    }

    /// Whether an evictItem failure is fileproviderd refusing a file with
    /// several hard links (prompts/116). The SDK documents this as
    /// NSPOSIXErrorDomain EMLINK, on the error itself for a file, or among
    /// the underlying errors of NSFileProviderError.nonEvictableChildren for
    /// a directory (NSFileProviderManager.h, evictItem; NSFileProviderError.h).
    static func isHardLinkEvictionError(_ error: Error) -> Bool {
        let nsError = error as NSError
        if nsError.domain == NSPOSIXErrorDomain && nsError.code == Int(EMLINK) {
            return true
        }
        return nsError.underlyingErrors.contains { isHardLinkEvictionError($0) }
    }

    /// prompts/116: what the user is told when EvictHierarchy couldn't evict
    /// files with several hard links. The rest of the selection is evicted
    /// anyway, since it's safe, so this says so.
    static func hardLinkEvictionMessage(count: Int, evicted: Int, folderSelected: Bool) -> String {
        var message = "Can’t evict this \(folderSelected ? "folder" : "file") because multi-linked files would be lost."
        if folderSelected {
            message += evicted > 0 ? " Kept \(count) on disk; evicted \(evicted)." : " Kept \(count) on disk."
        }
        return message
    }

    /// Finder shows this error's description. The framework rejects an error in
    /// a domain of our own and substitutes "Couldn't communicate with a helper
    /// application", and it did the same for NSPOSIXErrorDomain (found live).
    static func hardLinkEvictionError(_ message: String) -> NSError {
        NSError(domain: NSFileProviderErrorDomain,
                code: NSFileProviderError.nonEvictableChildren.rawValue,
                userInfo: [NSLocalizedDescriptionKey: message])
    }

    /// prompts/116: a hard link added inside the mount never reaches us as a
    /// createItem, so its other names are missing from the store. The link
    /// source still refuses eviction, which is the one signal we get. Logs
    /// each such item's on-disk path and link count, read with lstat through
    /// getUserVisibleURL, so the user can find the tree (and check it with
    /// linkaudit). Unverified live: whether the extension may read the
    /// user-visible location this way is part of 116's live checklist.
    /// Capped, since this is diagnostics only.
    private func logHardLinkedItems(_ itemIDs: [String]) {
        guard let manager = NSFileProviderManager(for: domain) else { return }

        for itemID in itemIDs.prefix(20) {
            manager.getUserVisibleURL(for: DomainSession.fpID(itemID)) { url, error in
                guard let url else {
                    extLog.error("hard-linked item=\(itemID, privacy: .public): getUserVisibleURL failed: \(error?.localizedDescription ?? "nil", privacy: .public)")
                    return
                }

                let scoped = url.startAccessingSecurityScopedResource()
                defer { if scoped { url.stopAccessingSecurityScopedResource() } }

                var st = stat()
                if lstat(url.path, &st) == 0 {
                    extLog.error("hard-linked item=\(itemID, privacy: .public) nlink=\(st.st_nlink) path=\(url.path, privacy: .public): its other links are not in the store (prompts/116)")
                } else {
                    extLog.error("hard-linked item=\(itemID, privacy: .public) path=\(url.path, privacy: .public): lstat failed errno=\(errno) scoped=\(scoped)")
                }
            }
        }
    }

    // Cross-process XPC dance (getService/NSFileProviderServicing) for
    // carrying a resolved put-back item to a destination domain's own
    // process now lives in the shared `PutBackXPC.accept` (PutBackService.swift,
    // prompts/063) — reused as-is here, not duplicated, so this action and
    // the Share-Extension-driven "Put Back To…" (app/PutBackShare) share one
    // bug surface.

    /// Picks the `PutBack` action's destination and path policy (2026-08-28
    /// tweak, prompts/063): with exactly one r/w domain configured at all,
    /// there is no destination to disambiguate — use it unconditionally
    /// (regardless of source match) and graft at its root, the same
    /// "there's only one place for this to go" simplification
    /// `PutBackShare` uses, rather than recreating the original relative
    /// path (path recreation is specifically for the "restore to where
    /// this came from" semantic, which doesn't apply once source no longer
    /// has to match). With two or more r/w domains the ambiguity is real,
    /// so fall back to the original same-source-only lookup and
    /// path-preserving graft, unchanged. `nil` means no destination could
    /// be resolved at all (the caller's existing "open it first" error).
    /// A free function (not inline in `performAction`) purely so it's
    /// independently unit-testable without needing a live session/XPC.
    static func resolvePutBackDestination(rwDomains: [DomainConfig], matchingSource source: String)
        -> (domain: DomainConfig, graftAtRoot: Bool)? {
        if rwDomains.count == 1 {
            return (rwDomains[0], true)
        }
        if let matched = rwDomains.first(where: { $0.source == source }) {
            return (matched, false)
        }
        return nil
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

    /// deleteItem's error. A refusal on a r/o mount is .deletionRejected,
    /// carrying the item when it can be read: fileproviderd then puts the
    /// item back on disk (NSFileProviderReplicatedExtension.h, deleteItem).
    /// session is the one that refused (nil if none opened), so the item is
    /// read from it and carries its capabilities.
    func mapDeleteError(_ error: Error, itemIdentifier: NSFileProviderItemIdentifier,
                        session: DomainSession?) -> Error {
        guard Self.isDeletionRefusal(error) else { return Self.mapError(error) }
        if let session, let ffi = try? session.item(identifier: itemIdentifier) {
            return NSError.fileProviderErrorForRejectedDeletion(of: makeItem(ffi, from: session))
        }
        return Self.mapError(error, deleting: true)
    }

    /// A delete refused for good: on a r/o mount, or of the root
    /// ("refused", prompts/153).
    static func isDeletionRefusal(_ error: Error) -> Bool {
        let code = (error as? KopiaFFI.FFIError)?.code
        return code == "read-only" || code == "refused"
    }

    /// Message on a refused write to a r/o mount; fileproviderd shows it.
    static let readOnlyMessage = "This KopiaBrowser mount is read-only. Turn on the KopiaWriter (or the mount's read-write mode) to save changes."

    /// No error may map to `.syncAnchorExpired`: fileproviderd retries it
    /// at once with no backoff (prompts/144, 080 E14(e): 21,178
    /// enumerateChanges calls in 89 s).
    static func mapError(_ error: Error, deleting: Bool = false) -> Error {
        if let ffi = error as? KopiaFFI.FFIError {
            switch ffi.code {
            case "not-found":
                return NSFileProviderError(.noSuchItem)
            case "bad-handle":
                // prompts/167: the session was closed under this request
                // (sessionClosedUnderUs has dropped it). Transient: the
                // retry opens a fresh session. Never .notAuthenticated,
                // which asks for a sign-in nothing resolves.
                return NSFileProviderError(.serverUnreachable)
            case "bad-password", "repo-not-found":
                // credentials/config problem the user must fix in the app
                return NSFileProviderError(.notAuthenticated)
            case "read-only":
                // prompts/135: a write refused because the mount is r/o.
                // Never .noSuchItem: on modifyItem that tells fileproviderd
                // to delete the item on disk, which it re-creates, so it
                // retried forever. createItem/modifyItem: .cannotSynchronize
                // keeps the local change, shows an error, and stops retrying
                // until the item changes on disk or signalErrorResolved
                // (noteModeChanged, when the mount is r/w again).
                // deleteItem: .deletionRejected puts the item back.
                if deleting {
                    return NSFileProviderError(.deletionRejected)
                }
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.cannotSynchronize.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: readOnlyMessage])
            case "repo-unreachable":
                return NSFileProviderError(.serverUnreachable)
            case "canceled":
                // prompts/190: the fetch's progress was cancelled
                // (fetchContents sent request.cancel); the caller asked
                // for this.
                return CocoaError(.userCancelled)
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
            case "refused":
                // prompts/153: a request that never succeeds. A move that
                // would make a cycle or put the item under a file or a
                // deleted directory: .cannotSynchronize keeps the local
                // change, shows an error and stops retrying until the item
                // changes on disk. Deleting the root: .deletionRejected.
                if deleting {
                    return NSFileProviderError(.deletionRejected)
                }
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.cannotSynchronize.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: ffi.localizedDescription])
            case "backing-gone", "read--6":
                // prompts/075: the pinned manifest, the source's snapshots, or
                // the file's content object is gone from the repository
                // (deleted, then collected by maintenance). Permanent, so
                // never .serverUnreachable, whose retries are the storm risk
                // 074 hit. "read--6" is kfp_read's ReadErrGone (-6).
                // NOT VERIFIED LIVE: how fileproviderd treats .cannotSynchronize
                // on fetchContents / domain open (check in the VM).
                return NSFileProviderError(.cannotSynchronize)
            default:
                return NSError(domain: NSFileProviderErrorDomain,
                               code: NSFileProviderError.serverUnreachable.rawValue,
                               userInfo: [NSLocalizedDescriptionKey: ffi.localizedDescription])
            }
        }

        return error
    }
}


// MARK: fault injection (prompts/080 E14; Debug builds only)

/// Deliberately wrong answers to fileproviderd, to see how its database
/// records them (prompts/080 E14). Debug only: Release has no such code.
/// Driven by `<App Group container>/faults.json`, read at each check (a
/// missing or unreadable file means no faults), e.g.
///
///     {"itemNotFound": ["i5"], "fetchError": ["i10"],
///      "staleVersion": ["i12"], "anchorExpiredUntil": 1794230000}
///
/// - itemNotFound: item(for:) answers noSuchItem for these store IDs.
/// - fetchError: fetchContents/fetchPartialContents fail with
///   serverUnreachable (retryable) for these.
/// - staleVersion: these (store IDs or file names) report the content
///   version "fault-stale" whatever their content is.
/// - anchorExpiredUntil: until this Unix time, the working set's
///   enumerateChanges fails with syncAnchorExpired.
///
/// Guest only (runbook §10); remove the file and `make vm-fixture` after.
enum Faults {
    struct Config: Decodable {
        var itemNotFound: [String]?
        var fetchError: [String]?
        var staleVersion: [String]?
        var anchorExpiredUntil: Double?
        /// prompts/162 guest check: the Provider exits (`_exit`) right after
        /// a non-empty working-set reply arrives, before it is handed to
        /// fileproviderd, until this time (epoch seconds). One shot: it
        /// rewrites faults.json first, keeping only feedBatchSize. With exitAfterRebaseFeedReplyOnly, only
        /// a reply carrying rebase changes.
        var exitAfterFeedReplyUntil: Double?
        var exitAfterRebaseFeedReplyOnly: Bool?
        /// prompts/162 guest check: pass this batch size to Go instead of the
        /// observer's suggestedBatchSize, so a small change pages.
        var feedBatchSize: Int?
    }

    static var config: Config? {
        #if DEBUG
        guard let url = Shared.containerURL?.appendingPathComponent("faults.json"),
              let data = try? Data(contentsOf: url) else {
            return nil
        }
        return try? JSONDecoder().decode(Config.self, from: data)
        #else
        return nil
        #endif
    }

    static func itemNotFound(_ id: String) -> Bool { hit(config?.itemNotFound, id, "itemNotFound") }
    static func fetchError(_ id: String) -> Bool { hit(config?.fetchError, id, "fetchError") }
    static func staleVersion(_ id: String) -> Bool { config?.staleVersion?.contains(id) ?? false }

    static var anchorExpired: Bool {
        guard let until = config?.anchorExpiredUntil, Date().timeIntervalSince1970 < until else {
            return false
        }
        extLog.error("FAULT anchorExpired (workingSet.enumerateChanges)")
        return true
    }

    static var feedBatchSize: Int? {
        #if DEBUG
        guard let n = config?.feedBatchSize, n > 0 else { return nil }
        return n
        #else
        return nil
        #endif
    }

    /// Debug only: in a Release build this is an empty function (the forced
    /// death is never compiled in), besides config being nil there.
    static func exitAfterFeedReply(_ c: DomainSession.WorkingSetChanges) {
        #if DEBUG
        guard let cfg = config, let until = cfg.exitAfterFeedReplyUntil, Date().timeIntervalSince1970 < until else {
            return
        }
        if cfg.exitAfterRebaseFeedReplyOnly == true && (c.fromRebase ?? 0) == 0 {
            return
        }
        // One shot: drop the exit, keep feedBatchSize so the pages that follow
        // stay small (the guest check kills the session host between them).
        if let url = Shared.containerURL?.appendingPathComponent("faults.json") {
            if let n = cfg.feedBatchSize {
                try? Data("{\"feedBatchSize\": \(n)}".utf8).write(to: url)
            } else {
                try? FileManager.default.removeItem(at: url)
            }
        }
        extLog.error("FAULT exitAfterFeedReply anchor=\(c.anchor, privacy: .public): exiting before the reply reaches fileproviderd")
        _exit(1)
        #endif
    }

    private static func hit(_ ids: [String]?, _ id: String, _ what: String) -> Bool {
        guard ids?.contains(id) ?? false else {
            return false
        }
        extLog.error("FAULT \(what, privacy: .public) item=\(id, privacy: .public)")
        return true
    }
}

// MARK: Audit Subtree (prompts/151, 120 sub-prompt Z steps 2 and 3a)

/// The report the "Audit Subtree" custom action writes to
/// `<App Group>/logs/audit-<ts>.json`; `gokopiafp/cmd/fpaudit` reads it
/// (its `AuditReport` mirrors this, field for field). `items` are what this
/// extension tells fileproviderd (`makeItem` of every `debug.subtree` item);
/// `materialized` and `pending` are fileproviderd's own view, read through
/// its materialized and pending set enumerators.
struct AuditReport: Encodable {
    struct ItemRecord: Encodable {
        let path: String
        let id: String
        let parent: String
        let filename: String
        let type: String
        let packageType: String?
        let contentType: String
        let documentSize: Int64?
        let symlinkTargetPath: String?
        let contentModificationDate: Double?
        let isUploaded: Bool
        let isUploading: Bool
        let contentVersion: String
        let metadataVersion: String
        let capabilities: UInt
        let fileSystemFlags: UInt
        let contentPolicy: Int
        let extendedAttributes: [String: Data]
        let tagData: Data?
    }

    struct SystemItem: Encodable {
        let id: String
        let parent: String
        let filename: String
        let contentVersion: String
        let isUploaded: Bool?
        let isDownloaded: Bool?
        let documentSize: Int64?
        let uploadingError: String?
        let downloadingError: String?
    }

    let version = 1
    let taken: String
    let domain: String
    let displayName: String
    let readOnly: Bool
    let rootID: String
    let rootPath: String
    let truncated: Bool
    let items: [ItemRecord]
    let materialized: [SystemItem]
    let materializedError: String?
    let pending: [SystemItem]
    let pendingError: String?
}

/// Collects every page of an enumerator fileproviderd hands us (the
/// materialized or pending set), synchronously, bounded by a timeout.
private final class CollectingObserver: NSObject, NSFileProviderEnumerationObserver {
    private let done = DispatchSemaphore(value: 0)
    private let lock = NSLock()
    private(set) var items: [NSFileProviderItem] = []
    private(set) var next: NSFileProviderPage?
    private(set) var error: Error?

    func didEnumerate(_ updatedItems: [NSFileProviderItem]) {
        lock.lock()
        items.append(contentsOf: updatedItems)
        lock.unlock()
    }

    func finishEnumerating(upTo nextPage: NSFileProviderPage?) {
        next = nextPage
        done.signal()
    }

    func finishEnumeratingWithError(_ error: Error) {
        self.error = error
        done.signal()
    }

    /// Every item of enumerator, page by page; nil plus a message on failure.
    static func collect(_ enumerator: NSFileProviderEnumerator, timeout: TimeInterval = 60) -> ([NSFileProviderItem], String?) {
        defer { enumerator.invalidate() }

        var all: [NSFileProviderItem] = []
        var page = NSFileProviderPage(rawValue: Data())

        for _ in 0..<10_000 {
            let o = CollectingObserver()
            enumerator.enumerateItems(for: o, startingAt: page)
            if o.done.wait(timeout: .now() + timeout) == .timedOut {
                return (all, "timed out after \(Int(timeout)) s")
            }
            if let error = o.error {
                return (all, error.localizedDescription)
            }
            all.append(contentsOf: o.items)
            guard let next = o.next else {
                return (all, nil)
            }
            page = next
        }

        return (all, "more than 10000 pages")
    }
}

extension Extension {
    /// Writes the Audit Subtree report for the subtree at identifier and
    /// returns its URL. Read-only: `debug.subtree` walks the store without
    /// faulting anything in, and the two enumerators only read
    /// fileproviderd's sets.
    func auditSubtree(_ identifier: NSFileProviderItemIdentifier) throws -> URL {
        let session = try session()
        let tree = try session.subtree(of: identifier)

        let items: [AuditReport.ItemRecord] = tree.items.map { entry in
            let item = makeItem(entry.item, from: session)
            return AuditReport.ItemRecord(
                path: entry.path,
                id: item.itemIdentifier.rawValue,
                parent: item.parentItemIdentifier.rawValue,
                filename: item.filename,
                type: entry.item.type,
                packageType: entry.item.packageType,
                contentType: item.contentType.identifier,
                documentSize: item.documentSize?.int64Value,
                symlinkTargetPath: item.symlinkTargetPath,
                contentModificationDate: item.contentModificationDate?.timeIntervalSince1970,
                isUploaded: item.isUploaded,
                isUploading: item.isUploading,
                contentVersion: String(decoding: item.itemVersion.contentVersion, as: UTF8.self),
                metadataVersion: String(decoding: item.itemVersion.metadataVersion, as: UTF8.self),
                capabilities: item.capabilities.rawValue,
                fileSystemFlags: item.fileSystemFlags.rawValue,
                contentPolicy: item.contentPolicy.rawValue,
                extendedAttributes: item.extendedAttributes,
                tagData: item.tagData)
        }

        let manager = NSFileProviderManager(for: domain)
        var materialized: [NSFileProviderItem] = [], materializedError: String?
        var pending: [NSFileProviderItem] = [], pendingError: String?
        if let manager {
            (materialized, materializedError) = CollectingObserver.collect(manager.enumeratorForMaterializedItems())
            (pending, pendingError) = CollectingObserver.collect(manager.enumeratorForPendingItems())
        } else {
            materializedError = "no NSFileProviderManager for the domain"
            pendingError = materializedError
        }

        let report = AuditReport(
            taken: ISO8601DateFormatter().string(from: Date()),
            domain: domain.identifier.rawValue,
            displayName: domain.displayName,
            readOnly: session.isReadOnly,
            rootID: identifier.rawValue,
            rootPath: tree.rootPath,
            truncated: tree.truncated,
            items: items,
            materialized: materialized.map(Self.systemItem),
            materializedError: materializedError,
            pending: pending.map(Self.systemItem),
            pendingError: pendingError)

        guard let dir = Shared.logDir else {
            throw NSError(domain: NSCocoaErrorDomain, code: NSFileNoSuchFileError,
                          userInfo: [NSLocalizedDescriptionKey: "no App Group container"])
        }
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)

        let stamp = ISO8601DateFormatter.string(from: Date(), timeZone: TimeZone(identifier: "UTC")!,
                                                formatOptions: [.withYear, .withMonth, .withDay, .withTime, .withTimeZone])
        let url = dir.appendingPathComponent("audit-\(stamp).json")
        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        try encoder.encode(report).write(to: url, options: .atomic)

        extLog.info("AuditSubtree \(tree.rootPath, privacy: .public): \(items.count) item(s), \(materialized.count) materialized, \(pending.count) pending")
        return url
    }

    private static func systemItem(_ item: NSFileProviderItem) -> AuditReport.SystemItem {
        AuditReport.SystemItem(
            id: item.itemIdentifier.rawValue,
            parent: item.parentItemIdentifier.rawValue,
            filename: item.filename,
            contentVersion: item.itemVersion.map { String(decoding: $0.contentVersion, as: UTF8.self) } ?? "",
            isUploaded: item.isUploaded,
            isDownloaded: item.isDownloaded,
            documentSize: item.documentSize??.int64Value,
            uploadingError: item.uploadingError??.localizedDescription,
            downloadingError: item.downloadingError??.localizedDescription)
    }
}

/// One lock per item ID, created on first use and dropped when no one holds
/// or waits for it (prompts/187: an item's fetches run one at a time).
final class ItemLocks {
    final class Handle {
        let id: String
        let lock = NSLock()
        var users = 0

        init(id: String) { self.id = id }
    }

    private let mu = NSLock()
    private var handles: [String: Handle] = [:]

    /// Blocks until the item's lock is free, and takes it.
    func acquire(_ id: String) -> Handle {
        mu.lock()
        let h = handles[id] ?? Handle(id: id)
        h.users += 1
        handles[id] = h
        mu.unlock()

        h.lock.lock()
        return h
    }

    func release(_ h: Handle) {
        h.lock.unlock()

        mu.lock()
        h.users -= 1
        if h.users == 0, handles[h.id] === h {
            handles[h.id] = nil
        }
        mu.unlock()
    }

    /// Items with a holder or a waiter (tests).
    var count: Int {
        mu.lock()
        defer { mu.unlock() }
        return handles.count
    }
}
