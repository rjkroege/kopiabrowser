// Cross-domain Put Back's process boundary (prompts/064 direction 7): the
// pinned (read-only) domain's Extension.performAction resolves an item in
// its own process, then needs the sibling read-write domain's OWN process to
// perform the actual graft (Manager.readWriteSibling, a process-local map,
// can never see another domain's process — prompts/064's live evidence).
//
// This file is the sibling side of that hop: it exposes an
// NSFileProviderServicing service (org.liqui.kopiabrowser.service.putback)
// that Extension.swift's PutBack case reaches via
// `NSFileProviderManager(for: siblingDomain).getService(named:for:)` —
// the same NSFileProviderManager(for:) call this codebase already makes
// cross-domain, live, for signalEnumerator (Extension.swift). Concern 1 of
// prompts/064 direction 7: whether getService/supportedServiceSources
// actually work extension-to-extension (Apple's docs only describe
// app-to-extension) is NOT yet confirmed by a live spike — this
// implementation is written to the documented API surface
// (FileProvider.framework's NSFileProviderService.h /
// NSFileProviderReplicatedExtension.h, read directly from the iOS SDK
// headers since macOS ships none) but needs that live verification before
// it can be trusted.

import FileProvider
import Foundation

/// The XPC protocol PutBackReceiver exports. Both request and reply travel
/// as plain Strings — dirEntryJSON is carried verbatim (never decoded here)
/// from DomainSession.PutBackResolution, and each reply mirrors
/// gokopiafp/session's {item} / {error} envelope shape (success values XOR
/// errorCode+errorMessage) rather than trying to make Swift's Error cross an
/// NSXPCConnection.
///
/// `public`, unlike every other type in this file: prompts/063 (put-back to
/// an explicitly chosen, not source-matched, destination domain) needs to
/// call this protocol's methods from a *third* process — a separate
/// FileProviderUI extension target (`app/PutBackUI/`) that only links this
/// framework, not `Extension.swift` — so the protocol type itself must be
/// visible across the module boundary. The methods that create/consume
/// PutBackReceiver instances stay internal; only the wire protocol is public.
@objc public protocol PutBackReceiving {
    /// Runs on the *pinned* (source) domain's own process: resolves an item
    /// there to the relative path and DirEntry a destination domain would
    /// need to graft it, without touching any other domain
    /// (DomainSession.putBackResolve). Reply is (dirPath, dirEntryJSON) XOR
    /// (errorCode, errorMessage).
    func resolvePutBack(itemIdentifier: String,
                        reply: @escaping (String?, String?, String?, String?) -> Void)

    /// Runs on the *destination* domain's own process: grafts an
    /// already-resolved item into this session's own mutable top
    /// (DomainSession.putBackAccept). Reply is (itemJSON) XOR
    /// (errorCode, errorMessage).
    func acceptPutBack(dirPath: String, dirEntryJSON: String,
                       reply: @escaping (String?, String?, String?) -> Void)

    /// prompts/151: the "Audit Subtree" custom action, reached from the
    /// app's `--audit-subtree <path>` scripting hook (a shell can't invoke a
    /// Finder action). Reply is (report path) XOR (errorCode, errorMessage).
    func auditSubtree(itemIdentifier: String,
                      reply: @escaping (String?, String?, String?) -> Void)

    /// prompts/151: "Snapshot Now", from the app's `--snapshot-now <path>`
    /// hook. Reply is (manifest ID) XOR (errorCode, errorMessage).
    func snapshotNow(reply: @escaping (String?, String?, String?) -> Void)

    /// prompts/191: the app's "Stop trying for now?". Reply is (the number
    /// of unsaved items) XOR (errorCode, errorMessage).
    func stopUploads(reply: @escaping (String?, String?, String?) -> Void)

    /// prompts/179: the "Evict" (EvictHierarchy) custom action, from the
    /// app's `--evict-hierarchy <path>` hook. Reply is ("done") XOR
    /// (errorCode, errorMessage).
    func evictHierarchy(itemIdentifier: String,
                        reply: @escaping (String?, String?, String?) -> Void)
}

/// Exported over the XPC connection PutBackServiceSource's listener accepts;
/// runs entirely in the sibling (read-write) domain's own process, against
/// its own already-open session — never anyone else's.
final class PutBackReceiver: NSObject, PutBackReceiving {
    private weak var ext: Extension?

    init(ext: Extension?) {
        self.ext = ext
    }

