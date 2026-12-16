// Swift wrapper over the libkopiafp C ABI (prompts/design.md §3-Q2): typed
// request/response structs over kfp_call, a buffer-filling read over
// kfp_read, and the event callback registration. The C module is CKopiaFP
// (module.modulemap wrapping build/libkopiafp.h).

// The C module is an implementation detail of this framework; dependents
// (app, appex) must not need the module map on their own search paths.
@_implementationOnly import CKopiaFP
import Foundation
import UniformTypeIdentifiers

/// Where kfp_call / kfp_read go: the Go archive linked into this process
/// (the default; the app, the iOS-style in-process path, and the writer
/// itself) or the KopiaWriter process over Mach XPC (Provider.appex on
/// macOS when the writer is running, prompts/124).
public protocol KopiaTransport: AnyObject {
    func call(_ requestJSON: String) throws -> String
    func read(handle: UInt64, itemID: String, offset: Int64, into buffer: UnsafeMutableRawBufferPointer) throws -> Int
}

public enum KopiaFFI {
    /// nil = in-process. Where new sessions open; an open session keeps the
    /// transport it was opened with (DomainSession.transport). The Provider
    /// sets it when the KopiaWriter answers (prompts/124, 135).
    public static var transport: KopiaTransport?

    /// True when calls go to the KopiaWriter process.
    public static var usesWriter: Bool { transport != nil }

    /// One raw kfp_call in this process, bypassing `transport`. The writer
    /// serves its clients' calls with this.
    public static func callInProcess(_ requestJSON: String) -> String {
        guard let raw = requestJSON.withCString({ kfp_call(UnsafeMutablePointer(mutating: $0)) }) else {
            return #"{"error":{"code":"internal","message":"kfp_call returned NULL"}}"#
        }
        defer { kfp_free(raw) }
        return String(cString: raw)
    }

    /// One kfp_read in this process, bypassing `transport`; returns the raw
    /// FFI result (bytes read, or a negative error code).
    public static func readInProcess(handle: UInt64, itemID: String, offset: Int64,
                                     into buffer: UnsafeMutableRawBufferPointer) -> Int64 {
        itemID.withCString { id in
            kfp_read(handle, UnsafeMutablePointer(mutating: id),
                     offset, buffer.baseAddress?.assumingMemoryBound(to: UInt8.self), Int64(buffer.count))
        }
    }

    public struct FFIError: Error, LocalizedError {
        public let code: String
        public let message: String

        public var errorDescription: String? { "\(code): \(message)" }
    }

    struct Envelope<Args: Encodable>: Encodable {
        let op: String
        var requestId: String?
        var handle: UInt64?
        var args: Args?
    }

    struct ErrorBody: Decodable {
        let code: String
        let message: String
    }

    struct Response<Result: Decodable>: Decodable {
        let result: Result?
        let error: ErrorBody?
    }

    /// Empty args/result placeholder.
    public struct Nothing: Codable {
        public init() {}
    }

    static let encoder: JSONEncoder = {
        let e = JSONEncoder()
        e.dateEncodingStrategy = .iso8601
        return e
    }()

    static let decoder: JSONDecoder = {
        let d = JSONDecoder()
        d.dateDecodingStrategy = .custom { dec in
            // Go emits RFC3339 with fractional seconds; accept both forms.
            let s = try dec.singleValueContainer().decode(String.self)
            let fmt = ISO8601DateFormatter()
            fmt.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
            if let d = fmt.date(from: s) { return d }
            fmt.formatOptions = [.withInternetDateTime]
            if let d = fmt.date(from: s) { return d }
            throw DecodingError.dataCorrupted(.init(codingPath: [], debugDescription: "bad date \(s)"))
        }
        return d
    }()

    /// One kfp_call round trip with typed args and result.
    public static func call<Args: Encodable, Result: Decodable>(
        op: String, handle: UInt64? = nil, requestID: String? = nil, args: Args?
    ) throws -> Result {
        try call(op: op, handle: handle, requestID: requestID, via: transport, args: args)
    }

