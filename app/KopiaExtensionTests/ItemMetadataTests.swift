// Item metadata mapping (prompts/112, 111): xattrs, Finder tags and the
// owner's permission bits between FFIItem and NSFileProviderItem. Pure
// mapping, no FFI call.

import FileProvider
import XCTest
@testable import KopiaExtension

final class ItemMetadataTests: XCTestCase {
    private func ffi(type: String = "f", mode: UInt32? = nil, xattrs: [String: Data]? = nil) -> FFIItem {
        var f = FFIItem(id: "i1", parent: "root", name: "file.txt", type: type, size: 10,
                        modTime: Date(timeIntervalSince1970: 1_000_000), dirty: nil, uploading: nil,
                        version: "v1", underGit: nil, symlinkTarget: nil)
        f.mode = mode
        f.xattrs = xattrs
        return f
    }

    private let tags = Data("bplist00-tags".utf8)
    private let finderInfo = Data(repeating: 1, count: 32)

    func testDecodesModeAndBase64Xattrs() throws {
        let json = #"{"id":"i1","parent":"root","name":"a","type":"f","size":1,"modTime":"2026-10-29T00:00:00Z","version":"v","mode":493,"xattrs":{"com.apple.metadata:kMDItemWhereFroms":"cmVk"}}"#
        let item = try KopiaFFI.decoder.decode(FFIItem.self, from: Data(json.utf8))
        XCTAssertEqual(item.mode, 0o755)
        XCTAssertEqual(item.xattrs?["com.apple.metadata:kMDItemWhereFroms"], Data("red".utf8))
    }

    func testExtendedAttributesListOnlyWhatFileProviderSyncs() {
        let item = Item(ffi(xattrs: [
            "com.apple.metadata:kMDItemWhereFroms": Data("w".utf8), // syncable
            "org.liqui.x#S": Data("s".utf8),                          // syncable by suffix
            "org.liqui.private": Data("p".utf8),                      // not syncable
            Item.userTagsXattr: tags,                                 // carried as tagData
            "com.apple.FinderInfo": finderInfo,                       // carried as properties
        ]))

        XCTAssertEqual(Set(item.extendedAttributes.keys), ["com.apple.metadata:kMDItemWhereFroms", "org.liqui.x#S"])
        XCTAssertEqual(item.tagData, tags)
    }

    func testMergeKeepsWhatFileProviderNeverSees() {
        let current: [String: Data] = [
            "com.apple.metadata:kMDItemWhereFroms": Data("old".utf8),
            "org.liqui.private": Data("p".utf8),
            "com.apple.FinderInfo": finderInfo,
            Item.userTagsXattr: tags,
        ]

        // fileproviderd removed WhereFroms (synced through the Info.plist
        // list, prompts/169) and added a #S name; tags unchanged.
        let merged = Item.mergedXattrs(current: current, extendedAttributes: ["org.liqui.x#S": Data("s".utf8)],
                                       tagData: nil, fields: .extendedAttributes)

        XCTAssertEqual(merged, [
            "org.liqui.x#S": Data("s".utf8),
            "org.liqui.private": Data("p".utf8),
            "com.apple.FinderInfo": finderInfo,
            Item.userTagsXattr: tags,
        ])
    }

    /// prompts/169: fileproviderd never sends a SYNCABLE+NO_EXPORT name
    /// unless the extension's Info.plist lists it under
    /// NSExtensionFileProviderAdditionalSyncableExtendedAttributes. Listed
    /// (WhereFroms, FinderComment): synced, so a modify without one removed
    /// it. Unlisted: never sent, so it is kept like any unsynced name.
    func testNoExportNameIsKeptUnlessListed() {
        let flags: xattr_flags_t = 0x0008 | 0x0001 // XATTR_FLAG_SYNCABLE | XATTR_FLAG_NO_EXPORT
        guard let c = xattr_name_with_flags("org.liqui.noexport", flags) else {
            return XCTFail("xattr_name_with_flags")
        }
        let unlisted = String(cString: c)
        free(c)
        XCTAssertNotEqual(xattr_preserve_for_intent(unlisted, xattr_operation_intent_t(XATTR_OPERATION_INTENT_SYNC)), 0,
                          "the system rule alone would count \(unlisted) as synced")

        XCTAssertFalse(Item.fileProviderSyncs(unlisted))
        XCTAssertTrue(Item.fileProviderSyncs("com.apple.metadata:kMDItemWhereFroms"))
        XCTAssertTrue(Item.fileProviderSyncs("com.apple.metadata:kMDItemFinderComment"))
        XCTAssertTrue(Item.fileProviderSyncs("org.liqui.x#S"))

        let merged = Item.mergedXattrs(current: [unlisted: Data("u".utf8)],
                                       extendedAttributes: ["org.liqui.x#S": Data("s".utf8)],
                                       tagData: nil, fields: .extendedAttributes)
        XCTAssertEqual(merged, [unlisted: Data("u".utf8), "org.liqui.x#S": Data("s".utf8)],
                       "a modify can't remove a name fileproviderd never sends")

        let item = Item(ffi(xattrs: [unlisted: Data("u".utf8), "com.apple.metadata:kMDItemWhereFroms": Data("w".utf8)]))
        XCTAssertEqual(item.extendedAttributes, ["com.apple.metadata:kMDItemWhereFroms": Data("w".utf8)])
    }

