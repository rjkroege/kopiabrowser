// Extension.mapError is a pure static function translating KopiaFFI.FFIError
// codes into NSFileProviderError (prompts/design.md §7/§8 error paths). No domain or
// session needed — this is the same "pure Swift logic" tier as ItemMappingTests.

import FileProvider
import XCTest
@testable import KopiaExtension

final class ExtensionErrorMappingTests: XCTestCase {
    private func code(_ error: Error) -> Int { (error as NSError).code }
    private func domain(_ error: Error) -> String { (error as NSError).domain }

    func testNotFoundMapsToNoSuchItem() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "not-found", message: "x"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.noSuchItem.rawValue)
    }

    // prompts/167: the session was closed under the request. Transient,
    // never .notAuthenticated (a sign-in nothing resolves).
    func testBadHandleMapsToServerUnreachable() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "bad-handle", message: "x"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.serverUnreachable.rawValue)
    }

    func testBadPasswordMapsToNotAuthenticated() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "bad-password", message: "x"))
        XCTAssertEqual(code(mapped), NSFileProviderError.notAuthenticated.rawValue)
    }

    func testRepoNotFoundMapsToNotAuthenticated() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "repo-not-found", message: "x"))
        XCTAssertEqual(code(mapped), NSFileProviderError.notAuthenticated.rawValue)
    }

    // prompts/135: a write refused by a r/o mount. Never .noSuchItem (on
    // modifyItem fileproviderd deletes and re-creates the item, so it
    // retried forever): .cannotSynchronize stops the retries and shows the
    // message; a delete is .deletionRejected, which puts the item back.
    func testReadOnlyMapsToCannotSynchronize() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "read-only", message: "x"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.cannotSynchronize.rawValue)
        XCTAssertEqual((mapped as NSError).localizedDescription, Extension.readOnlyMessage)
    }

    func testReadOnlyDeleteMapsToDeletionRejected() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "read-only", message: "x"), deleting: true)
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.deletionRejected.rawValue)
    }

    func testDeletingOnlyChangesReadOnly() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "not-empty", message: "x"), deleting: true)
        XCTAssertEqual(code(mapped), NSFileProviderError.directoryNotEmpty.rawValue)
    }

    func testRepoUnreachableMapsToServerUnreachable() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "repo-unreachable", message: "x"))
        XCTAssertEqual(code(mapped), NSFileProviderError.serverUnreachable.rawValue)
    }

    func testNotEmptyMapsToDirectoryNotEmpty() {
        // The "pi-game-boy" incident (2026-08-11): this used to fall into the
        // op-failed default (.serverUnreachable), which told fileproviderd the
        // rejection was transient and drove an endless backoff retry loop
        // instead of a clean, permanent failure.
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "not-empty", message: "x"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.directoryNotEmpty.rawValue)
    }

    func testAlreadyExistsMapsToFilenameCollision() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "already-exists", message: "x"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.filenameCollision.rawValue)
    }

    // prompts/153: a move that would make a cycle, or put the item under a
    // file or a deleted directory, never succeeds: .cannotSynchronize, never
    // the retried .serverUnreachable. Deleting the root: .deletionRejected.
    func testRefusedMapsToCannotSynchronize() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "refused", message: "renaming: invalid move"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.cannotSynchronize.rawValue)
    }

    func testRefusedDeleteMapsToDeletionRejected() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "refused", message: "x"), deleting: true)
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.deletionRejected.rawValue)
        XCTAssertTrue(Extension.isDeletionRefusal(KopiaFFI.FFIError(code: "refused", message: "x")))
    }

    func testUnknownCodeFallsBackToServerUnreachableAndPreservesMessage() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "op-failed", message: "something broke"))
        XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain)
        XCTAssertEqual(code(mapped), NSFileProviderError.serverUnreachable.rawValue)
        XCTAssertEqual((mapped as NSError).localizedDescription, "op-failed: something broke")
    }

    func testNonFFIErrorPassesThroughUnchanged() {
        struct OtherError: Error, Equatable {}
        let original = OtherError()
        let mapped = Extension.mapError(original)
        XCTAssertEqual(mapped as? OtherError, original)
    }

    // prompts/116: evictItem reports a file with several hard links as
    // NSPOSIXErrorDomain EMLINK, directly for a file, or as an underlying
    // error of nonEvictableChildren for a directory.
    func testHardLinkEvictionErrorDirect() {
        let error = NSError(domain: NSPOSIXErrorDomain, code: Int(EMLINK))
        XCTAssertTrue(Extension.isHardLinkEvictionError(error))
    }

    func testHardLinkEvictionErrorUnderlying() {
        let emlink = NSError(domain: NSPOSIXErrorDomain, code: Int(EMLINK))
        let error = NSError(domain: NSFileProviderErrorDomain,
                            code: NSFileProviderError.nonEvictableChildren.rawValue,
                            userInfo: [NSMultipleUnderlyingErrorsKey: [emlink]])
        XCTAssertTrue(Extension.isHardLinkEvictionError(error))
    }

    func testHardLinkEvictionMessage() {
        XCTAssertEqual(Extension.hardLinkEvictionMessage(count: 2, evicted: 3, folderSelected: true),
                       "Can’t evict this folder because multi-linked files would be lost. Kept 2 on disk; evicted 3.")
        XCTAssertEqual(Extension.hardLinkEvictionMessage(count: 1, evicted: 0, folderSelected: true),
                       "Can’t evict this folder because multi-linked files would be lost. Kept 1 on disk.")
        XCTAssertEqual(Extension.hardLinkEvictionMessage(count: 1, evicted: 0, folderSelected: false),
                       "Can’t evict this file because multi-linked files would be lost.")
    }

    func testHardLinkEvictionErrorIsAKindTheFrameworkAccepts() {
        let error = Extension.hardLinkEvictionError("the text")
        XCTAssertEqual(error.domain, NSFileProviderErrorDomain)
        XCTAssertEqual(error.code, NSFileProviderError.nonEvictableChildren.rawValue)
        XCTAssertEqual(error.localizedDescription, "the text")
    }

    func testOtherEvictionErrorsAreNotHardLink() {
        XCTAssertFalse(Extension.isHardLinkEvictionError(NSError(domain: NSPOSIXErrorDomain, code: Int(EBUSY))))
        XCTAssertFalse(Extension.isHardLinkEvictionError(NSFileProviderError(.unsyncedEdits)))
        XCTAssertFalse(Extension.isHardLinkEvictionError(NSError(domain: NSFileProviderErrorDomain, code: Int(EMLINK))))
    }

    // prompts/075: backing content gone is permanent, never the retryable
    // .serverUnreachable default.
    func testBackingGoneMapsToCannotSynchronize() {
        for c in ["backing-gone", "read--6"] {
            let mapped = Extension.mapError(KopiaFFI.FFIError(code: c, message: "x"))
            XCTAssertEqual(domain(mapped), NSFileProviderErrorDomain, c)
            XCTAssertEqual(code(mapped), NSFileProviderError.cannotSynchronize.rawValue, c)
        }
    }

    func testPlainReadIOErrorStaysRetryable() {
        let mapped = Extension.mapError(KopiaFFI.FFIError(code: "read--5", message: "x"))
        XCTAssertEqual(code(mapped), NSFileProviderError.serverUnreachable.rawValue)
    }
}
