// PutBackView.swift (prompts/063, fourth proposal): everything except
// `summarize` needs a live domain/app<->extension XPC round trip (getUserVisibleURL,
// NSOpenPanel, getIdentifierForUserVisibleFile, PutBackXPC), so — mirroring
// PutBackShareViewController's own test scope before it was removed — this
// only covers the one pure, no-I/O function.

import KopiaExtension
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
    // MARK: prompts/173, slice roots

    private func cfg(_ name: String, source: String = "u@h:/a", subpath: String? = nil,
                     pinned: String? = nil) -> DomainConfig {
        DomainConfig(displayName: name, source: source, readOnly: pinned != nil,
                     pinnedManifestID: pinned, subpath: subpath)
    }

    private func path(_ dirPath: String, _ from: DomainConfig, _ into: DomainConfig) -> String? {
        try? PutBackPath.destinationDirPath(dirPath, from: from, into: into).get()
    }

    /// The live 2026-11-12 case: a pin of the whole source, put back into a slice.
    func testFromAWholeSourcePinIntoASlice() {
        let pin = cfg("a @ pin", pinned: "m1")
        let slice = cfg("lifestages", subpath: "lifestages")
        XCTAssertEqual(path("lifestages/x/y", pin, slice), "x/y")
        XCTAssertEqual(path("lifestages", pin, slice), "", "an item at the slice's top goes to its root")
    }

    func testOutsideTheSliceFails() {
        let pin = cfg("a @ pin", pinned: "m1")
        let slice = cfg("lifestages", subpath: "lifestages")
        XCTAssertNil(path("making/x", pin, slice))
        XCTAssertNil(path("", pin, slice), "the lifestages folder itself, at the source's top")
        XCTAssertNil(path("lifestagesX/y", pin, slice), "a name that only starts with the slice's")
        if case .failure(let e) = PutBackPath.destinationDirPath("making/x", from: pin, into: slice) {
            XCTAssertTrue(e.message.contains("making/x") && e.message.contains("lifestages"), e.message)
        } else {
            XCTFail("expected a failure")
        }
    }

    func testSliceToSliceAndToTheWholeSource() {
        let making = cfg("making", subpath: "making")
        let whole = cfg("a")
        XCTAssertEqual(path("x/y", making, whole), "making/x/y")
        XCTAssertEqual(path("x", cfg("deep", subpath: "/making/sub/"), making), "sub/x")
        XCTAssertEqual(path("x", whole, whole), "x", "full source both sides: unchanged")
    }

    func testDifferentSourcesKeepThePath() {
        let other = cfg("b @ pin", source: "u@h:/b", pinned: "m2")
        XCTAssertEqual(path("x/y", other, cfg("lifestages", subpath: "lifestages")), "x/y")
    }
}

