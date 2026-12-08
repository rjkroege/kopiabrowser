// The Provider.appex side of the one writer process (prompts/124): every r/w
// subdomain's session lives in KopiaWriter (app/Writer), a launch agent
// registered by the app with SMAppService. Provider.appex reaches it over
// Mach XPC and sends it the same JSON kfp_call requests it would otherwise
// run in-process. One process owning every subdomain's store is what lets
// the per-kTLD commit lock (gokopiafp lockSourceCommit) order commits of
// sibling subdomains.
//
// Without the writer, the Provider runs the Go archive in-process and every
// mount is read-only (user decision, 2026-11-06).
//
// Wire format: every message is an XPC dictionary.
//   {"call": <request JSON>}                         → {"json": <response JSON>}
//   {"read": 1, "handle", "item", "offset", "length"} → {"n": Int64, "data": bytes}
//   {"hello": 1}                                      → {"json": {"pid":…, "rev":…}}
//   writer → client, unsolicited: {"event": <event JSON>}

import Foundation
import os
import XPC

public enum WriterXPC {
    public static let serviceName = "L3UL39T9CD.org.liqui.kopiabrowser.writer"
    public static let plistName = "org.liqui.kopiabrowser.writer.plist"
    /// Both ends require the peer to be signed by our team.
    public static let peerRequirement = "anchor apple generic and certificate leaf[subject.OU] = \"L3UL39T9CD\""
    /// Largest read the writer serves in one message.
    public static let maxRead = 8 << 20
}

public final class WriterClient: KopiaTransport {
    private let conn: xpc_connection_t
    private let queue = DispatchQueue(label: "org.liqui.kopiabrowser.writer-client")

    /// Called when the writer went away (it crashed, was killed, or was
    /// turned off). Its sessions are gone; the caller drops its cached
    /// session so the next request opens a fresh one.
    public var onInterrupted: (() -> Void)?

    private init() {
        conn = xpc_connection_create_mach_service(WriterXPC.serviceName, queue, 0)
        xpc_connection_set_peer_code_signing_requirement(conn, WriterXPC.peerRequirement)
        xpc_connection_set_event_handler(conn) { [weak self] ev in self?.handle(ev) }
        xpc_connection_resume(conn)
    }

    /// Connects and says hello. nil when the writer isn't registered or
    /// doesn't answer within `timeout`.
    public static func connect(timeout: TimeInterval = 10) -> WriterClient? {
        let c = WriterClient()
        let msg = xpc_dictionary_create(nil, nil, 0)
        xpc_dictionary_set_bool(msg, "hello", true)

        let sem = DispatchSemaphore(value: 0)
        var reply: xpc_object_t?
        xpc_connection_send_message_with_reply(c.conn, msg, c.queue) { r in
            reply = r
            sem.signal()
        }

        guard sem.wait(timeout: .now() + timeout) == .success, let reply,
              xpc_get_type(reply) == XPC_TYPE_DICTIONARY else {
            extLog.info("writer: not available (\(reply.map { String(cString: xpc_copy_description($0)) } ?? "timeout", privacy: .public))")
            xpc_connection_cancel(c.conn)
            return nil
        }

        let hello = xpc_dictionary_get_string(reply, "json").map { String(cString: $0) } ?? "?"
        extLog.info("writer: connected \(hello, privacy: .public)")
        return c
    }

    /// Close the writer's session for a domain's state directory, if it has
    /// one, and wait for it (prompts/156). The app calls this after removing
    /// a domain and before deleting its state directory: a writer session
    /// outlives its Provider, so the removal's invalidate no longer closes it,
    /// and this close is what flushes the domain's pending edits (into the
    /// outgoing repository, for a repository switch). Returns false when the
    /// writer isn't reachable or had no session for it.
    @discardableResult
    public static func closeDomainSession(stateDir: String, timeout: TimeInterval = 5) -> Bool {
        guard let c = connect(timeout: timeout) else { return false }
        defer { xpc_connection_cancel(c.conn) }

        let req: [String: Any] = ["op": "repo.closeDomain", "args": ["stateDir": stateDir]]
        guard let d = try? JSONSerialization.data(withJSONObject: req) else { return false }
        do {
            let reply = try c.call(String(decoding: d, as: UTF8.self))
            let obj = try? JSONSerialization.jsonObject(with: Data(reply.utf8)) as? [String: Any]
            let closed = (obj?["result"] as? [String: Any])?["closed"] as? Bool ?? false
            extLog.info("writer: repo.closeDomain \(stateDir, privacy: .public): \(reply, privacy: .public)")
            return closed
        } catch {
            extLog.error("writer: repo.closeDomain \(stateDir, privacy: .public) failed: \(error.localizedDescription, privacy: .public)")
            return false
        }
    }

