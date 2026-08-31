// prompts/061: put-back workaround for a kopia source whose snapshot root is
// a single file, not a directory (060's finding — such a source can never be
// mounted, since root enumeration unconditionally calls ReadDir). There is
// no live domain to browse to, so instead of a mount toggle the picker's
// snapshot row offers a direct "Put Back…" to a destination the user picks.
//
// Cheap path: if the chosen destination falls inside an already-mounted
// read-write domain's own mount tree, this reuses 063/064's already-built
// cross-process graft machinery (PutBackXPC.accept) unchanged — a
// store-level graft, no content read or re-upload. Fallback path: an
// ordinary filesystem destination gets the content downloaded and written
// there directly, chunked the same way DomainSession.read already does
// (reimplemented here rather than reused, since DomainSession itself is
// KopiaExtension-internal, not part of its public surface).
//
// Both paths open their own throwaway, read-only session pinned to the exact
// manifest (the same mechanism DomainModel.listSnapshots already uses) and
// resolve its ROOT item via history.putback.resolve — prompts/061 also
// widened that op's Go-side guard (gokopiafp/session/putback.go) to allow
// resolving the domain root specifically when it is a file or symlink, not a
// directory: for a file-rooted source, the entire snapshot IS that one item.

import FileProvider
import Foundation
import KopiaExtension

enum FileRootedPutBack {
    private struct ResolveResult: Decodable {
        let dirPath: String
        let dirEntry: String
    }

    /// Puts back `manifest`'s root item — the whole snapshot — to
    /// `destinationURL`, a directory the user picked via NSOpenPanel.
    /// Returns a short human-readable summary of what happened.
    static func run(source: String, manifest: ManifestOut, destinationURL: URL,
                    rwDomains: [DomainConfig], progress: Progress) async throws -> String {
        guard let configURL = Shared.kopiaConfigPath,
              let password = CredentialStore.password(account: configURL.path) else {
            throw CocoaError(.fileNoSuchFile, userInfo: [NSLocalizedDescriptionKey: "no repository connected"])
        }

        // Decide the destination BEFORE opening any Go session: cheap-path
        // detection only needs FileProvider APIs, and deciding first means
        // the session, once opened, is used for exactly the one thing the
        // chosen path actually needs.
        let destMatch = try await matchingReadWriteDomain(among: rwDomains, containing: destinationURL)

        let stateDir = FileManager.default.temporaryDirectory
            .appendingPathComponent("kopiabrowser-putback-\(UUID().uuidString)", isDirectory: true)
        try FileManager.default.createDirectory(at: stateDir, withIntermediateDirectories: true)
        defer { try? FileManager.default.removeItem(at: stateDir) }

        let opened: RepoOpenResult = try KopiaFFI.call(op: "repo.open", args: RepoOpenArgs(
            configPath: configURL.path, password: password, source: source,
            stateDir: stateDir.path, readOnly: true, manifestID: manifest.id))
        defer { try? KopiaFFI.callVoid(op: "repo.close", handle: opened.handle, args: nil as KopiaFFI.Nothing?) }

        let resolved: ResolveResult = try KopiaFFI.call(
            op: "history.putback.resolve", handle: opened.handle, args: ["itemID": "root"])

        if let (domain, relativeDirPath) = destMatch {
            try PutBackXPC.accept(dirPath: relativeDirPath, dirEntryJSON: resolved.dirEntry, into: domain)
            return "Put back “\(opened.root.name)” into \(domain.displayName)."
        }

        let destFileURL = destinationURL.appendingPathComponent(opened.root.name)
        guard FileManager.default.createFile(atPath: destFileURL.path, contents: nil) else {
            throw CocoaError(.fileWriteUnknown,
                             userInfo: [NSLocalizedDescriptionKey: "couldn’t create \(destFileURL.path)"])
        }

        progress.totalUnitCount = max(opened.root.size, 1)
        try readContent(handle: opened.handle, itemID: "root", length: opened.root.size,
                        into: destFileURL, progress: progress)

        return "Put back “\(opened.root.name)” (\(opened.root.size) bytes) to \(destinationURL.path)."
    }

    /// Finds the read-write domain (if any) whose live mount tree contains
    /// `url`, and `url`'s path relative to that domain's root — the
    /// destination `history.putback.accept` needs to place the item at the
    /// directory the user actually chose, not wherever the source's own
    /// (here always empty, since the source is one root file) path was.
    /// Resolves each candidate's mount root via getUserVisibleURL, the same
    /// call PutBackView.chooseFilesAndRun already makes cross-domain.
    private static func matchingReadWriteDomain(among rw: [DomainConfig], containing url: URL)
        async throws -> (domain: NSFileProviderDomain, relativeDirPath: String)? {
        for cfg in rw {
            let domain = NSFileProviderDomain(
                identifier: NSFileProviderDomainIdentifier(rawValue: cfg.id), displayName: cfg.displayName)

            guard let rootURL = try? await withCheckedThrowingContinuation({ (cont: CheckedContinuation<URL, Error>) in
                NSFileProviderManager(for: domain)?.getUserVisibleURL(for: .rootContainer) { url, error in
                    if let url {
                        cont.resume(returning: url)
                    } else {
                        cont.resume(throwing: error ?? CocoaError(.fileNoSuchFile))
                    }
                }
            }) else { continue }

            if let rel = relativePath(of: url, under: rootURL) {
                return (domain, rel)
            }
        }

        return nil
    }

    /// `url`'s path relative to `root`, or nil if `url` doesn't fall under
    /// `root` at all. Both are standardized first so a trailing slash or a
    /// resolved-vs-unresolved symlink path component (NSOpenPanel can hand
    /// back either) doesn't cause a false negative.
    static func relativePath(of url: URL, under root: URL) -> String? {
        let urlParts = url.standardizedFileURL.pathComponents
        let rootParts = root.standardizedFileURL.pathComponents

        guard urlParts.count >= rootParts.count, Array(urlParts.prefix(rootParts.count)) == rootParts else {
            return nil
        }

        return urlParts.dropFirst(rootParts.count).joined(separator: "/")
    }

    /// Chunked content download, mirroring DomainSession.read (KopiaExtension-
    /// internal, not reusable directly from the app) — reads `length` bytes
    /// of `itemID` from the still-open session `handle` and writes them to
    /// `url`, an already-created empty file.
    private static func readContent(handle: UInt64, itemID: String, length: Int64, into url: URL,
                                    progress: Progress) throws {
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
                try KopiaFFI.read(handle: handle, itemID: itemID, offset: done,
                                  into: UnsafeMutableRawBufferPointer(rebasing: raw[0..<want]))
            }

            if n == 0 {
                break // EOF
            }

            try fh.seek(toOffset: UInt64(done))
            try fh.write(contentsOf: buf[0..<n])
            done += Int64(n)
            progress.completedUnitCount = done
        }
    }
}