    /// The same, through `via` (nil: in-process) instead of the current
    /// `transport`. A session sends every call to where it was opened
    /// (DomainSession.transport), even after `transport` changes
    /// (prompts/135: the Provider moves to the writer while in-process
    /// sessions are still open).
    public static func call<Args: Encodable, Result: Decodable>(
        op: String, handle: UInt64? = nil, requestID: String? = nil, via: KopiaTransport?, args: Args?
    ) throws -> Result {
        let request = try encoder.encode(Envelope(op: op, requestId: requestID, handle: handle, args: args))
        let requestString = String(data: request, encoding: .utf8)!

        let responseString = try via?.call(requestString) ?? callInProcess(requestString)

        let response = try decoder.decode(Response<Result>.self, from: Data(responseString.utf8))

        if let err = response.error {
            if err.code == "bad-handle", let handle {
                badHandleHandler?(handle, via)
            }
            throw FFIError(code: err.code, message: err.message)
        }

        guard let result = response.result else {
            throw FFIError(code: "internal", message: "response had neither result nor error")
        }

        return result
    }

    private struct AnyResult: Decodable {}

    /// Convenience for ops with no result payload worth decoding.
    public static func callVoid<Args: Encodable>(op: String, handle: UInt64? = nil, requestID: String? = nil, args: Args?) throws {
        let _: AnyResult = try call(op: op, handle: handle, requestID: requestID, via: transport, args: args)
    }

    /// callVoid through `via` (nil: in-process); see call(op:handle:requestID:via:args:).
    public static func callVoid<Args: Encodable>(op: String, handle: UInt64? = nil, requestID: String? = nil,
                                                 via: KopiaTransport?, args: Args?) throws {
        let _: AnyResult = try call(op: op, handle: handle, requestID: requestID, via: via, args: args)
    }

    /// Ranged content read (backs fetchContents / partial fetch). Returns
    /// bytes read (0 = EOF) or throws on negative FFI codes.
    public static func read(handle: UInt64, itemID: String, offset: Int64, into buffer: UnsafeMutableRawBufferPointer) throws -> Int {
        try read(via: transport, handle: handle, itemID: itemID, offset: offset, into: buffer)
    }

    /// read through `via` (nil: in-process).
    public static func read(via: KopiaTransport?, handle: UInt64, itemID: String, offset: Int64,
                            into buffer: UnsafeMutableRawBufferPointer) throws -> Int {
        do {
            if let via {
                return try via.read(handle: handle, itemID: itemID, offset: offset, into: buffer)
            }

            let n = readInProcess(handle: handle, itemID: itemID, offset: offset, into: buffer)

            if n < 0 {
                throw FFIError(code: "read-\(n)", message: "kfp_read failed with \(n)")
            }

            return Int(n)
        } catch let e as FFIError where e.code == "read--2" {
            // kfp_read's bad handle (-2): as bad-handle in call (prompts/167).
            badHandleHandler?(handle, via)
            throw e
        }
    }

    /// Called when a call with a handle answers `bad-handle`: the session
    /// behind (handle, transport) was closed under the caller (prompts/167),
    /// so whoever caches it should drop it. May be invoked on any thread.
    public static var badHandleHandler: ((UInt64, KopiaTransport?) -> Void)?

    /// Events arriving from Go (snapshot.completed, …) as raw JSON strings.
    /// Set before the first event source is triggered; the handler may be
    /// invoked on any thread.
    public static var eventHandler: ((String) -> Void)?

    /// Redirect the Go archive's stderr (where panics and fatal tracebacks go)
    /// to a durable file in the app-group container. A sandboxed appex discards
    /// stderr, so without this a crash in Go leaves no trace. Call this once,
    /// as early as possible, before any repo open. Safe to call repeatedly.
    public static func setLogPath(_ path: String) {
        path.withCString { kfp_set_log_path(UnsafeMutablePointer(mutating: $0)) }
    }

    /// Turn durable Go-side logging (stats events + diagnostics) on or off. Go
    /// folds enable/disable into `kfp_set_log_path` itself (an empty path routes
    /// the standard logger to io.Discard); `setLogPath` above is what turns
    /// logging on, so disabling just re-points the path at "".
    public static func setLoggingEnabled(_ enabled: Bool) {
        if !enabled {
            setLogPath("")
        }
    }

    public static func installEventCallback() {
        kfp_set_event_callback { cJSON in
            guard let cJSON else { return }
            KopiaFFI.eventHandler?(String(cString: cJSON))
        }
    }

    /// The package type a directory extension declares to LaunchServices, or
    /// nil (prompts/182). A directory an app wrote on a real disk (a UTM
    /// `.utm` bundle) has no package mark in its snapshot, yet Finder shows
    /// it as a package; the Go store asks this when it registers such a
    /// directory, so it reports one package item rather than a folder whose
    /// root an evict leaves local. A dynamic type (an extension no installed
    /// app declares) is never a package.
    static func packageType(forExtension ext: String) -> String? {
        guard let t = UTType(filenameExtension: ext, conformingTo: .directory),
              !t.isDynamic, t.conforms(to: .package) else { return nil }
        return t.identifier
    }