    private func handle(_ ev: xpc_object_t) {
        if xpc_get_type(ev) == XPC_TYPE_ERROR {
            extLog.error("writer: connection event \(String(cString: xpc_copy_description(ev)), privacy: .public)")
            // Interrupted: the writer died; launchd restarts it on the next
            // message, but every session it held is gone.
            if ev === XPC_ERROR_CONNECTION_INTERRUPTED || ev === XPC_ERROR_CONNECTION_INVALID {
                onInterrupted?()
            }
            return
        }
        guard xpc_get_type(ev) == XPC_TYPE_DICTIONARY else { return }
        if let e = xpc_dictionary_get_string(ev, "event") {
            KopiaFFI.eventHandler?(String(cString: e))
        }
    }

    private func send(_ msg: xpc_object_t) throws -> xpc_object_t {
        let reply = xpc_connection_send_message_with_reply_sync(conn, msg)
        if xpc_get_type(reply) == XPC_TYPE_ERROR {
            let d = String(cString: xpc_copy_description(reply))
            throw KopiaFFI.FFIError(code: "writer-unavailable", message: d)
        }
        return reply
    }

    public func call(_ requestJSON: String) throws -> String {
        let msg = xpc_dictionary_create(nil, nil, 0)
        xpc_dictionary_set_string(msg, "call", requestJSON)
        let reply = try send(msg)
        guard let j = xpc_dictionary_get_string(reply, "json") else {
            throw KopiaFFI.FFIError(code: "writer-protocol", message: "reply without json")
        }
        return String(cString: j)
    }

    public func read(handle: UInt64, itemID: String, offset: Int64, into buffer: UnsafeMutableRawBufferPointer) throws -> Int {
        var done = 0
        // The writer serves at most maxRead per message; loop for bigger buffers.
        while done < buffer.count {
            let want = min(buffer.count - done, WriterXPC.maxRead)
            let msg = xpc_dictionary_create(nil, nil, 0)
            xpc_dictionary_set_bool(msg, "read", true)
            xpc_dictionary_set_uint64(msg, "handle", handle)
            xpc_dictionary_set_string(msg, "item", itemID)
            xpc_dictionary_set_int64(msg, "offset", offset + Int64(done))
            xpc_dictionary_set_int64(msg, "length", Int64(want))
            let reply = try send(msg)

            let n = xpc_dictionary_get_int64(reply, "n")
            if n < 0 {
                throw KopiaFFI.FFIError(code: "read-\(n)", message: "kfp_read in the writer failed with \(n)")
            }
            if n == 0 { break }

            var len = 0
            guard let p = xpc_dictionary_get_data(reply, "data", &len), len == Int(n) else {
                throw KopiaFFI.FFIError(code: "writer-protocol", message: "read reply without data")
            }
            UnsafeMutableRawBufferPointer(rebasing: buffer[done..<(done + len)])
                .copyMemory(from: UnsafeRawBufferPointer(start: p, count: len))
            done += len
            if len < want { break } // EOF within range
        }
        return done
    }
}

