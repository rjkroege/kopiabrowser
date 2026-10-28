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

        // fileproviderd removed WhereFroms and added a #S name; tags unchanged.
        let merged = Item.mergedXattrs(current: current, extendedAttributes: ["org.liqui.x#S": Data("s".utf8)],
                                       tagData: nil, fields: .extendedAttributes)

        XCTAssertEqual(merged, [
            "org.liqui.x#S": Data("s".utf8),
            "org.liqui.private": Data("p".utf8),
            "com.apple.FinderInfo": finderInfo,
            Item.userTagsXattr: tags,
        ])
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

    func testFileSystemFlagsFromMode() {
        XCTAssertEqual(Item(ffi(mode: 0o644)).fileSystemFlags, [.userReadable, .userWritable])
        XCTAssertEqual(Item(ffi(mode: 0o755)).fileSystemFlags, [.userReadable, .userWritable, .userExecutable])
        XCTAssertEqual(Item(ffi(mode: 0o444)).fileSystemFlags, [.userReadable])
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
