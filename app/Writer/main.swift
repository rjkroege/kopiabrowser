// KopiaWriter: the one writer process (prompts/124). A launch agent the app
// registers with SMAppService (Contents/Library/LaunchAgents/
// org.liqui.kopiabrowser.writer.plist), started by launchd on the first Mach
// lookup of WriterXPC.serviceName. It hosts the Go session layer
// (KopiaExtension.framework's libkopiafp) for every Provider.appex on this
// Mac, so every r/w subdomain's store and commits live in this one process,
// and gokopiafp's per-kTLD commit lock orders sibling subdomains' commits.
//
// Protocol: see KopiaExtension/WriterClient.swift. The writer reads the
// repository record from the Keychain itself and injects it into repo.open,
// so the secret never crosses XPC.
//
// Sessions outlive their Provider (prompts/156): a Provider's invalidate()
// sends repo.detach, and a Provider that dies without one is detached when
// its connection goes. The session stays open (uploads keep going) and the
// next repo.open of the same domain adopts it (gokopiafp/session
// Manager.byStateDir). A session closes on domain removal (the app sends
// repo.closeDomain), on a reconfigured open, after 30 min with no Provider
// and nothing to commit (Go's idle close), and on SIGTERM (unregister,
// logout), which flushes pending edits. Every close persists the
// working-set changes still owed to fileproviderd; the next open reloads
// them (prompts/160).

import Foundation
import KopiaExtension
import Network
import os
import XPC

let wlog = Logger(subsystem: "org.liqui.kopiabrowser", category: "writer")
let rev = Bundle.main.object(forInfoDictionaryKey: "KopiaGitRevision") as? String ?? "unknown"

if let dir = Shared.logDir {
    try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
}
if let p = Shared.writerLogPath?.path {
    KopiaFFI.setLogPath(p)
}
#if !DEBUG
KopiaFFI.setLoggingEnabled(false)
#endif

/// Peers and which session handles each opened.
final class Peers {
    private let lock = NSLock()
    private var conns: [ObjectIdentifier: xpc_connection_t] = [:]
    private var owner: [UInt64: xpc_connection_t] = [:]
    /// Every open session, including those whose Provider has gone.
    private var open: Set<UInt64> = []

    func add(_ c: xpc_connection_t) {
        lock.lock(); conns[ObjectIdentifier(c)] = c; lock.unlock()
    }

    /// Forget a gone peer; returns the open sessions it held, which the
    /// caller detaches, and the requestIds of its calls still running,
    /// which the caller cancels (prompts/190).
    func remove(_ c: xpc_connection_t) -> (handles: [UInt64], requests: [String]) {
        lock.lock()
        defer { lock.unlock() }
        conns[ObjectIdentifier(c)] = nil
        let held = owner.filter { $0.value === c }.map(\.key)
        owner = owner.filter { $0.value !== c }
        return (held, requests.remove(peer: ObjectIdentifier(c)))
    }

    /// The requestIds of each peer's cancellable calls (prompts/190).
    let requests = PeerRequests()

    /// Records a call of `c` as running. false when `c` is already gone: a
    /// call that started after remove would never be cancelled, so the
    /// caller doesn't run it. The caller holds `c`, so its
    /// ObjectIdentifier can't be reused meanwhile.
    func beginCall(_ requestID: String, by c: xpc_connection_t) -> Bool {
        lock.lock(); defer { lock.unlock() }
        guard conns[ObjectIdentifier(c)] === c else { return false }
        requests.begin(requestID, peer: ObjectIdentifier(c))
        return true
    }

    func endCall(_ requestID: String, by c: xpc_connection_t) {
        requests.end(requestID, peer: ObjectIdentifier(c))
    }

    /// The Provider let go of the session; it stays open.
    func detached(_ handle: UInt64) {
        lock.lock(); owner[handle] = nil; lock.unlock()
    }

    func own(_ handle: UInt64, by c: xpc_connection_t) {
        lock.lock(); owner[handle] = c; open.insert(handle); lock.unlock()
    }

    func closed(_ handle: UInt64) {
        lock.lock(); owner[handle] = nil; open.remove(handle); lock.unlock()
    }

    func handles() -> [UInt64] {
        lock.lock(); defer { lock.unlock() }
        return Array(open)
    }

