// FFIItem → NSFileProviderItem mapping (prompts/design.md §6): metadata straight
// from the kopia DirEntry, contentVersion from the kopia ObjectID (or the
// local generation for dirty items), read-only capabilities until P7.

import CryptoKit
import Darwin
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
            contentVersion: Data((Faults.staleVersion(ffi.id) || Faults.staleVersion(ffi.name) ? "fault-stale" : ffi.version).utf8),
            metadataVersion: Data("\(ffi.name)|\(ffi.size)|\(ffi.modTime.timeIntervalSince1970)|\(ffi.mode ?? 0)|\(Self.xattrsDigest(ffi.xattrs))".utf8))
    }

    /// Short, order-independent digest of the xattrs for the metadata version,
    /// so an xattr or tag change made elsewhere (another Mac, the kopia CLI)
    /// reaches fileproviderd (prompts/112). Empty when there are none.
    static func xattrsDigest(_ xattrs: [String: Data]?) -> String {
        guard let xattrs, !xattrs.isEmpty else {
            return ""
        }

        var hasher = SHA256()
        for name in xattrs.keys.sorted() {
            hasher.update(data: Data(name.utf8))
            hasher.update(data: Data([0]))
            hasher.update(data: xattrs[name]!)
            hasher.update(data: Data([0]))
        }

        return hasher.finalize().prefix(8).map { String(format: "%02x", $0) }.joined()
    }

    /// The xattr that holds Finder tags on disk. fileproviderd carries it as
    /// tagData, never in extendedAttributes; the header documents its value as
    /// a valid tagData input (NSFileProviderItem.h).
    static let userTagsXattr = "com.apple.metadata:_kMDItemUserTags"

    /// xattrs fileproviderd carries as item properties or as content, never
    /// in extendedAttributes (NSFileProviderItem.h): Finder info (typeAndCreator
    /// and flags), tags (tagData), lastUsedDate, and the resource fork.
    static let xattrsCarriedElsewhere: Set<String> = [
        "com.apple.FinderInfo", userTagsXattr, "com.apple.lastuseddate#PS", "com.apple.ResourceFork",
    ]

    /// The names Provider's Info.plist lists under
    /// NSExtensionFileProviderAdditionalSyncableExtendedAttributes
    /// (prompts/169). Both are SYNCABLE+NO_EXPORT (flags 0x9), which
    /// fileproviderd never sends unless listed; listed, they sync both ways
    /// (guest macOS 27.2, 2026-11-11). Kept equal to the Info.plist and to
    /// fpaudit's copy by gokopiafp/cmd/fpaudit's
    /// TestAdditionalSyncableMatchesInfoPlist.
    static let additionalSyncableXattrs: Set<String> = [
        "com.apple.metadata:kMDItemWhereFroms", "com.apple.metadata:kMDItemFinderComment",
    ]

    /// Whether fileproviderd lists name in extendedAttributes: a name the
    /// Info.plist lists, else the system's sync rule
    /// (xattr_preserve_for_intent, which also honours a "#S" name suffix)
    /// minus NO_EXPORT names, which fileproviderd never sends (164 decision
    /// 22), minus the xattrs it carries some other way. Others never reach
    /// the extension; kopia keeps whatever value it already has, so a modify
    /// can't erase them (prompts/169).
    static func fileProviderSyncs(_ name: String) -> Bool {
        if xattrsCarriedElsewhere.contains(name) {
            return false
        }
        if additionalSyncableXattrs.contains(name) {
            return true
        }
        let noExport: xattr_flags_t = 0x0001 // XATTR_FLAG_NO_EXPORT
        return xattr_preserve_for_intent(name, xattr_operation_intent_t(XATTR_OPERATION_INTENT_SYNC)) != 0
            && xattr_flags_from_name(name) & noExport == 0
    }

    /// The xattrs kopia stores that fileproviderd syncs (prompts/112). It
    /// writes them onto the materialized file and sends changes back through
    /// modifyItem; what it sent must come back here or Finder drops it.
    var extendedAttributes: [String: Data] {
        (ffi.xattrs ?? [:]).filter { Self.fileProviderSyncs($0.key) }
    }

    /// Finder tags, stored in kopia as the on-disk tag xattr and handed to
    /// fileproviderd as those bytes: "the system supports the value of the
    /// `com.apple.metadata:_kMDItemUserTags` xattr as a valid `tagData` blob
    /// input" (NSFileProviderItem.h). A tag stored before prompts/159 holds
    /// fileproviderd's archive; it is read as the xattr encoding.
    var tagData: Data? { ffi.xattrs?[Self.userTagsXattr].flatMap(Self.tagXattr(fromTagData:)) }

    /// The com.apple.metadata:_kMDItemUserTags value for a tagData blob
    /// (prompts/159). The header calls tagData "an abstract data blob"; what
    /// fileproviderd sends on modifyItem (guest macOS 27.2) is an
    /// NSKeyedArchiver plist of {v: 1, t: [[name, color], ...]}, while Finder,
    /// `kopia restore` and every other reader of the xattr expect a binary
    /// plist array of "name\ncolor" strings. The archive is converted; any
    /// other blob (already the xattr's encoding, or a shape this doesn't know)
    /// is kept as it came. nil when the archive holds no tags.
    static func tagXattr(fromTagData data: Data) -> Data? {
        guard let names = tagNames(fromArchive: data) else {
            return data
        }
        if names.isEmpty {
            return nil
        }
        return try? PropertyListSerialization.data(fromPropertyList: names, format: .binary, options: 0)
    }

    /// The xattr's "name\ncolor" strings held in fileproviderd's tagData
    /// archive, or nil when data isn't that archive.
    private static func tagNames(fromArchive data: Data) -> [String]? {
        guard let plist = try? PropertyListSerialization.propertyList(from: data, format: nil) as? [String: Any],
              plist["$archiver"] as? String == "NSKeyedArchiver",
              let root = try? NSKeyedUnarchiver.unarchivedObject(
                  ofClasses: [NSDictionary.self, NSArray.self, NSString.self, NSNumber.self], from: data) as? [String: Any],
              let tags = root["t"] as? [Any] else {
            return nil
        }

        var names: [String] = []
        for tag in tags {
            guard let pair = tag as? [Any], let name = pair.first as? String else {
                return nil
            }
            let color = pair.count > 1 ? (pair[1] as? NSNumber)?.intValue ?? 0 : 0
            names.append("\(name)\n\(color)")
        }
        return names
    }

    /// The full xattr set to store after fileproviderd sent the fields in
    /// fields: the names it syncs come from extendedAttributes (absent ones were
    /// removed), the tags from tagData, and every other xattr kopia holds is
    /// kept, because fileproviderd never sees those. Tags are stored in the
    /// xattr's own encoding (tagXattr, prompts/159), and a tag stored earlier
    /// in fileproviderd's archive is rewritten that way. nil when neither
    /// field changed.
    static func mergedXattrs(current: [String: Data], extendedAttributes: [String: Data]?, tagData: Data?,
                             fields: NSFileProviderItemFields) -> [String: Data]? {
        let syncsXattrs = fields.contains(.extendedAttributes)
        let syncsTags = fields.contains(.tagData)
        guard syncsXattrs || syncsTags else {
            return nil
        }

        var merged = current
        if syncsXattrs {
            merged = merged.filter { !fileProviderSyncs($0.key) }
            for (name, value) in extendedAttributes ?? [:] {
                merged[name] = value
            }
        }

        if syncsTags {
            if let tagData, !tagData.isEmpty {
                merged[userTagsXattr] = tagXattr(fromTagData: tagData)
            } else {
                merged[userTagsXattr] = nil
            }
        } else if let stored = merged[userTagsXattr] {
            merged[userTagsXattr] = tagXattr(fromTagData: stored)
        }

        return merged
    }

    /// The owner's rwx bits of the kopia mode, all FileProvider can express
    /// (prompts/111); group/other bits stay in kopia only. Readable is always
    /// set, so fileproviderd can still read a file to upload it. Directories
    /// always get rwx: fileproviderd creates and removes the placeholders
    /// inside them, so a read-only one (say a 0555 Go module cache dir) must
    /// not be shown read-only. An unknown mode (0) shows rw- (rwx for a
    /// directory), the previous behaviour.
    var fileSystemFlags: NSFileProviderFileSystemFlags {
        if ffi.type == "d" {
            return [.userReadable, .userWritable, .userExecutable]
        }

        guard let mode = ffi.mode, mode != 0 else {
            return [.userReadable, .userWritable]
        }

        // prompts/170: readable only with the owner's r bit, as w and x.
        var flags: NSFileProviderFileSystemFlags = []
        if mode & 0o400 != 0 {
            flags.insert(.userReadable)
        }
        if mode & 0o200 != 0 {
            flags.insert(.userWritable)
        }
        if mode & 0o100 != 0 {
            flags.insert(.userExecutable)
        }

        return flags
    }

    /// The owner's rwx bits (0o700) for fileSystemFlags, the inverse of
    /// Item.fileSystemFlags, for createItem/modifyItem (prompts/111).
    static func userMode(_ flags: NSFileProviderFileSystemFlags) -> UInt32 {
        var mode: UInt32 = 0
        if flags.contains(.userReadable) {
            mode |= 0o400
        }
        if flags.contains(.userWritable) {
            mode |= 0o200
        }
        if flags.contains(.userExecutable) {
            mode |= 0o100
        }

        return mode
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

        // Mutable top: full read/write. `.allowsTrashing` is what makes Finder
        // offer Move to Trash at all (prompts/185). The domain has no trash
        // of its own (Q9): it is added with supportsSyncingTrash = false
        // (prompts/172), so a trash arrives here as a real deleteItem and the
        // item goes to the user's ~/.Trash.
        if ffi.type == "d" && !isPackage {
            return [.allowsReading, .allowsContentEnumerating, .allowsAddingSubItems,
                    .allowsRenaming, .allowsReparenting, .allowsDeleting, .allowsTrashing]
        }

        return [.allowsReading, .allowsWriting, .allowsRenaming,
                .allowsReparenting, .allowsDeleting, .allowsTrashing]
    }
}