/// How long a session open for a r/w domain waits for the KopiaWriter before
/// falling back to in-process read-only (prompts/135). The mode is decided at
/// open, so giving up too soon turns a slow writer start (launchd starting it,
/// a busy machine) into a r/o mount and two full capability re-reports.
///
/// Each attempt is one hello with `helloTimeout`. A hello that times out has
/// already waited; one that fails at once (the Mach service is not
/// registered, or launchd refused it) is followed by a pause, doubling from
/// `initialPause`. Attempts start while the window lasts. With the defaults:
/// three 10 s hellos for a writer that never answers, or tries at 0, 2, 6
/// and 14 s for one that isn't registered; about 30 s either way.
public struct WriterRetryPolicy {
    public var window: TimeInterval = 30
    public var helloTimeout: TimeInterval = 10
    public var initialPause: TimeInterval = 2
    /// No hello waits less than this, so a try at the window's end still
    /// gives the writer a moment.
    public var minimumTimeout: TimeInterval = 1

    public init() {}

    /// The 124 behavior: one hello, no retry. For the background retry
    /// (which repeats on its own timer) and for domains that are r/o anyway.
    public static let single: WriterRetryPolicy = {
        var p = WriterRetryPolicy()
        p.window = 0
        return p
    }()

    /// Runs `attempt(timeout)` until it returns non-nil or the window is
    /// spent. Returns the result and the number of attempts. `now` and
    /// `sleep` are injectable for tests.
    public func run<T>(now: () -> Date = Date.init,
                       sleep: (TimeInterval) -> Void = { Thread.sleep(forTimeInterval: $0) },
                       attempt: (TimeInterval) -> T?) -> (result: T?, attempts: Int) {
        let start = now()
        var pause = initialPause
        var attempts = 0

        while true {
            let remaining = window - now().timeIntervalSince(start)
            if attempts > 0 && remaining <= 0 { return (nil, attempts) }

            attempts += 1
            // window 0 (single): one full hello.
            let timeout = remaining > 0 ? max(min(helloTimeout, remaining), minimumTimeout) : helloTimeout
            let tried = now()
            if let r = attempt(timeout) { return (r, attempts) }

            let left = window - now().timeIntervalSince(start)
            if left <= 0 { return (nil, attempts) }

            // A timeout already waited; a fast failure pauses first.
            if now().timeIntervalSince(tried) < timeout {
                sleep(min(pause, left))
                pause *= 2
            }
        }
    }
}

/// The writer's record of which peer's calls are running, by requestId
/// (prompts/190), so it can cancel a gone Provider's calls: nobody can use
/// their results. Peers are ObjectIdentifiers of their connections; the
/// writer keeps each connection alive while it is a key here. Here rather
/// than in the writer so the tests can reach it.
public final class PeerRequests {
    private let lock = NSLock()
    private var byPeer: [ObjectIdentifier: Set<String>] = [:]
    private var running: Set<String> = []

    public init() {}

    public func begin(_ requestID: String, peer: ObjectIdentifier) {
        lock.lock(); defer { lock.unlock() }
        byPeer[peer, default: []].insert(requestID)
        running.insert(requestID)
    }

    public func end(_ requestID: String, peer: ObjectIdentifier) {
        lock.lock(); defer { lock.unlock() }
        byPeer[peer]?.remove(requestID)
        if byPeer[peer]?.isEmpty == true { byPeer[peer] = nil }
        running.remove(requestID)
    }

    /// Forgets a gone peer and returns the requestIds it has running, sorted.
    public func remove(peer: ObjectIdentifier) -> [String] {
        lock.lock(); defer { lock.unlock() }
        return (byPeer.removeValue(forKey: peer) ?? []).sorted()
    }

    /// The call hasn't returned yet (whether or not its peer is gone).
    public func isRunning(_ requestID: String) -> Bool {
        lock.lock(); defer { lock.unlock() }
        return running.contains(requestID)
    }
}

