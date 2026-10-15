// FFIItem → NSFileProviderItem mapping (prompts/design.md §6): metadata straight
// from the kopia DirEntry, contentVersion from the kopia ObjectID (or the
// local generation for dirty items), read-only capabilities until P7.

import FileProvider
import UniformTypeIdentifiers

final class Item: NSObject, NSFileProviderItemProtocol {
    let ffi: FFIItem
    let readOnlyDomain: Bool

    init(_ ffi: FFIItem, readOnlyDomain: Bool = false) {
        self.ffi = ffi
        self.readOnlyDomain = readOnlyDomain
        super.init()
    }

    var itemIdentifier: NSFileProviderItemIdentifier {
        DomainSession.fpID(ffi.id)
    }

    var parentItemIdentifier: NSFileProviderItemIdentifier {
        ffi.id == "root" ? .rootContainer : DomainSession.fpID(ffi.parent)
    }

    var filename: String { ffi.name }

    /// A directory fileproviderd handed us as a package (prompts/074): one
    /// document-like item whose children it never sees. Reporting it as
    /// `.folder` instead is an itemKindMismatch.
    var isPackage: Bool { ffi.type == "d" && ffi.packageType != nil }

    var contentType: UTType {
        if isPackage {
            return ffi.packageType.flatMap { UTType($0) } ?? .package
        }

        switch ffi.type {
        case "d":
            return .folder
        case "s":
            return .symbolicLink
        default:
            // prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md tactic 2:
            // git-annex's hashed key names preserve the original extension, so
            // without this a git-annex object under a `.git` tree gets the same
            // rich, specific UTType as a real media file, inviting whatever
            // deeper content analysis Spotlight does for that type. Deliberately
            // generic here regardless of the file's own extension.
            if ffi.underGit == true {
                return .data
            }

            let ext = (ffi.name as NSString).pathExtension
            if !ext.isEmpty, let ut = UTType(filenameExtension: ext) {
                return ut
            }

            return .data
        }
    }

    var documentSize: NSNumber? {
        ffi.type == "f" ? NSNumber(value: ffi.size) : nil
    }

    /// Required for any item declaring contentType .symbolicLink
    /// (NSFileProviderItem.h) — without it, fileproviderd bounces
    /// fetch-content with NSFeatureUnsupportedError before ever calling
    /// into the extension (prompts/065).
    var symlinkTargetPath: String? {
        ffi.type == "s" ? ffi.symlinkTarget : nil
    }

    var contentModificationDate: Date? { ffi.modTime }

    /// Upload (snapshot) state (design followup P2). A dirty item has local
    /// edits not yet captured in a kopia snapshot — Finder shows the "waiting"
    /// badge (`isUploaded == false`) across the debounce window, and spins
    /// (`isUploading == true`) while the snapshot push is actually running.
    /// Clean items (including every item in a read-only domain) are uploaded.
    var isUploaded: Bool { !(ffi.dirty ?? false) }

    var isUploading: Bool { ffi.uploading ?? false }

    var itemVersion: NSFileProviderItemVersion {
        NSFileProviderItemVersion(
            contentVersion: Data(ffi.version.utf8),
            metadataVersion: Data("\(ffi.name)|\(ffi.size)|\(ffi.modTime.timeIntervalSince1970)".utf8))
    }

    /// Content policy (design followup P0). Files download on demand and may be
    /// purged — this is what makes Finder's built-in "Remove Download" (and OS
    /// eviction) work at all: the default `.inherited` leaves items
    /// non-evictable, so eviction fails with NSFileProviderErrorNonEvictable
    /// (-2008). Directories have no content to evict, so they keep the default;
    /// a package is one document to fileproviderd, so it is evictable like a
    /// file and comes back through package.materialize (prompts/074).
    var contentPolicy: NSFileProviderContentPolicy {
        ffi.type == "f" || isPackage ? .downloadLazily : .inherited
    }

    var capabilities: NSFileProviderItemCapabilities {
        // Read-only domains (including a pinned-manifest "Restore from…" mount,
        // prompts/054) are strictly read-only.
        if readOnlyDomain {
            return ffi.type == "d" && !isPackage ? [.allowsReading, .allowsContentEnumerating] : [.allowsReading]
        }

        // Mutable top: full read/write (no trashing — Q9 deletes for real).
        if ffi.type == "d" && !isPackage {
            return [.allowsReading, .allowsContentEnumerating, .allowsAddingSubItems,
                    .allowsRenaming, .allowsReparenting, .allowsDeleting]
        }

        return [.allowsReading, .allowsWriting, .allowsRenaming,
                .allowsReparenting, .allowsDeleting]
    }
}
