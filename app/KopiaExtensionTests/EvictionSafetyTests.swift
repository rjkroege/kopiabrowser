// Data-safety invariant (followup P0/P2): a file with local edits not yet in a
// kopia snapshot must be reported as NOT uploaded, so the OS excludes it from
// eviction. NSFileProviderItem.h:502 — "uploaded is used to inform whether the
// item may be evicted ... you must set the uploaded flag to false, in order for
// the item to be excluded from eviction." If Item.isUploaded ever returned true
// for a dirty item, Remove Download / OS purge would discard the only copy of
// the un-snapshotted edits. This pins the Swift half of that chain (the Go half
// is gokopiafp/session/eviction_test.go).

import FileProvider
import XCTest
@testable import KopiaExtension

final class EvictionSafetyTests: XCTestCase {
    private func ffi(id: String = "i1", type: String = "f", dirty: Bool, uploading: Bool = false) -> FFIItem {
        FFIItem(id: id, parent: "root", name: "file.txt", type: type, size: 10,
                modTime: Date(timeIntervalSince1970: 1_000_000), dirty: dirty,
                uploading: uploading, version: "v1", underGit: false, symlinkTarget: nil, packageType: nil)
    }

    // The core safety property: a dirty (un-snapshotted) file is not uploaded,
    // so the OS refuses to evict it.
    func testDirtyFileIsNotUploaded() {
        let item = Item(ffi(dirty: true))
        XCTAssertFalse(item.isUploaded,
                       "an un-snapshotted file must report isUploaded=false so the OS excludes it from eviction (data safety)")
    }

    // A clean file has been snapshotted, so it is safe to evict.
    func testCleanFileIsUploaded() {
        let item = Item(ffi(dirty: false))
        XCTAssertTrue(item.isUploaded, "a snapshotted file is uploaded and may be evicted")
    }

    // isUploading only reflects an in-flight push; it never makes a dirty item
    // look uploaded.
    func testDirtyStaysNotUploadedWhileUploading() {
        let item = Item(ffi(dirty: true, uploading: true))
        XCTAssertFalse(item.isUploaded, "still un-uploaded while the push is in flight")
        XCTAssertTrue(item.isUploading, "spinner during the active push")
    }

    // Items in a read-only domain (including a pinned-manifest "Restore
    // from…" mount, prompts/054) are never dirty, so they report as uploaded
    // and are freely evictable/re-downloadable; isUploaded depends only on
    // the dirty flag, not on any particular item ID shape.
    func testReadOnlyDomainItemIsUploaded() {
        let item = Item(ffi(id: "i-in-a-readonly-domain", dirty: false))
        XCTAssertTrue(item.isUploaded)
    }

    // Files declare .downloadLazily so they CAN be evicted once uploaded;
    // directories keep the default (nothing to purge). Without this, eviction
    // fails with NSFileProviderErrorNonEvictable (-2008).
    func testFileContentPolicyPermitsEviction() {
        XCTAssertEqual(Item(ffi(dirty: false)).contentPolicy, .downloadLazily)
        XCTAssertEqual(Item(ffi(type: "d", dirty: false)).contentPolicy, .inherited)
    }
}
