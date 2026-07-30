// KopiaFFI.swift remainder not already exercised by ConnectionTests.swift
// (which covers `call`/FFIError via a real repo.validate round trip): the
// custom date-decoding closure's two accepted RFC3339 forms and the
// malformed-date failure, plus the log-path/logging-enabled toggles (which
// are thin void C calls — asserting they don't crash is the whole contract).

import XCTest
@testable import KopiaExtension

final class KopiaFFITests: XCTestCase {
    private struct DatedThing: Decodable {
        let modTime: Date
    }

    func testDecoderAcceptsFractionalSecondsRFC3339() throws {
        let json = #"{"modTime":"2026-01-02T03:04:05.678Z"}"#.data(using: .utf8)!
        let thing = try KopiaFFI.decoder.decode(DatedThing.self, from: json)

        let fmt = ISO8601DateFormatter()
        fmt.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let expected = fmt.date(from: "2026-01-02T03:04:05.678Z")!

        XCTAssertEqual(thing.modTime.timeIntervalSince1970, expected.timeIntervalSince1970, accuracy: 0.001)
    }

    func testDecoderAcceptsWholeSecondsRFC3339() throws {
        let json = #"{"modTime":"2026-01-02T03:04:05Z"}"#.data(using: .utf8)!
        let thing = try KopiaFFI.decoder.decode(DatedThing.self, from: json)

        let fmt = ISO8601DateFormatter()
        fmt.formatOptions = [.withInternetDateTime]
        let expected = fmt.date(from: "2026-01-02T03:04:05Z")!

        XCTAssertEqual(thing.modTime.timeIntervalSince1970, expected.timeIntervalSince1970, accuracy: 0.001)
    }

    func testDecoderThrowsOnMalformedDate() {
        let json = #"{"modTime":"not-a-date"}"#.data(using: .utf8)!
        XCTAssertThrowsError(try KopiaFFI.decoder.decode(DatedThing.self, from: json))
    }

    func testSetLoggingEnabledFalseDoesNotCrash() {
        KopiaFFI.setLoggingEnabled(false)
    }

    func testSetLoggingEnabledTrueDoesNotCrash() {
        // Turning logging "on" from here is a no-op (the real path-setting
        // happens at the call site with a concrete path, per Extension.init);
        // this only proves the toggle itself is safe to call.
        KopiaFFI.setLoggingEnabled(true)
    }

    func testSetLogPathEmptyDoesNotCrash() {
        KopiaFFI.setLogPath("")
    }
}