extension WriterClient {
    /// The writer is sandboxed and can't read FileProvider's temp file
    /// (`~/Library/Application Support/FileProvider/…/wharf/…`), so hand it a
    /// copy-on-write clone in the App Group container instead. clonefile works
    /// for files and whole package directories; it needs the same volume,
    /// which B1 measured (both on the Data volume). Falls back to a copy.
    /// The caller removes the returned path after the call.
    static func stageForWriter(_ path: String) throws -> String {
        guard let c = Shared.containerURL else {
            throw KopiaFFI.FFIError(code: "internal", message: "no App Group container")
        }
        let dir = c.appendingPathComponent("writer-incoming", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let dst = dir.appendingPathComponent(UUID().uuidString).path
        if clonefile(path, dst, 0) != 0 {
            let err = errno
            extLog.info("writer: clonefile failed (errno \(err)); copying \(path, privacy: .public)")
            try FileManager.default.copyItem(atPath: path, toPath: dst)
        }
        return dst
    }

    /// The other direction (prompts/132): a fresh path in the App Group
    /// container for the writer to create a file at, since it can't write
    /// FileProvider's temp dir either. The caller moves the file out (a
    /// rename on the same volume) or removes it.
    static func outgoingPath() throws -> String {
        guard let c = Shared.containerURL else {
            throw KopiaFFI.FFIError(code: "internal", message: "no App Group container")
        }
        let dir = c.appendingPathComponent("writer-outgoing", isDirectory: true)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        return dir.appendingPathComponent(UUID().uuidString).path
    }
}

extension WriterClient {
    /// The App Group directories `stageForWriter` and `outgoingPath` hand out
    /// paths in.
    public static let stagingDirs = ["writer-incoming", "writer-outgoing"]
    /// Most entries live for one call (seconds; a large upload's clone for
    /// as long as the writer takes to read it). Anything older and not in
    /// use (`sweepStaging`'s `skip`) was left by a Provider or writer that
    /// died between the call and its cleanup. A call can take much longer
    /// (a package of tens of GB, prompts/190); the writer's skip set covers it.
    public static let stagingMaxAge: TimeInterval = 10 * 60

    /// The staging entry `path` lies in, as "writer-outgoing/<name>": the
    /// staging dir and the first component under it. nil for a path outside
    /// the staging dirs. Matching by components, not by container prefix,
    /// so /private/var vs /var spellings of one path give one key.
    public static func stagingEntry(of path: String) -> String? {
        let parts = path.split(separator: "/", omittingEmptySubsequences: true)
        for i in parts.indices.dropLast() where stagingDirs.contains(String(parts[i])) {
            return "\(parts[i])/\(parts[i + 1])"
        }
        return nil
    }

    /// Removes staging entries older than `maxAge` (prompts/138) and returns
    /// their paths. Age is from the entry's ctime: a clone keeps its source's
    /// mtime and birth time, but ctime is always its creation. Entries in
    /// `skip` (`stagingEntry` keys of the writer's calls in flight,
    /// prompts/190) are kept at any age.
    @discardableResult
    public static func sweepStaging(container: URL? = Shared.containerURL,
                                    olderThan maxAge: TimeInterval = stagingMaxAge,
                                    now: Date = Date(),
                                    skip: Set<String> = []) -> [String] {
        guard let container else { return [] }
        let fm = FileManager.default
        var removed: [String] = []
        for name in stagingDirs {
            let dir = container.appendingPathComponent(name, isDirectory: true)
            guard let entries = try? fm.contentsOfDirectory(atPath: dir.path) else { continue }
            for e in entries {
                let p = dir.appendingPathComponent(e).path
                var st = stat()
                guard lstat(p, &st) == 0 else { continue }
                let ctime = Date(timeIntervalSince1970: TimeInterval(st.st_ctimespec.tv_sec)
                                 + TimeInterval(st.st_ctimespec.tv_nsec) / 1e9)
                let age = now.timeIntervalSince(ctime)
                guard age > maxAge else { continue }
                if skip.contains("\(name)/\(e)") {
                    extLog.info("staging sweep: kept \(name, privacy: .public)/\(e, privacy: .public) in use, \(Int(age)) s old")
                    continue
                }
                do {
                    try fm.removeItem(atPath: p)
                    removed.append(p)
                    extLog.info("staging sweep: removed \(name, privacy: .public)/\(e, privacy: .public), \(Int(age)) s old")
                } catch {
                    extLog.error("staging sweep: can't remove \(p, privacy: .public): \(error.localizedDescription, privacy: .public)")
                }
            }
        }
        return removed
    }
}