    /// Route an event to the peer that opened its session; broadcast
    /// session-less events (and events of a session whose Provider is gone
    /// are dropped: its next repo.open adopts the session and re-reads state).
    func deliver(_ event: String, handle: UInt64?) {
        lock.lock()
        let targets: [xpc_connection_t]
        if let h = handle, h != 0 {
            targets = owner[h].map { [$0] } ?? []
        } else {
            targets = Array(conns.values)
        }
        lock.unlock()

        for c in targets {
            let m = xpc_dictionary_create(nil, nil, 0)
            xpc_dictionary_set_string(m, "event", event)
            xpc_connection_send_message(c, m)
        }
    }
}

let peers = Peers()

/// The staging entries (WriterClient.stagingEntry keys) named by calls in
/// flight, which the sweep leaves alone at any age (prompts/190). Counted,
/// so two calls naming one entry don't free it early.
final class InFlight {
    private let lock = NSLock()
    private var count: [String: Int] = [:]

    func enter(_ keys: [String]) {
        lock.lock(); defer { lock.unlock() }
        for k in keys { count[k, default: 0] += 1 }
    }

    func leave(_ keys: [String]) {
        lock.lock(); defer { lock.unlock() }
        for k in keys {
            let n = (count[k] ?? 1) - 1
            count[k] = n > 0 ? n : nil
        }
    }

    func entries() -> Set<String> {
        lock.lock(); defer { lock.unlock() }
        return Set(count.keys)
    }
}

let inFlight = InFlight()

/// The staging entries a request names: destPath (package.materialize,
/// content.ensure) and contentPath (an upload's writer-incoming clone).
func stagingEntries(_ req: [String: Any]?) -> [String] {
    guard let args = req?["args"] as? [String: Any] else { return [] }
    return ["destPath", "contentPath"].compactMap { args[$0] as? String }
        .compactMap(WriterClient.stagingEntry(of:))
}

/// prompts/191: each open session's domain ID, so the writer can set the
/// app's upload flags (Shared.applyUploadEvent) for a session no Provider
/// holds. repo.open's stateDir is Shared.stateDir(for: domainID), whose
/// last component is the domain ID.
final class SessionDomains {
    private let lock = NSLock()
    private var byHandle: [UInt64: String] = [:]

    func opened(_ handle: UInt64, stateDir: String) {
        let id = URL(fileURLWithPath: stateDir).lastPathComponent
        lock.lock(); byHandle[handle] = id; lock.unlock()
    }

    func closed(_ handle: UInt64) {
        lock.lock(); byHandle[handle] = nil; lock.unlock()
    }

    func domain(of handle: UInt64) -> String? {
        lock.lock(); defer { lock.unlock() }
        return byHandle[handle]
    }
}

let sessionDomains = SessionDomains()

/// The writer's own record of the events that matter (prompts/188): a
/// session's events reach only the Provider holding it, and on Release the
/// Go log is off, so without this a commit or conflict while no Provider is
/// attached leaves no trace. .error for those the persisted log must keep
/// (the store holds only hours of .info, prompts/162).
func logEvent(_ obj: [String: Any]?, handle: UInt64?) {
    guard let obj, let kind = obj["kind"] as? String else { return }
    let source = obj["source"] as? String ?? "?"
    let h = handle ?? 0
    switch kind {
    case "snapshot.completed", "snapshot.waiting", "source.restored", "upload.state":
        wlog.info("event \(kind, privacy: .public) handle=\(h) source=\(source, privacy: .public): \(eventDetail(obj), privacy: .public)")
    case "snapshot.failed", "conflict.detected", "commit.blocked", "source.missing", "rename.parked.unresolved":
        wlog.error("event \(kind, privacy: .public) handle=\(h) source=\(source, privacy: .public): \(eventDetail(obj), privacy: .public)")
    default:
        break
    }
}

/// The event's fields other than kind, handle and source, as "k=v".
func eventDetail(_ obj: [String: Any]) -> String {
    obj.filter { !["kind", "handle", "source"].contains($0.key) }
        .sorted { $0.key < $1.key }
        .map { "\($0.key)=\($0.value)" }
        .joined(separator: " ")
}

