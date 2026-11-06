// readbench: download benchmark for a mounted KopiaBrowser domain (VM only).
// Evicts each file (FileManager.evictUbiquitousItem, as Finder's Remove
// Download does), waits until it's dataless, then reads every file in
// parallel to EOF and prints per-file and aggregate MB/s.
//
//   readbench FILE...
//
// Built and run by tools/vm/readbench.sh.

import Foundation

let files = CommandLine.arguments.dropFirst().map { URL(fileURLWithPath: $0) }
guard !files.isEmpty else {
    FileHandle.standardError.write("usage: readbench FILE...\n".data(using: .utf8)!)
    exit(2)
}

func isDownloaded(_ u: URL) -> Bool {
    var u = u
    u.removeAllCachedResourceValues()
    let s = try? u.resourceValues(forKeys: [.ubiquitousItemDownloadingStatusKey]).ubiquitousItemDownloadingStatus
    return s == .current || s == .downloaded
}

// Right after a read, something (Spotlight) can hold the file for a while:
// evict fails with EBUSY. Retry for up to a minute.
for u in files where isDownloaded(u) {
    var tries = 0
    while true {
        do { try FileManager.default.evictUbiquitousItem(at: u); break } catch {
            tries += 1
            if tries >= 60 { print("evict \(u.lastPathComponent): \(error)"); exit(1) }
            Thread.sleep(forTimeInterval: 1)
        }
    }
}
let deadline = Date().addingTimeInterval(60)
while files.contains(where: isDownloaded) {
    if Date() > deadline { print("FAIL: files still downloaded after 60 s"); exit(1) }
    Thread.sleep(forTimeInterval: 0.5)
}

let lock = NSLock()
var total = 0
let t0 = Date()
DispatchQueue.concurrentPerform(iterations: files.count) { i in
    let u = files[i]
    let start = Date()
    var n = 0
    do {
        let fh = try FileHandle(forReadingFrom: u)
        while let d = try fh.read(upToCount: 1 << 20), !d.isEmpty { n += d.count }
        try fh.close()
    } catch {
        print("read \(u.lastPathComponent): \(error)")
    }
    let s = Date().timeIntervalSince(start)
    lock.lock()
    total += n
    print(String(format: "%@ %.0f MB in %.1f s = %.1f MB/s", u.lastPathComponent, Double(n) / 1e6, s, Double(n) / 1e6 / s))
    lock.unlock()
}
let s = Date().timeIntervalSince(t0)
print(String(format: "aggregate: %d files, %.0f MB in %.1f s = %.1f MB/s", files.count, Double(total) / 1e6, s, Double(total) / 1e6 / s))