    func testMergeTagData() {
        let set = Item.mergedXattrs(current: ["org.liqui.private": Data("p".utf8)], extendedAttributes: nil,
                                    tagData: tags, fields: .tagData)
        XCTAssertEqual(set, ["org.liqui.private": Data("p".utf8), Item.userTagsXattr: tags])

        let cleared = Item.mergedXattrs(current: [Item.userTagsXattr: tags], extendedAttributes: nil,
                                        tagData: nil, fields: .tagData)
        XCTAssertEqual(cleared, [:], "removing every tag clears the tag xattr")

        XCTAssertNil(Item.mergedXattrs(current: [:], extendedAttributes: nil, tagData: nil, fields: .contents),
                     "no metadata field changed: nothing to store")
    }

    func testMetadataVersionCoversModeAndXattrs() {
        let base = Item(ffi(mode: 0o644, xattrs: [Item.userTagsXattr: tags])).itemVersion.metadataVersion

        XCTAssertNotEqual(Item(ffi(mode: 0o755, xattrs: [Item.userTagsXattr: tags])).itemVersion.metadataVersion, base)
        XCTAssertNotEqual(Item(ffi(mode: 0o644, xattrs: [Item.userTagsXattr: Data("x".utf8)])).itemVersion.metadataVersion, base)
        XCTAssertEqual(Item(ffi(mode: 0o644, xattrs: [Item.userTagsXattr: tags])).itemVersion.metadataVersion, base)
        XCTAssertLessThanOrEqual(base.count, 128 - 64, "the digest must leave room for the name in the 128-byte limit")
    }

    // MARK: Finder tag encodings (prompts/159)

    /// Decodes the tag xattr: Finder's binary plist array of "name\ncolor".
    private func tagStrings(_ data: Data?, file: StaticString = #filePath, line: UInt = #line) -> [String]? {
        guard let data else {
            XCTFail("no tag xattr", file: file, line: line)
            return nil
        }
        let plist = try? PropertyListSerialization.propertyList(from: data, format: nil)
        XCTAssertNotNil(plist as? [String], "not a plist array of strings: \(data.prefix(40).base64EncodedString())",
                        file: file, line: line)
        return plist as? [String]
    }

    /// modifyItem tagData as fileproviderd sends it (guest macOS 27.2, fp120
    /// tagged.txt) is stored as the xattr Finder writes, not verbatim.
    func testArchivedTagDataStoredAsFinderXattr() {
        let merged = Item.mergedXattrs(current: [:], extendedAttributes: nil,
                                       tagData: TagFixtures.archivedRed, fields: .tagData)
        XCTAssertEqual(tagStrings(merged?[Item.userTagsXattr]), ["Red\n6"])

        let several = Item.mergedXattrs(current: [:], extendedAttributes: nil,
                                        tagData: TagFixtures.archive([("Foo", 0), ("Red", 6), ("Bar Baz", 0)]),
                                        fields: .tagData)
        XCTAssertEqual(tagStrings(several?[Item.userTagsXattr]), ["Foo\n0", "Red\n6", "Bar Baz\n0"])

        let none = Item.mergedXattrs(current: [Item.userTagsXattr: TagFixtures.finderRed], extendedAttributes: nil,
                                     tagData: TagFixtures.archive([]), fields: .tagData)
        XCTAssertEqual(none, [:], "an archive with no tags clears the tag xattr")
    }

    /// tagData already in the xattr encoding (the header's documented input)
    /// is stored as is.
    func testFinderXattrTagDataStoredVerbatim() {
        let merged = Item.mergedXattrs(current: [:], extendedAttributes: nil,
                                       tagData: TagFixtures.finderRed, fields: .tagData)
        XCTAssertEqual(merged?[Item.userTagsXattr], TagFixtures.finderRed)
    }

    /// A tag written by a client outside the mount (kopia snapshot of a
    /// tagged file) reaches fileproviderd as tagData unchanged: the header
    /// documents the xattr's value as valid tagData input.
    func testStoredFinderXattrIsTagData() {
        XCTAssertEqual(Item(ffi(xattrs: [Item.userTagsXattr: TagFixtures.finderRed])).tagData, TagFixtures.finderRed)
    }