KopiaFFI.eventHandler = { json in
    let obj = try? JSONSerialization.jsonObject(with: Data(json.utf8)) as? [String: Any]
    let h = (obj?["handle"] as? NSNumber)?.uint64Value
    logEvent(obj, handle: h)
    if let obj, let h, let domainID = sessionDomains.domain(of: h) {
        Shared.applyUploadEvent(domainID: domainID, obj)
    }
    peers.deliver(json, handle: h)
}
KopiaFFI.installEventCallback()
KopiaFFI.installPackageTypeLookup()

func errorJSON(_ code: String, _ message: String) -> String {
    let d = try? JSONSerialization.data(withJSONObject: ["error": ["code": code, "message": message]])
    return d.map { String(decoding: $0, as: UTF8.self) } ?? "{}"
}

/// repo.open from a Provider carries no connection details; fill them in
/// from the Keychain record (prompts/095), exactly as the Provider would
/// have in-process.
func injectConnection(_ request: String) -> String {
    guard var req = try? JSONSerialization.jsonObject(with: Data(request.utf8)) as? [String: Any],
          req["op"] as? String == "repo.open" else { return request }

    guard let spec = RepositoryStore.openSpec(),
          let configData = try? JSONEncoder().encode(spec.config),
          let config = try? JSONSerialization.jsonObject(with: configData) else {
        return errorJSON("not-authenticated", "KopiaWriter: no repository connection in the keychain")
    }

    var args = req["args"] as? [String: Any] ?? [:]
    args["config"] = config
    args["password"] = spec.password
    args.removeValue(forKey: "configPath")
    req["args"] = args

    guard let d = try? JSONSerialization.data(withJSONObject: req) else { return request }
    return String(decoding: d, as: UTF8.self)
}

/// The downloads a gone Provider's calls may still be running (prompts/190).
let cancellableOps: Set<String> = ["package.materialize", "content.ensure"]

/// A cancellable call's request with a requestId (the Provider's, or a new
/// one), and that id; other requests unchanged, with nil.
func withRequestID(_ request: String, _ req: [String: Any]?) -> (String, String?) {
    guard var req, let op = req["op"] as? String, cancellableOps.contains(op) else { return (request, nil) }
    if let id = req["requestId"] as? String, !id.isEmpty { return (request, id) }

    let id = "writer-\(UUID().uuidString)"
    req["requestId"] = id
    guard let d = try? JSONSerialization.data(withJSONObject: req) else { return (request, nil) }
    return (String(decoding: d, as: UTF8.self), id)
}