    func resolvePutBack(itemIdentifier: String,
                        reply: @escaping (String?, String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, nil, "internal", "pinned extension instance deallocated")
            return
        }

        extLog.info("XPC resolvePutBack item=\(itemIdentifier, privacy: .public)")

        do {
            let session = try ext.session()
            let id = DomainSession.storeID(NSFileProviderItemIdentifier(rawValue: itemIdentifier))
            let resolved = try session.putBackResolve(id)
            reply(resolved.dirPath, resolved.dirEntry, nil, nil)
        } catch let ffi as KopiaFFI.FFIError {
            reply(nil, nil, ffi.code, ffi.message)
        } catch {
            reply(nil, nil, "internal", error.localizedDescription)
        }
    }

    func acceptPutBack(dirPath: String, dirEntryJSON: String,
                       reply: @escaping (String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, "internal", "sibling extension instance deallocated")
            return
        }

        extLog.info("XPC acceptPutBack dirPath=\(dirPath, privacy: .public)")

        do {
            let session = try ext.session()
            let item = try session.putBackAccept(dirPath: dirPath, dirEntry: dirEntryJSON)

            // Announce the graft here, in the destination's own process —
            // simpler than the pinned side reaching back across the same XPC
            // hop a second time just to ask for a signal.
            NSFileProviderManager(for: ext.domain)?.signalEnumerator(for: .workingSet) { _ in }

            let itemJSON = try KopiaFFI.encoder.encode(item)
            reply(String(data: itemJSON, encoding: .utf8), nil, nil)
        } catch let ffi as KopiaFFI.FFIError {
            reply(nil, ffi.code, ffi.message)
        } catch {
            reply(nil, "internal", error.localizedDescription)
        }
    }

    func auditSubtree(itemIdentifier: String, reply: @escaping (String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, "internal", "extension instance deallocated")
            return
        }

        extLog.info("XPC auditSubtree item=\(itemIdentifier, privacy: .public)")

        // Off the XPC queue: the audit waits on fileproviderd's enumerators.
        DispatchQueue.global(qos: .utility).async {
            do {
                let url = try ext.auditSubtree(NSFileProviderItemIdentifier(rawValue: itemIdentifier))
                reply(url.path, nil, nil)
            } catch let ffi as KopiaFFI.FFIError {
                reply(nil, ffi.code, ffi.message)
            } catch {
                reply(nil, "internal", error.localizedDescription)
            }
        }
    }

    func evictHierarchy(itemIdentifier: String, reply: @escaping (String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, "internal", "extension instance deallocated")
            return
        }

        extLog.info("XPC evictHierarchy item=\(itemIdentifier, privacy: .public)")

        var summary = ""
        ext.evictHierarchy([NSFileProviderItemIdentifier(rawValue: itemIdentifier)], progress: Progress(totalUnitCount: 1),
                           report: { summary = $0 }) { error in
            if let error {
                let e = error as NSError
                reply(nil, "\(e.domain) \(e.code)", e.localizedDescription)
            } else {
                reply(summary, nil, nil)
            }
        }
    }

    func snapshotNow(reply: @escaping (String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, "internal", "extension instance deallocated")
            return
        }

        extLog.info("XPC snapshotNow")

        DispatchQueue.global(qos: .utility).async {
            do {
                let id = try ext.session().snapshotNow()
                NSFileProviderManager(for: ext.domain)?.signalEnumerator(for: .workingSet) { _ in }
                reply(id, nil, nil)
            } catch let ffi as KopiaFFI.FFIError {
                reply(nil, ffi.code, ffi.message)
            } catch {
                reply(nil, "internal", error.localizedDescription)
            }
        }
    }

    func stopUploads(reply: @escaping (String?, String?, String?) -> Void) {
        guard let ext else {
            reply(nil, "internal", "extension instance deallocated")
            return
        }

        extLog.info("XPC stopUploads")

        DispatchQueue.global(qos: .utility).async {
            do {
                let dirty = try ext.session().stopUploads()
                reply(String(dirty), nil, nil)
            } catch let ffi as KopiaFFI.FFIError {
                reply(nil, ffi.code, ffi.message)
            } catch {
                reply(nil, "internal", error.localizedDescription)
            }
        }
    }
}

/// Accepts incoming XPC connections for the put-back service and exports a
/// fresh PutBackReceiver on each one (NSXPCListenerDelegate). Retained by
/// the NSXPCListener it's assigned to, which is itself retained by
/// PutBackServiceSource — see that type for why both live for the
/// listener's lifetime, not just this call's.
private final class PutBackListenerDelegate: NSObject, NSXPCListenerDelegate {
    private weak var ext: Extension?