    /// Tags stored before 159 hold the archive. They read back as the xattr
    /// encoding, and the next metadata change stores them that way.
    func testLegacyArchivedTagReadAndMigrated() {
        XCTAssertEqual(tagStrings(Item(ffi(xattrs: [Item.userTagsXattr: TagFixtures.archivedRed])).tagData), ["Red\n6"])

        let merged = Item.mergedXattrs(current: [Item.userTagsXattr: TagFixtures.archivedRed],
                                       extendedAttributes: ["org.liqui.x#S": Data("s".utf8)],
                                       tagData: nil, fields: .extendedAttributes)
        XCTAssertEqual(tagStrings(merged?[Item.userTagsXattr]), ["Red\n6"])
    }

    func testFileSystemFlagsFromMode() {
        XCTAssertEqual(Item(ffi(mode: 0o644)).fileSystemFlags, [.userReadable, .userWritable])
        XCTAssertEqual(Item(ffi(mode: 0o755)).fileSystemFlags, [.userReadable, .userWritable, .userExecutable])
        XCTAssertEqual(Item(ffi(mode: 0o444)).fileSystemFlags, [.userReadable])
        XCTAssertEqual(Item(ffi(mode: 0o200)).fileSystemFlags, [.userWritable], "prompts/170: no r bit, not readable")
        XCTAssertEqual(Item(ffi(mode: 0o100)).fileSystemFlags, [.userExecutable])
        XCTAssertEqual(Item(ffi(mode: nil)).fileSystemFlags, [.userReadable, .userWritable], "unknown mode keeps the old rw-")
        XCTAssertEqual(Item(ffi(type: "d", mode: 0o555)).fileSystemFlags, [.userReadable, .userWritable, .userExecutable],
                       "directories stay rwx so fileproviderd can manage their children")
    }

    func testUserModeFromFlags() {
        XCTAssertEqual(Item.userMode([.userReadable, .userWritable]), 0o600)
        XCTAssertEqual(Item.userMode([.userReadable, .userWritable, .userExecutable, .hidden]), 0o700)
        XCTAssertEqual(Item.userMode(Item(ffi(mode: 0o755)).fileSystemFlags), 0o700)
    }
}

/// Finder tag blobs (prompts/159).
enum TagFixtures {
    /// tagData exactly as fileproviderd sent it for a file tagged Red
    /// (guest macOS 27.2, fp120 tagged.txt): an NSKeyedArchiver plist of
    /// {v: 1, t: [["Red", 6]]}.
    static let archivedRed = Data(base64Encoded: "YnBsaXN0MDDUAQIDBAUGBwpYJHZlcnNpb25ZJGFyY2hpdmVyVCR0b3BYJG9iamVjdHMSAAGGoF8QD05TS2V5ZWRBcmNoaXZlctEICVRyb290gAGsCwwXGBkaHiMkJSsuVSRudWxs0w0ODxATFldOUy5rZXlzWk5TLm9iamVjdHNWJGNsYXNzohESgAKAA6IUFYAEgAWAC1F2UXQQAdIODxsdoRyABoAK0g4PHyKiICGAB4AIgAlTUmVkEAbSJicoKVokY2xhc3NuYW1lWCRjbGFzc2VzV05TQXJyYXmiKCpYTlNPYmplY3TSJicsLV5OU011dGFibGVBcnJheaMsKCrSJicvMFxOU0RpY3Rpb25hcnmiLyoACAARABoAJAApADIANwBJAEwAUQBTAGAAZgBtAHUAgACHAIoAjACOAJEAkwCVAJcAmQCbAJ0AogCkAKYAqACtALAAsgC0ALYAugC8AMEAzADVAN0A4ADpAO4A/QEBAQYBEwAAAAAAAAIBAAAAAAAAADEAAAAAAAAAAAAAAAAAAAEW")!

    /// The com.apple.metadata:_kMDItemUserTags xattr Finder writes for the
    /// tag Red: a binary plist array of "name\ncolor".
    static let finderRed = try! PropertyListSerialization.data(fromPropertyList: ["Red\n6"], format: .binary, options: 0)

    /// The archive shape fileproviderd uses, for other tag sets.
    static func archive(_ tags: [(String, Int)]) -> Data {
        let t = tags.map { [$0.0 as NSString, NSNumber(value: $0.1)] as NSArray }
        let root: NSDictionary = ["v": NSNumber(value: 1), "t": t as NSArray]
        return try! NSKeyedArchiver.archivedData(withRootObject: root, requiringSecureCoding: true)
    }
}