    /// Hand `packageType(forExtension:)` to the Go archive in this process.
    /// Call once per process that opens sessions (the extension, the writer,
    /// the app), before the first repo open.
    public static func installPackageTypeLookup() {
        kfp_set_package_type_callback { cExt in
            guard let cExt,
                  let id = KopiaFFI.packageType(forExtension: String(cString: cExt)) else { return nil }
            return strdup(id)
        }
    }
}

// ----- shared payload shapes (mirror gokopiafp/session) -----

public struct FFIItem: Codable {
    public let id: String
    public let parent: String
    public let name: String
    public let type: String // "f", "d", "s"
    public let size: Int64
    public let modTime: Date
    public let dirty: Bool?
    public let uploading: Bool?
    public let version: String
    public let underGit: Bool?
    /// Link target for type == "s" (prompts/065). Required for
    /// Item.symlinkTargetPath: without it, a .symbolicLink-typed item's
    /// fetch-content is bounced by fileproviderd with
    /// NSFeatureUnsupportedError before the extension is ever called.
    public let symlinkTarget: String?
    /// UTType identifier for a type == "d" item that fileproviderd knows as
    /// a package (prompts/074): reported as the contentType, file-like.
    public var packageType: String? = nil
    /// Permission bits as kopia stores them (prompts/111); nil or 0 when
    /// unknown. Only the owner's bits reach fileproviderd (Item.fileSystemFlags).
    public var mode: UInt32? = nil
    /// Extended attributes, Finder tags included (prompts/112). Base64 in the
    /// JSON, which is JSONDecoder's default for Data.
    public var xattrs: [String: Data]? = nil
}

/// A JSON value that can be nested inside an Encodable FFI argument — used to hand
/// the Go side the repository's connection config in memory (`config`), so no
/// config file, and no credential, is written to disk (prompts/096).
public enum JSONValue: Codable, Equatable {
    case null
    case bool(Bool)
    case int(Int64)
    case double(Double)
    case string(String)
    case array([JSONValue])
    case object([String: JSONValue])

    /// Converts the Foundation object graph JSONSerialization produces.
    public init(any value: Any) {
        switch value {
        case is NSNull:
            self = .null
        case let n as NSNumber:
            if CFGetTypeID(n) == CFBooleanGetTypeID() {
                self = .bool(n.boolValue)
            } else if CFNumberIsFloatType(n) {
                self = .double(n.doubleValue)
            } else {
                self = .int(n.int64Value)
            }
        case let s as String:
            self = .string(s)
        case let a as [Any]:
            self = .array(a.map(JSONValue.init(any:)))
        case let d as [String: Any]:
            self = .object(d.mapValues(JSONValue.init(any:)))
        default:
            self = .null
        }
    }

    public init(from decoder: Decoder) throws {
        let c = try decoder.singleValueContainer()

        if c.decodeNil() { self = .null }
        else if let b = try? c.decode(Bool.self) { self = .bool(b) }
        else if let i = try? c.decode(Int64.self) { self = .int(i) }
        else if let d = try? c.decode(Double.self) { self = .double(d) }
        else if let s = try? c.decode(String.self) { self = .string(s) }
        else if let a = try? c.decode([JSONValue].self) { self = .array(a) }
        else { self = .object(try c.decode([String: JSONValue].self)) }
    }

    public func encode(to encoder: Encoder) throws {
        var c = encoder.singleValueContainer()

        switch self {
        case .null: try c.encodeNil()
        case .bool(let b): try c.encode(b)
        case .int(let i): try c.encode(i)
        case .double(let d): try c.encode(d)
        case .string(let s): try c.encode(s)
        case .array(let a): try c.encode(a)
        case .object(let o): try c.encode(o)
        }
    }
}

public struct RepoOpenArgs: Encodable {
    /// Where the repository's connection parameters come from: a kopia config
    /// file (`configPath` — tests and CLI tools) or an in-memory config
    /// (`config`: storage + caching — the app, so nothing is written to disk).
    public var configPath: String?
    public var config: JSONValue?
    public var password: String
    public var source: String
    public var stateDir: String
    public var readOnly: Bool
    /// Pins the session to one historical manifest (prompts/054's "Restore
    /// from…") instead of the source's latest snapshot; requires readOnly.
    public var manifestID: String?
    /// Scopes the domain to a subtree of source (prompts/091) instead of
    /// the whole thing — a plain relative path, no leading slash. Mirrors
    /// DomainConfig.subpath; source itself is always the unchanged, full
    /// shared-lineage identity regardless of this field.
    public var subpath: String?

