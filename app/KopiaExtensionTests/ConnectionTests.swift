// The app creates a connection to a backing repository by making exactly one
// FFI call — repo.validate — before it adds a domain (DomainModel
// .validateAndAddDomain). These tests exercise that same call through the same
// KopiaFFI surface the app uses, proving the Swift→Go wiring genuinely reaches
// the Go archive and connects to a real repository (rather than the connection
// silently no-op'ing). They run against the fixture repo built by
// tools/mkrepo.sh and skip when it is absent. The Go half of this contract is
// gokopiafp/session/validate_test.go.

import XCTest
@testable import KopiaExtension

final class ConnectionTests: XCTestCase {
    // Mirrors the fixture in tools/mkrepo.sh / gokopiafp/session/session_test.go.
    private let testConfig = "/tmp/kopiabrowser-testrepo/config"
    private let testPassword = "test-password"
    private let testSource = "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source"

    private func requireTestRepo() throws {
        if !FileManager.default.fileExists(atPath: "/tmp/kopiabrowser-testrepo/.complete") {
            throw XCTSkip("test repository not present; run tools/mkrepo.sh first")
        }
    }

    // The exact FFI call the app makes to create a connection reaches the Go
    // archive and succeeds against a real repository with valid credentials.
    func testValidateReachesGoAndConnects() throws {
        try requireTestRepo()
        let args = RepoValidateArgs(configPath: testConfig, password: testPassword, source: testSource)
        XCTAssertNoThrow(
            try KopiaFFI.callVoid(op: "repo.validate", args: args),
            "the app's repo.validate FFI call must connect to the backing repository")
    }

    // A wrong password comes back as a typed FFIError carrying the Go-side
    // classification, so the app can present an actionable message.
    func testValidateBadPasswordThrowsTypedError() throws {
        try requireTestRepo()
        let args = RepoValidateArgs(configPath: testConfig, password: "wrong-password", source: testSource)
        XCTAssertThrowsError(try KopiaFFI.callVoid(op: "repo.validate", args: args)) { error in
            guard let ffi = error as? KopiaFFI.FFIError else {
                return XCTFail("expected KopiaFFI.FFIError, got \(error)")
            }
            XCTAssertEqual(ffi.code, "bad-password", "Go must classify a wrong password")
        }
    }

    // A source with no snapshot fails — the app's exact failure mode when the
    // snapshot source identity differs from the machine that wrote the repo
    // (the "token and path were both good but connect still failed" case). The
    // Go-side app-stderr.log additionally enumerates the sources that DO exist.
    func testValidateUnknownSourceThrows() throws {
        try requireTestRepo()
        let args = RepoValidateArgs(configPath: testConfig, password: testPassword,
                                    source: "nobody@nowhere:/does/not/exist")
        XCTAssertThrowsError(
            try KopiaFFI.callVoid(op: "repo.validate", args: args),
            "a source with no snapshot must fail rather than create a broken domain")
    }
}