    init(ext: Extension?) {
        self.ext = ext
    }

    func listener(_ listener: NSXPCListener, shouldAcceptNewConnection newConnection: NSXPCConnection) -> Bool {
        newConnection.exportedInterface = NSXPCInterface(with: PutBackReceiving.self)
        newConnection.exportedObject = PutBackReceiver(ext: ext)
        newConnection.resume()
        return true
    }
}

/// The service source Extension.swift's supportedServiceSources(for:) hands
/// back — one instance per Extension, created once and retained for the
/// extension's lifetime (PutBackReceiver needs `ext` to still be alive when
/// a request eventually arrives, which could be well after
/// makeListenerEndpoint() returns).
final class PutBackServiceSource: NSObject, NSFileProviderServiceSource {
    let serviceName = NSFileProviderServiceName(rawValue: Shared.putBackServiceName)

    private weak var ext: Extension?
    private let lock = NSLock()
    // NSXPCListener.delegate is weak, and the listener itself must outlive
    // any connection made through its endpoint — both retained here for as
    // long as this service source (i.e. the owning Extension) lives. Never
    // pruned: put-back is low-frequency enough that leaking one
    // listener+delegate pair per invocation for the life of the extension
    // process is an acceptable trade against the complexity of tracking
    // per-connection invalidation just to reclaim it early.
    private var retained: [(NSXPCListener, PutBackListenerDelegate)] = []

    init(ext: Extension) {
        self.ext = ext
    }

    func makeListenerEndpoint() throws -> NSXPCListenerEndpoint {
        let listener = NSXPCListener.anonymous()
        let delegate = PutBackListenerDelegate(ext: ext)
        listener.delegate = delegate
        listener.resume()

        lock.lock()
        retained.append((listener, delegate))
        lock.unlock()

        return listener.endpoint
    }
}

/// Shared client-side half of the `PutBackReceiving` XPC dance: reaches a
/// domain's own process via `NSFileProviderManager(for:).getService(named:for:)`
/// and blocks synchronously (bounded by `timeout`) until the reply arrives.
/// `public` so it can be called from any process that has this framework
/// linked — `Extension.swift` (the pinned domain's own process, same-source
/// `PutBack`) and, per prompts/063, `app/PutBackUI`'s
/// `FPUIActionExtensionViewController` (a third process presenting the
/// destination-domain picker). Sharing this one implementation is what keeps
/// 063's explicit-destination path from duplicating 064's bug surface
/// (prompts/063 AC: "no separate/duplicated bug surface").
public enum PutBackXPC {
    public struct ResolvedItem {
        public let dirPath: String
        public let dirEntryJSON: String
    }

    private static func withReceiver<T>(
        on domain: NSFileProviderDomain, timeout: TimeInterval,
        unreachableMessage: String,
        _ body: @escaping (PutBackReceiving, @escaping (Result<T, Error>) -> Void) -> Void
    ) throws -> T {
        let sem = DispatchSemaphore(value: 0)
        var outcome: Result<T, Error> = .failure(
            NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue,
                    userInfo: [NSLocalizedDescriptionKey: unreachableMessage]))

        NSFileProviderManager(for: domain)?.getService(
            named: NSFileProviderServiceName(rawValue: Shared.putBackServiceName),
            for: .rootContainer
        ) { service, error in
            guard let service else {
                outcome = .failure(error ?? NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue))
                sem.signal()
                return
            }

            service.getFileProviderConnection { connection, connError in
                guard let connection else {
                    outcome = .failure(connError ?? NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue))
                    sem.signal()
                    return
                }

                connection.remoteObjectInterface = NSXPCInterface(with: PutBackReceiving.self)
                connection.resume()

                let proxy = connection.remoteObjectProxyWithErrorHandler { xpcError in
                    outcome = .failure(xpcError)
                    sem.signal()
                } as? PutBackReceiving

