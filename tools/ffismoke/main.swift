// ffismoke — documents/design.md P3 acceptance test: drive libkopiafp.a's C ABI end to
// end against the P0 test repository. Build and run via `make smoke`.
//
// Flow: register the event callback, repo.open, enumerate the root, read
// README.txt whole and bigasset.bin ranged (byte-comparing both against the
// on-disk fixture), stats.get, repo.close.

import Foundation

let testRepo = "/tmp/kopiabrowser-testrepo"

func fail(_ msg: String) -> Never {
    FileHandle.standardError.write("ffismoke: FAIL: \(msg)\n".data(using: .utf8)!)
    exit(1)
}

func call(_ request: [String: Any]) -> [String: Any] {
    let data = try! JSONSerialization.data(withJSONObject: request)
    let json = String(data: data, encoding: .utf8)!

    let raw = json.withCString { kfp_call(UnsafeMutablePointer(mutating: $0)) }
    guard let raw else { fail("kfp_call returned NULL") }
    defer { kfp_free(raw) }

    let response = String(cString: raw)
    guard let parsed = try? JSONSerialization.jsonObject(with: response.data(using: .utf8)!) as? [String: Any] else {
        fail("unparseable response: \(response)")
    }

    if let err = parsed["error"] as? [String: Any] {
        fail("op \(request["op"] ?? "?") failed: \(err["code"] ?? "?"): \(err["message"] ?? "?")")
    }

    return parsed["result"] as! [String: Any]
}

func enumerate(handle: UInt64, itemID: String) -> [String: [String: Any]] {
    let result = call(["op": "dir.enumerate", "handle": handle, "args": ["itemID": itemID]])
    var byName = [String: [String: Any]]()
    for item in result["items"] as! [[String: Any]] {
        byName[item["name"] as! String] = item
    }
    return byName
}

func readAll(handle: UInt64, itemID: String, size: Int) -> Data {
    var out = Data()
    var buf = [UInt8](repeating: 0, count: 1 << 20)
    while out.count < size {
        let n = buf.withUnsafeMutableBufferPointer { p in
            itemID.withCString { id in
                kfp_read(handle, UnsafeMutablePointer(mutating: id), Int64(out.count), p.baseAddress, Int64(p.count))
            }
        }
        if n < 0 { fail("kfp_read error \(n)") }
        if n == 0 { break }
        out.append(contentsOf: buf[0..<Int(n)])
    }
    return out
}

// ---- preconditions

guard FileManager.default.fileExists(atPath: testRepo + "/.complete") else {
    fail("test repository missing; run tools/mkrepo.sh first")
}

// ---- event callback (must be registered exactly once, any thread may fire it)

kfp_set_event_callback { json in
    if let json { print("ffismoke: event: \(String(cString: json))") }
}

// ---- open

let stateDir = NSTemporaryDirectory() + "ffismoke-\(ProcessInfo.processInfo.processIdentifier)"
let openResult = call(["op": "repo.open", "args": [
    "configPath": testRepo + "/config",
    "password": "test-password",
    "source": "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source",
    "stateDir": stateDir,
]])
let handle = (openResult["handle"] as! NSNumber).uint64Value
guard (openResult["root"] as! [String: Any])["id"] as! String == "root" else { fail("no root item") }

// ---- list root

let root = enumerate(handle: handle, itemID: "root")
for expected in ["README.txt", "media", "docs", "code", "link-to-readme"] {
    guard root[expected] != nil else { fail("root listing missing \(expected)") }
}

// ---- whole-file read, byte-compared with the fixture

let readme = root["README.txt"]!
let readmeID = readme["id"] as! String
let fixtureReadme = try! Data(contentsOf: URL(fileURLWithPath: testRepo + "/source/README.txt"))
let gotReadme = readAll(handle: handle, itemID: readmeID, size: (readme["size"] as! NSNumber).intValue)
guard gotReadme == fixtureReadme else { fail("README.txt content mismatch (\(gotReadme.count) vs \(fixtureReadme.count) bytes)") }

// ---- ranged read on the 64 MiB media asset

let media = enumerate(handle: handle, itemID: root["media"]!["id"] as! String)
let big = media["bigasset.bin"]!
let bigID = big["id"] as! String
let offset: Int64 = (1 << 20) + 7
let length = 64 << 10

var rangeBuf = [UInt8](repeating: 0, count: length)
let n = rangeBuf.withUnsafeMutableBufferPointer { p in
    bigID.withCString { id in
        kfp_read(handle, UnsafeMutablePointer(mutating: id), offset, p.baseAddress, Int64(p.count))
    }
}
guard n == Int64(length) else { fail("ranged read returned \(n), want \(length)") }

let fh = FileHandle(forReadingAtPath: testRepo + "/source/media/bigasset.bin")!
try! fh.seek(toOffset: UInt64(offset))
let fixtureRange = fh.readData(ofLength: length)
guard Data(rangeBuf) == fixtureRange else { fail("ranged read content mismatch at offset \(offset)") }

// ---- stats + close

_ = call(["op": "stats.get", "handle": handle])
_ = call(["op": "repo.close", "handle": handle])
try? FileManager.default.removeItem(atPath: stateDir)

print("FFI SMOKE OK: open, enumerate, whole read (\(gotReadme.count) B), ranged read (\(length) B @ \(offset)), close")
