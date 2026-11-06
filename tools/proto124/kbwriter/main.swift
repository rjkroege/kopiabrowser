// prompts/124 B1: throwaway prototype of the one writer process. NOT a
// product target: tools/proto124/build.sh compiles it with swiftc, signs it,
// and embeds it in the VM build of KopiaBrowser.app as a launch agent
// (Contents/MacOS/kbwriter + Contents/Library/LaunchAgents/
// org.liqui.kopiabrowser.writer.plist), registered by the app's Debug
// `--writer-register` hook through SMAppService.agent.
//
// What it checks (results in prompts/124 "B1 results"):
//   - launchd starts it on demand when a sandboxed Provider.appex looks up
//     the Mach service L3UL39T9CD.org.liqui.kopiabrowser.writer;
//   - xpc_connection_set_peer_code_signing_requirement admits our team's
//     processes and refuses others;
//   - it can read and remove a file the appex clonefile'd into the App
//     Group container;
//   - NSFileProviderManager.signalEnumerator works from here;
//   - the Go c-archive (libkopiafp.a) links and answers kfp_call (the
//     Swift-host writer, instead of cgo libxpc in a Go binary);
//   - fallback: a unix socket in the App Group container.
//
// Protocol: every XPC message is a dictionary with one string key "json";
// the reply is the same shape. The unix socket carries one JSON object per
// line each way.

import CKopiaFP
import FileProvider
import Foundation
import os
import XPC

let serviceName = "L3UL39T9CD.org.liqui.kopiabrowser.writer"
let groupID = "L3UL39T9CD.org.liqui.kopiabrowser"
let peerRequirement = "anchor apple generic and certificate leaf[subject.OU] = \"L3UL39T9CD\""
let wlog = Logger(subsystem: "org.liqui.kopiabrowser.writer", category: "proto124")

let container = FileManager.default.containerURL(forSecurityApplicationGroupIdentifier: groupID)
let logFile: FileHandle? = {
    guard let c = container else { return nil }
    let u = c.appendingPathComponent("proto124-writer.log")
    if !FileManager.default.fileExists(atPath: u.path) {
        FileManager.default.createFile(atPath: u.path, contents: nil)
    }
    let h = try? FileHandle(forWritingTo: u)
    _ = try? h?.seekToEnd()
    return h
}()

func note(_ s: String) {
    wlog.info("\(s, privacy: .public)")
    let line = "\(ISO8601DateFormatter().string(from: Date())) pid=\(getpid()) \(s)\n"
    logFile?.write(Data(line.utf8))
}

func json(_ o: [String: Any]) -> String {
    let d = (try? JSONSerialization.data(withJSONObject: o, options: [.sortedKeys])) ?? Data("{}".utf8)
    return String(decoding: d, as: UTF8.self)
}

/// One request → one reply, shared by the XPC and socket transports.
func handle(_ req: [String: Any], peer: String, done: @escaping ([String: Any]) -> Void) {
    let op = req["op"] as? String ?? ""
    switch op {
    case "ping":
        // Round-trip through the Go c-archive: an unknown op comes back as a
        // JSON error from session.Manager, which is enough to show the
        // archive is linked and running in this process.
        let goReply: String = {
            let req = strdup("{\"id\":1,\"op\":\"proto124.ping\"}")
            defer { free(req) }
            guard let p = kfp_call(req) else { return "nil" }
            defer { kfp_free(p) }
            return String(cString: p)
        }()
        done(["ok": true, "pid": Int(getpid()), "peer": peer, "from": req["from"] ?? "", "go": goReply,
              "container": container?.path ?? "nil"])
    case "clone":
        // The appex clonefile'd FileProvider's temp file into the container
        // and hands over the path; read it and remove it, as a commit would.
        let path = req["path"] as? String ?? ""
        do {
            let d = try Data(contentsOf: URL(fileURLWithPath: path))
            try FileManager.default.removeItem(atPath: path)
            done(["ok": true, "bytes": d.count, "removed": true])
        } catch {
            done(["ok": false, "error": "\(error)"])
        }
    case "signal":
        NSFileProviderManager.getDomainsWithCompletionHandler { domains, err in
            if let err {
                done(["ok": false, "error": "getDomains: \(err)"])
                return
            }
            let group = DispatchGroup()
            var results: [String] = []
            let lock = NSLock()
            for d in domains {
                guard let m = NSFileProviderManager(for: d) else {
                    lock.lock(); results.append("\(d.displayName): no manager"); lock.unlock()
                    continue
                }
                group.enter()
                m.signalEnumerator(for: .workingSet) { e in
                    lock.lock(); results.append("\(d.displayName): \(e.map { "\($0)" } ?? "ok")"); lock.unlock()
                    group.leave()
                }
            }
            group.notify(queue: .global()) {
                done(["ok": true, "domains": domains.count, "results": results.sorted()])
            }
        }
    default:
        done(["ok": false, "error": "unknown op \(op)"])
    }
}