                guard let proxy else {
                    outcome = .failure(NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue))
                    sem.signal()
                    return
                }

                body(proxy) { result in
                    connection.invalidate()
                    outcome = result
                    sem.signal()
                }
            }
        }

        // Bounded, not indefinite: a destination domain fileproviderd fails
        // to route to (Concern 1, prompts/064) must surface as an error, not
        // hang the caller forever.
        if sem.wait(timeout: .now() + timeout) == .timedOut {
            throw NSError(domain: NSFileProviderErrorDomain, code: NSFileProviderError.serverUnreachable.rawValue,
                          userInfo: [NSLocalizedDescriptionKey: unreachableMessage + " (timed out)"])
        }

        return try outcome.get()
    }

    /// Carries one item identifier to `domain`'s own process and resolves it
    /// there (`DomainSession.putBackResolve`, run wherever `domain` actually
    /// lives — never assumed to be this process).
    public static func resolve(itemIdentifier: NSFileProviderItemIdentifier,
                               on domain: NSFileProviderDomain,
                               timeout: TimeInterval = 10) throws -> ResolvedItem {
        try withReceiver(on: domain, timeout: timeout,
                        unreachableMessage: "resolving from \(domain.displayName) never completed") { proxy, complete in
            proxy.resolvePutBack(itemIdentifier: itemIdentifier.rawValue) { dirPath, dirEntryJSON, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else if let dirPath, let dirEntryJSON {
                    complete(.success(ResolvedItem(dirPath: dirPath, dirEntryJSON: dirEntryJSON)))
                } else {
                    complete(.failure(KopiaFFI.FFIError(code: "internal", message: "empty resolvePutBack reply")))
                }
            }
        }
    }

    /// prompts/151: runs the Audit Subtree action in `domain`'s own process
    /// on itemIdentifier and returns the report's path.
    public static func auditSubtree(itemIdentifier: NSFileProviderItemIdentifier,
                                    on domain: NSFileProviderDomain,
                                    timeout: TimeInterval = 180) throws -> String {
        try withReceiver(on: domain, timeout: timeout,
                         unreachableMessage: "Audit Subtree on \(domain.displayName) never completed") { proxy, complete in
            proxy.auditSubtree(itemIdentifier: itemIdentifier.rawValue) { path, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else if let path {
                    complete(.success(path))
                } else {
                    complete(.failure(KopiaFFI.FFIError(code: "internal", message: "empty auditSubtree reply")))
                }
            }
        }
    }

    /// prompts/179: runs the EvictHierarchy action in `domain`'s own process
    /// on itemIdentifier.
    public static func evictHierarchy(itemIdentifier: NSFileProviderItemIdentifier,
                                      on domain: NSFileProviderDomain,
                                      timeout: TimeInterval = 600) throws -> String {
        try withReceiver(on: domain, timeout: timeout,
                         unreachableMessage: "Evict on \(domain.displayName) never completed") { proxy, complete in
            proxy.evictHierarchy(itemIdentifier: itemIdentifier.rawValue) { done, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else {
                    complete(.success(done ?? ""))
                }
            }
        }
    }

    /// prompts/151: Snapshot Now in `domain`'s own process; returns the
    /// manifest ID.
    public static func snapshotNow(on domain: NSFileProviderDomain, timeout: TimeInterval = 600) throws -> String {
        try withReceiver(on: domain, timeout: timeout,
                         unreachableMessage: "Snapshot Now on \(domain.displayName) never completed") { proxy, complete in
            proxy.snapshotNow { id, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else {
                    complete(.success(id ?? ""))
                }
            }
        }
    }

    /// prompts/191: "Stop trying for now?" in `domain`'s own process.
    public static func stopUploads(on domain: NSFileProviderDomain, timeout: TimeInterval = 30) throws {
        _ = try withReceiver(on: domain, timeout: timeout,
                             unreachableMessage: "Stop uploads on \(domain.displayName) never completed") { (proxy, complete: @escaping (Result<Void, Error>) -> Void) in
            proxy.stopUploads { _, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else {
                    complete(.success(()))
                }
            }
        }
    }

    /// Carries one resolved put-back item to `domain`'s own process and
    /// grafts it there (`DomainSession.putBackAccept`).
    public static func accept(dirPath: String, dirEntryJSON: String,
                              into domain: NSFileProviderDomain,
                              timeout: TimeInterval = 10) throws {
        _ = try withReceiver(on: domain, timeout: timeout,
                            unreachableMessage: "put-back to \(domain.displayName) never completed") { (proxy, complete: @escaping (Result<Void, Error>) -> Void) in
            proxy.acceptPutBack(dirPath: dirPath, dirEntryJSON: dirEntryJSON) { _, code, message in
                if let code {
                    complete(.failure(KopiaFFI.FFIError(code: code, message: message ?? "")))
                } else {
                    complete(.success(()))
                }
            }
        }
    }
}
