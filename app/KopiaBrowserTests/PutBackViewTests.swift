// PutBackView.swift (prompts/063, fourth proposal): everything except
// `summarize` needs a live domain/app<->extension XPC round trip (getUserVisibleURL,
// NSOpenPanel, getIdentifierForUserVisibleFile, PutBackXPC), so — mirroring
// PutBackShareViewController's own test scope before it was removed — this
// only covers the one pure, no-I/O function.

import XCTest
@testable import KopiaBrowser

final class PutBackViewTests: XCTestCase {
    func testSummarizeAllSucceeded() {
        let msg = PutBackView.summarize(succeeded: 3, failures: [], destination: "Archive")
        XCTAssertEqual(msg, "Put back 3 items into Archive.")
    }

    func testSummarizeSingularItem() {
        let msg = PutBackView.summarize(succeeded: 1, failures: [], destination: "Archive")
        XCTAssertEqual(msg, "Put back 1 item into Archive.")
    }

    func testSummarizeAllFailed() {
        let msg = PutBackView.summarize(succeeded: 0, failures: ["a.txt: not part of Source"], destination: "Archive")
        XCTAssertEqual(msg, "Failed:\n  • a.txt: not part of Source")
    }

    func testSummarizeMixed() {
        let msg = PutBackView.summarize(succeeded: 1, failures: ["b.txt: timed out"], destination: "Archive")
        XCTAssertEqual(msg, "Put back 1 item into Archive.\nFailed:\n  • b.txt: timed out")
    }

    func testSummarizeNothing() {
        let msg = PutBackView.summarize(succeeded: 0, failures: [], destination: "Archive")
        XCTAssertEqual(msg, "Nothing was put back.")
    }
}
