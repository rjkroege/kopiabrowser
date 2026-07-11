// FFIItem → NSFileProviderItem mapping (design.md §6): metadata straight
// from the kopia DirEntry, contentVersion from the kopia ObjectID (or the
// local generation for dirty items), read-only capabilities until P7.

import FileProvider
import UniformTypeIdentifiers

final class Item: NSObject, NSFileProviderItemProtocol {
    let ffi: FFIItem

    init(_ ffi: FFIItem) {
        self.ffi = ffi
        super.init()
    }

    var itemIdentifier: NSFileProviderItemIdentifier {
        DomainSession.fpID(ffi.id)
    }

    var parentItemIdentifier: NSFileProviderItemIdentifier {
        ffi.id == "root" ? .rootContainer : DomainSession.fpID(ffi.parent)
    }

    var filename: String { ffi.name }

    var contentType: UTType {
        switch ffi.type {
        case "d":
            return .folder
        case "s":
            return .symbolicLink
        default:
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

    var contentModificationDate: Date? { ffi.modTime }

    var itemVersion: NSFileProviderItemVersion {
        NSFileProviderItemVersion(
            contentVersion: Data(ffi.version.utf8),
            metadataVersion: Data("\(ffi.name)|\(ffi.size)|\(ffi.modTime.timeIntervalSince1970)".utf8))
    }

    /// Items in the `.snapshots/` history tree are strictly read-only
    /// (design Q3), regardless of the write path landing in P7.
    var isHistorical: Bool {
        ffi.id == ".snapshots" || ffi.id.hasPrefix("snap:")
    }

    var capabilities: NSFileProviderItemCapabilities {
        // read-only until the write path lands (P7); history stays read-only
        ffi.type == "d" ? [.allowsReading, .allowsContentEnumerating] : [.allowsReading]
    }
}