    /// For the KopiaWriter transport: no connection details at all. The
    /// writer reads the repository record from the Keychain itself and fills
    /// in config and password, so the secret never crosses the XPC channel.
    public init(writerInjectedSource source: String, stateDir: String, readOnly: Bool,
                manifestID: String? = nil, subpath: String? = nil) {
        self.password = ""
        self.source = source
        self.stateDir = stateDir
        self.readOnly = readOnly
        self.manifestID = manifestID
        self.subpath = subpath
    }

    public init(config: JSONValue, password: String, source: String, stateDir: String, readOnly: Bool,
               manifestID: String? = nil, subpath: String? = nil) {
        self.config = config
        self.password = password
        self.source = source
        self.stateDir = stateDir
        self.readOnly = readOnly
        self.manifestID = manifestID
        self.subpath = subpath
    }

    public init(configPath: String, password: String, source: String, stateDir: String, readOnly: Bool,
               manifestID: String? = nil, subpath: String? = nil) {
        self.configPath = configPath
        self.password = password
        self.source = source
        self.stateDir = stateDir
        self.readOnly = readOnly
        self.manifestID = manifestID
        self.subpath = subpath
    }
}

public struct RepoOpenResult: Decodable {
    public let handle: UInt64
    public let root: FFIItem
    public let baseManifest: String
    /// fileproviderd may hold the other mode's capabilities for some items
    /// (prompts/135): the working-set feed will re-report them all.
    public let capsResync: Bool?
    /// The working-set feed owes fileproviderd changes: reloaded from the
    /// previous session's close, or held by an adopted session whose events
    /// went to a Provider that has gone (prompts/160). The opener signals
    /// the working set.
    public let pendingChanges: Bool?
    /// prompts/162: what the previous session owed fileproviderd when it
    /// died without a close. Measurement only; nothing is redelivered.
    public let feedLostAtCrash: FeedLoss?
    /// prompts/188: the slice is missing from the source's latest snapshot,
    /// and the domain's commits are blocked. KopiaWriter drops a session's
    /// events while no Provider holds it, so the opener sets the picker's
    /// flags from these. Absent (an older Go side) means unknown.
    public let subpathMissing: Bool?
    public let commitsBlocked: Bool?
    /// prompts/191: the domain's failing commits once Go gave up retrying
    /// (null otherwise); the opener sets the app's warning from it, since
    /// the events may have gone to no Provider.
    public let commitFailing: CommitFailureOut?
}

/// prompts/191: Go's commitFailure (session/commitretry.go): a failing
/// commit sequence (attempts > 0) and/or the user's stop. Times are Go's
/// RFC 3339 strings.
public struct CommitFailureOut: Decodable, Equatable {
    public let since: String
    public let attempts: Int
    public let error: String?
    public let stopped: Bool?

    public init(since: String, attempts: Int, error: String? = nil, stopped: Bool? = nil) {
        self.since = since
        self.attempts = attempts
        self.error = error
        self.stopped = stopped
    }

    /// The upload state it means for the app (Shared.UploadState.Kind's
    /// raw value), or nil.
    public var uploadState: String? {
        if stopped == true { return "stopped" }
        return attempts > 0 ? "failing" : nil
    }
}

/// Working-set changes lost at a non-graceful exit (prompts/162). fromRebase
/// of them came from a rebase (W3).
public struct FeedLoss: Codable, Equatable {
    public let updated: Int
    public let removed: Int
    public let fromRebase: Int
}

/// A working-set request from an anchor other than the newest one built
/// (prompts/162). Behind: the replies after `from` were lost (W2; W3 too
/// when the lost reply carried rebase changes). Ahead: a store reset.
public struct FeedGap: Codable, Equatable {
    public let from: String
    public let built: String
    public let ahead: Bool?
    public let updated: Int
    public let removed: Int
    public let fromRebase: Int
}

public struct RepoValidateArgs: Encodable {
    public var configPath: String?
    public var config: JSONValue?
    public var password: String
    public var source: String

    public init(config: JSONValue, password: String, source: String) {
        self.config = config
        self.password = password
        self.source = source
    }

    public init(configPath: String, password: String, source: String) {
        self.configPath = configPath
        self.password = password
        self.source = source
    }
}

