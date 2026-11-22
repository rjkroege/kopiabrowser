// Item.swift is pure FFIItem -> NSFileProviderItemProtocol mapping (prompts/design.md
// §6): no FFI call, no fixture repo needed. These tests construct FFIItem
// values by hand, the same shape as EvictionSafetyTests.swift, and cover the
// mapping surface that file doesn't: contentType, documentSize,
// parentItemIdentifier, itemVersion, and the full capabilities matrix.

import FileProvider
import UniformTypeIdentifiers
import XCTest
@testable import KopiaExtension

final class ItemMappingTests: XCTestCase {
    private func ffi(id: String = "i1", parent: String = "root", name: String = "file.txt",
                     type: String = "f", size: Int64 = 10,
                     modTime: Date = Date(timeIntervalSince1970: 1_000_000),
                     dirty: Bool? = nil, uploading: Bool? = nil, version: String = "v1",
                     underGit: Bool? = nil, symlinkTarget: String? = nil,
                     packageType: String? = nil) -> FFIItem {
        FFIItem(id: id, parent: parent, name: name, type: type, size: size, modTime: modTime,
                dirty: dirty, uploading: uploading, version: version, underGit: underGit,
                symlinkTarget: symlinkTarget, packageType: packageType)
    }

    // MARK: packages (prompts/074)

    func testPackageReportsItsOwnTypeNotFolder() {
        let item = Item(ffi(name: "MainMenu.nib", type: "d", packageType: "com.apple.interfacebuilder.document"))
        XCTAssertTrue(item.contentType.conforms(to: .package),
                      "a package answered as .folder is an itemKindMismatch in fileproviderd")
        XCTAssertFalse(item.contentType.conforms(to: .folder))
        // Container capabilities alias file ones bit for bit
        // (.allowsContentEnumerating == .allowsReading, .allowsAddingSubItems
        // == .allowsWriting), so compare the whole set with a file's.
        XCTAssertEqual(item.capabilities, Item(ffi(type: "f")).capabilities,
                       "a package is one document to fileproviderd, with file capabilities")
    }

    func testPackageIsEvictableLikeAFile() {
        // .inherited makes an item non-evictable (-2008): Remove Download on a
        // .nib was marked but never removed it, live 2026-10-15.
        let item = Item(ffi(name: "MainMenu.nib", type: "d", packageType: "com.apple.interfacebuilder.document"))
        XCTAssertEqual(item.contentPolicy, .downloadLazily)
    }

    func testPlainDirectoryStaysFolder() {
        XCTAssertEqual(Item(ffi(name: "Blot.xcodeproj", type: "d")).contentType, .folder)
    }

    // MARK: contentType

    func testContentTypeDirectory() {
        XCTAssertEqual(Item(ffi(type: "d")).contentType, .folder)
    }

    func testContentTypeSymlink() {
        XCTAssertEqual(Item(ffi(type: "s")).contentType, .symbolicLink)
    }

    func testContentTypeKnownExtension() {
        let item = Item(ffi(name: "photo.jpg", type: "f"))
        XCTAssertTrue(item.contentType.conforms(to: .jpeg), "a .jpg name must map to a jpeg UTType, not the generic fallback")
    }

    func testContentTypeNoExtensionFallsBackToData() {
        let item = Item(ffi(name: "README", type: "f"))
        XCTAssertEqual(item.contentType, .data, "a name with no extension has nothing to derive a UTType from")
    }

    // MARK: documentSize

    func testDocumentSizeForFile() {
        XCTAssertEqual(Item(ffi(type: "f", size: 42)).documentSize, 42)
    }

    func testDocumentSizeNilForDirectory() {
        XCTAssertNil(Item(ffi(type: "d", size: 42)).documentSize,
                    "directories carry no document size")
    }

    // MARK: parentItemIdentifier

    func testParentItemIdentifierForRoot() {
        XCTAssertEqual(Item(ffi(id: "root")).parentItemIdentifier, .rootContainer)
    }

    func testParentItemIdentifierForNonRoot() {
        let item = Item(ffi(id: "child1", parent: "parent1"))
        XCTAssertEqual(item.parentItemIdentifier, DomainSession.fpID("parent1"))
    }

    // MARK: itemVersion

    func testItemVersionChangesWithVersion() {
        let v1 = Item(ffi(version: "v1")).itemVersion
        let v2 = Item(ffi(version: "v2")).itemVersion
        XCTAssertNotEqual(v1.contentVersion, v2.contentVersion,
                          "contentVersion must ride the kopia ObjectID (ffi.version) so FileProvider detects content changes")
    }

    func testItemVersionMetadataChangesWithNameSizeOrModTime() {
        let base = ffi(name: "a.txt", size: 1, modTime: Date(timeIntervalSince1970: 1))
        let renamed = ffi(name: "b.txt", size: 1, modTime: Date(timeIntervalSince1970: 1))
        let resized = ffi(name: "a.txt", size: 2, modTime: Date(timeIntervalSince1970: 1))
        let retimed = ffi(name: "a.txt", size: 1, modTime: Date(timeIntervalSince1970: 2))

        let baseVersion = Item(base).itemVersion.metadataVersion
        XCTAssertNotEqual(baseVersion, Item(renamed).itemVersion.metadataVersion)
        XCTAssertNotEqual(baseVersion, Item(resized).itemVersion.metadataVersion)
        XCTAssertNotEqual(baseVersion, Item(retimed).itemVersion.metadataVersion)
    }

    // MARK: capabilities matrix (readOnlyDomain x file/dir)

    func testCapabilitiesReadOnlyDomainDirectory() {
        let item = Item(ffi(id: "live1", type: "d"), readOnlyDomain: true)
        XCTAssertEqual(item.capabilities, [.allowsReading, .allowsContentEnumerating])
    }

    func testCapabilitiesReadOnlyDomainFile() {
        let item = Item(ffi(id: "live1", type: "f"), readOnlyDomain: true)
        XCTAssertEqual(item.capabilities, [.allowsReading])
    }

    func testCapabilitiesMutableDirectory() {
        let item = Item(ffi(id: "live1", type: "d"), readOnlyDomain: false)
        XCTAssertEqual(item.capabilities,
                       [.allowsReading, .allowsContentEnumerating, .allowsAddingSubItems,
                        .allowsRenaming, .allowsReparenting, .allowsDeleting, .allowsTrashing])
    }

    func testCapabilitiesMutableFile() {
        let item = Item(ffi(id: "live1", type: "f"), readOnlyDomain: false)
        XCTAssertEqual(item.capabilities,
                       [.allowsReading, .allowsWriting, .allowsRenaming,
                        .allowsReparenting, .allowsDeleting, .allowsTrashing])
    }
}