/// Cancels a gone peer's calls (prompts/190). A call can be between
/// beginCall and Go registering its requestId, where request.cancel finds
/// nothing; retry while it still runs.
func cancelCalls(_ ids: [String], ofGonePid pid: pid_t) {
    guard !ids.isEmpty else { return }
    wlog.info("cancelled \(ids.count) calls of gone peer pid \(pid): \(ids.joined(separator: " "), privacy: .public)")
    DispatchQueue.global(qos: .utility).async {
        for id in ids {
            for _ in 0..<40 {
                let r = KopiaFFI.callInProcess(#"{"op":"request.cancel","args":{"requestId":"\#(id)"}}"#)
                if r.contains(#""canceled":true"#) || !peers.requests.isRunning(id) { break }
                Thread.sleep(forTimeInterval: 0.05)
            }
        }
    }
}

func serveCall(_ request: String, from peer: xpc_connection_t) -> String {
    let injected = injectConnection(request)
    if injected.hasPrefix(#"{"error""#) { return injected }

    let req = try? JSONSerialization.jsonObject(with: Data(request.utf8)) as? [String: Any]
    let staged = stagingEntries(req)
    inFlight.enter(staged)
    defer { inFlight.leave(staged) }

    let (call, requestID) = withRequestID(injected, req)
    if let requestID, !peers.beginCall(requestID, by: peer) {
        return errorJSON("canceled", "KopiaWriter: the caller is gone")
    }
    defer { if let requestID { peers.endCall(requestID, by: peer) } }

    let response = KopiaFFI.callInProcess(call)

    if req?["op"] as? String == "repo.close", let h = req?["handle"] as? NSNumber {
        peers.closed(h.uint64Value)
        sessionDomains.closed(h.uint64Value)
    }

    if req?["op"] as? String == "repo.detach", let h = req?["handle"] as? NSNumber {
        peers.detached(h.uint64Value)
        wlog.info("repo.detach handle \(h.uint64Value) from pid \(xpc_connection_get_pid(peer)); session stays open")
    }

    if req?["op"] as? String == "repo.closeDomain",
       let r = try? JSONSerialization.jsonObject(with: Data(response.utf8)) as? [String: Any],
       let h = (r["result"] as? [String: Any])?["handle"] as? NSNumber {
        peers.closed(h.uint64Value)
        sessionDomains.closed(h.uint64Value)
        wlog.info("repo.closeDomain closed handle \(h.uint64Value) for pid \(xpc_connection_get_pid(peer))")
    }

    if req?["op"] as? String == "repo.open",
       let r = try? JSONSerialization.jsonObject(with: Data(response.utf8)) as? [String: Any],
       let h = (r["result"] as? [String: Any])?["handle"] as? NSNumber {
        peers.own(h.uint64Value, by: peer)
        if let stateDir = (req?["args"] as? [String: Any])?["stateDir"] as? String {
            sessionDomains.opened(h.uint64Value, stateDir: stateDir)
        }
        wlog.info("repo.open → handle \(h.uint64Value) for pid \(xpc_connection_get_pid(peer))")
    }
    return response
}

func serve(_ msg: xpc_object_t, from peer: xpc_connection_t) {
    guard let reply = xpc_dictionary_create_reply(msg) else { return }

    if xpc_dictionary_get_bool(msg, "hello") {
        let hello = #"{"pid":\#(getpid()),"rev":"\#(rev)"}"#
        xpc_dictionary_set_string(reply, "json", hello)
    } else if let c = xpc_dictionary_get_string(msg, "call") {
        xpc_dictionary_set_string(reply, "json", serveCall(String(cString: c), from: peer))
    } else if xpc_dictionary_get_bool(msg, "read") {
        let handle = xpc_dictionary_get_uint64(msg, "handle")
        let item = xpc_dictionary_get_string(msg, "item").map { String(cString: $0) } ?? ""
        let offset = xpc_dictionary_get_int64(msg, "offset")
        let length = Int(min(max(xpc_dictionary_get_int64(msg, "length"), 0), Int64(WriterXPC.maxRead)))
        let buf = UnsafeMutableRawBufferPointer.allocate(byteCount: max(length, 1), alignment: 16)
        defer { buf.deallocate() }
        let n = KopiaFFI.readInProcess(handle: handle, itemID: item, offset: offset,
                                       into: UnsafeMutableRawBufferPointer(rebasing: buf[0..<length]))
        xpc_dictionary_set_int64(reply, "n", n)
        if n > 0 {
            xpc_dictionary_set_data(reply, "data", buf.baseAddress!, Int(n))
        }
    } else {
        xpc_dictionary_set_string(reply, "json", errorJSON("invalid-request", "KopiaWriter: unknown message"))
    }

    xpc_connection_send_message(peer, reply)
}

let listenerQueue = DispatchQueue(label: "org.liqui.kopiabrowser.writer.listener")
// User-initiated: a Provider is waiting on every call (a download, a
// listing). Concurrent: one blocked thread per call in flight, so separate
// downloads (from one Provider or several) run side by side.
let work = DispatchQueue(label: "org.liqui.kopiabrowser.writer.work", qos: .userInitiated,
                         attributes: .concurrent)

let listener = xpc_connection_create_mach_service(WriterXPC.serviceName, listenerQueue,
                                                  UInt64(XPC_CONNECTION_MACH_SERVICE_LISTENER))
xpc_connection_set_event_handler(listener) { peer in
    guard xpc_get_type(peer) == XPC_TYPE_CONNECTION else {
        wlog.error("listener event: \(String(cString: xpc_copy_description(peer)), privacy: .public)")
        return
    }

    // Only our team's processes; messages from anyone else are dropped by
    // libxpc ("Peer Forbidden", measured in 124 B1).
    xpc_connection_set_peer_code_signing_requirement(peer, WriterXPC.peerRequirement)
    let pid = xpc_connection_get_pid(peer)
    peers.add(peer)
    wlog.info("peer connected pid \(pid)")

    xpc_connection_set_target_queue(peer, listenerQueue)
    xpc_connection_set_event_handler(peer) { msg in
        if xpc_get_type(msg) == XPC_TYPE_ERROR {
            wlog.info("peer pid \(pid): \(String(cString: xpc_copy_description(msg)), privacy: .public)")
            if msg === XPC_ERROR_CONNECTION_INVALID {
                // A Provider that exited without invalidate (or whose
                // repo.detach didn't arrive): detach its sessions so the
                // idle close applies to them (prompts/156). Its downloads
                // still running have no one to deliver to: cancel them
                // (prompts/190).
                let (handles, requests) = peers.remove(peer)
                cancelCalls(requests, ofGonePid: pid)
                for h in handles {
                    _ = KopiaFFI.callInProcess(#"{"op":"repo.detach","handle":\#(h)}"#)
                    wlog.info("peer pid \(pid) gone: detached handle \(h)")
                }
            }
            return
        }
        guard xpc_get_type(msg) == XPC_TYPE_DICTIONARY else { return }
        // Calls can take minutes (repo.open, a commit); never block the
        // connection's queue on one.
        work.async { serve(msg, from: peer) }
    }
    xpc_connection_resume(peer)
}
xpc_connection_resume(listener)

// Graceful stop: close every session (flushes pending edits) before exit.
signal(SIGTERM, SIG_IGN)
let term = DispatchSource.makeSignalSource(signal: SIGTERM, queue: .global())
term.setEventHandler {
    wlog.info("SIGTERM: closing \(peers.handles().count) sessions")
    for h in peers.handles() {
        _ = KopiaFFI.callInProcess(#"{"op":"repo.close","handle":\#(h)}"#)
    }
    // prompts/191: no writer, no network state; don't leave the app saying
    // the network is down.
    Shared.networkUnavailable = false
    exit(0)
}
term.resume()

wlog.info("KopiaWriter started pid \(getpid()) rev \(rev, privacy: .public)")

// Staging files a Provider never cleaned up (it died between a call and its
// move or remove): sweep at start and hourly, since the writer outlives
// Providers (prompts/138). Entries of calls in flight stay (prompts/190).
// KopiaSweepSeconds (build setting KB_SWEEP_SECONDS, tools/vm/build.sh; empty
// in every other build) sets both the interval and the age, for the guest
// test of a fetch that outlasts a sweep.
let sweepSeconds = (Bundle.main.object(forInfoDictionaryKey: "KopiaSweepSeconds") as? String)
    .flatMap { Int($0) }.flatMap { $0 > 0 ? $0 : nil }
if let s = sweepSeconds { wlog.info("staging sweep every \(s) s, age \(s) s (KB_SWEEP_SECONDS)") }
let sweep = DispatchSource.makeTimerSource(queue: .global(qos: .utility))
sweep.schedule(deadline: .now(), repeating: .seconds(sweepSeconds ?? 3600))
sweep.setEventHandler {
    let n = WriterClient.sweepStaging(olderThan: sweepSeconds.map { TimeInterval($0) } ?? WriterClient.stagingMaxAge,
                                      skip: inFlight.entries()).count
    if n > 0 { wlog.info("staging sweep removed \(n) entries") }
}
sweep.resume()

// prompts/191: commits and reads follow the network. Go learns the path
// state through net.state: offline, a debounce commit waits and a read
// the caches can't answer fails at once; back online, a waiting or failed
// commit is tried after a minute; on an expensive or constrained path
// (cellular, Personal Hotspot, Low Data Mode) commits wait longer and the
// read-ahead is off. The app reads Shared.networkUnavailable.
Shared.removeLegacyUploadKeys()
let networkQueue = DispatchQueue(label: "org.liqui.kopiabrowser.writer.network")
var lastNetState: (available: Bool, expensive: Bool, constrained: Bool)?
let pathMonitor = NWPathMonitor()
pathMonitor.pathUpdateHandler = { path in
    let state = (available: path.status == .satisfied, expensive: path.isExpensive,
                 constrained: path.isConstrained)
    if let last = lastNetState, last == state { return }
    lastNetState = state
    wlog.info("network: available=\(state.available) expensive=\(state.expensive) constrained=\(state.constrained) status=\(String(describing: path.status), privacy: .public)")
    let r = KopiaFFI.callInProcess(#"{"op":"net.state","args":{"available":\#(state.available),"expensive":\#(state.expensive),"constrained":\#(state.constrained)}}"#)
    if r.hasPrefix(#"{"error""#) {
        wlog.error("net.state: \(r, privacy: .public)")
    }
    Shared.networkUnavailable = !state.available
}
pathMonitor.start(queue: networkQueue)

dispatchMain()