/// content.ensure (prompts/018-prefetch-cache.md): materialize [offset,offset+length)
/// of a clean item's content into the prefetch cache's sparse file, growing
/// it if needed, and return the whole covering region — which can be, and
/// usually is, larger than what was asked for. With destPath, Go also clones
/// the cache file there before returning (prompts/132): the byte cap can then
/// evict the cache entry right away without racing the caller.
///
/// With alignment (fetchPartialContents, prompts/149), offset/length are
/// fileproviderd's minimal range as given: Go rounds it to the alignment,
/// clamps it to the file and trims the region it returns to the alignment,
/// so the region can be reported as the fetched range as is.
public struct ContentEnsureArgs: Encodable {
    public var itemID: String
    public var offset: Int64
    public var length: Int64
    public var alignment: Int64?
    public var destPath: String?

    public init(itemID: String, offset: Int64, length: Int64, alignment: Int64? = nil, destPath: String? = nil) {
        self.itemID = itemID
        self.offset = offset
        self.length = length
        self.alignment = alignment
        self.destPath = destPath
    }
}

public struct ContentEnsureResult: Decodable {
    public let cachePath: String
    public let regionStart: Int64
    public let regionEnd: Int64
}

/// One snapshot manifest (mirrors gokopiafp/session/ops.go's manifestOut).
/// Public and top-level (not nested in DomainSession, which isn't public) so
/// both the extension and the app — the picker's "Restore from…" source,
/// prompts/054 — can decode `snapshot.list` results.
public struct ManifestOut: Decodable, Identifiable {
    public let id: String
    public let source: String
    public let startTime: Date
    /// This manifest's root DirEntry type ("f"/"d"/"s") — lets the picker
    /// recognize a file-rooted source (prompts/061: kopia allows
    /// snapshotting a single file, which can never be mounted — 060's
    /// ReadDir finding) without attempting, and failing, a directory
    /// enumeration first.
    public let rootType: String

    public init(id: String, source: String, startTime: Date, rootType: String) {
        self.id = id
        self.source = source
        self.startTime = startTime
        self.rootType = rootType
    }

    public var isFile: Bool { rootType == "f" }
}

public struct SnapshotListResult: Decodable {
    public let manifests: [ManifestOut]
}

/// One distinct source found anywhere in the repository (mirrors
/// gokopiafp/session/ops.go's opRepoSources sourceOut) — the picker's data
/// source for discovering sources that don't have a domain yet (prompts/054).
public struct SourceOut: Decodable, Identifiable {
    public let source: String
    public let latestSnapshot: Date
    /// The latest snapshot's root DirEntry type ("f"/"d"/"s") — see
    /// ManifestOut.rootType.
    public let rootType: String
    public var id: String { source }

    public var isFile: Bool { rootType == "f" }
}

public struct RepoSourcesResult: Decodable {
    public let sources: [SourceOut]
}

public struct RepoSourcesArgs: Encodable {
    public var configPath: String?
    public var config: JSONValue?
    public var password: String

    public init(config: JSONValue, password: String) {
        self.config = config
        self.password = password
    }

    public init(configPath: String, password: String) {
        self.configPath = configPath
        self.password = password
    }
}

/// One immediate subdirectory of the browsed path (mirrors gokopiafp/session/
/// ops.go's opSourceListDir dirOut) — prompts/091's subpath picker, listing
/// one level at a time before any domain exists.
public struct SourceDirEntryOut: Decodable, Identifiable {
    public let name: String
    public var id: String { name }
}

public struct SourceListDirResult: Decodable {
    public let entries: [SourceDirEntryOut]
}

public struct SourceListDirArgs: Encodable {
    public var configPath: String?
    public var config: JSONValue?
    public var password: String
    public var source: String
    /// Slash-separated path relative to source's root, no leading slash;
    /// empty lists source's own top-level children.
    public var path: String

    public init(config: JSONValue, password: String, source: String, path: String = "") {
        self.config = config
        self.password = password
        self.source = source
        self.path = path
    }

    public init(configPath: String, password: String, source: String, path: String = "") {
        self.configPath = configPath
        self.password = password
        self.source = source
        self.path = path
    }
}

public struct RepoConnectArgs: Encodable {
    public var configPath: String
    public var password: String
    public var storageType: String
    public var storagePath: String
    public var cacheDir: String?

    public init(configPath: String, password: String, storageType: String, storagePath: String, cacheDir: String?) {
        self.configPath = configPath
        self.password = password
        self.storageType = storageType
        self.storagePath = storagePath
        self.cacheDir = cacheDir
    }
}