func parse(_ s: String) -> [String: Any] {
    (try? JSONSerialization.jsonObject(with: Data(s.utf8))) as? [String: Any] ?? [:]
}

// MARK: Mach XPC listener

let queue = DispatchQueue(label: "kbwriter")
let listener = xpc_connection_create_mach_service(serviceName, queue, UInt64(XPC_CONNECTION_MACH_SERVICE_LISTENER))

xpc_connection_set_event_handler(listener) { peer in
    guard xpc_get_type(peer) == XPC_TYPE_CONNECTION else {
        note("listener event: \(String(cString: xpc_copy_description(peer)))")
        return
    }
    let pid = xpc_connection_get_pid(peer)
    let rc = xpc_connection_set_peer_code_signing_requirement(peer, peerRequirement)
    note("peer connection pid=\(pid) set_peer_code_signing_requirement=\(rc)")

    xpc_connection_set_event_handler(peer) { msg in
        if xpc_get_type(msg) == XPC_TYPE_ERROR {
            // XPC_ERROR_PEER_CODE_SIGNING_REQUIREMENT shows up here for a peer
            // that fails the requirement.
            note("peer pid=\(pid) error: \(String(cString: xpc_copy_description(msg)))")
            return
        }
        guard xpc_get_type(msg) == XPC_TYPE_DICTIONARY else { return }
        let body = xpc_dictionary_get_string(msg, "json").map { String(cString: $0) } ?? "{}"
        note("xpc request pid=\(pid): \(body)")
        handle(parse(body), peer: "xpc pid \(pid)") { reply in
            guard let r = xpc_dictionary_create_reply(msg) else { return }
            xpc_dictionary_set_string(r, "json", json(reply))
            xpc_connection_send_message(peer, r)
        }
    }
    xpc_connection_resume(peer)
}
xpc_connection_resume(listener)
note("kbwriter started; mach service \(serviceName); container \(container?.path ?? "nil")")

// MARK: unix socket fallback

func serveSocket() {
    guard let c = container else { note("socket: no container"); return }
    // sun_path is 104 bytes; bind a short relative name from inside the
    // container (124 "Transport").
    FileManager.default.changeCurrentDirectoryPath(c.path)
    unlink("w.sock")
    let fd = socket(AF_UNIX, SOCK_STREAM, 0)
    var addr = sockaddr_un()
    addr.sun_family = sa_family_t(AF_UNIX)
    withUnsafeMutableBytes(of: &addr.sun_path) { p in "w.sock".utf8CString.withUnsafeBytes { p.copyMemory(from: $0) } }
    let len = socklen_t(MemoryLayout<sockaddr_un>.size)
    let b = withUnsafePointer(to: &addr) { $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { bind(fd, $0, len) } }
    guard b == 0, listen(fd, 8) == 0 else { note("socket: bind/listen errno \(errno)"); return }
    note("socket: listening on \(c.path)/w.sock")
    Thread.detachNewThread {
        while true {
            let cfd = accept(fd, nil, nil)
            if cfd < 0 { continue }
            Thread.detachNewThread {
                let h = FileHandle(fileDescriptor: cfd, closeOnDealloc: true)
                guard let line = String(data: h.availableData, encoding: .utf8) else { return }
                note("socket request: \(line.trimmingCharacters(in: .newlines))")
                let sem = DispatchSemaphore(value: 0)
                handle(parse(line), peer: "socket") { reply in
                    h.write(Data((json(reply) + "\n").utf8))
                    sem.signal()
                }
                sem.wait()
            }
        }
    }
}
serveSocket()

dispatchMain()
