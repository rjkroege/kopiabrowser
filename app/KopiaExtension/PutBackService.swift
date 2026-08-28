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

/// The XPC protocol PutBackReceiver exports and Extension.swift's PutBack
/// case calls, once it holds a connection to the sibling domain's own
/// process. Both request and reply travel as plain Strings — dirEntryJSON is
/// carried verbatim (never decoded here) from DomainSession.PutBackResolution,
/// and the reply mirrors gokopiafp/session's {item} / {error} envelope
/// shape (itemJSON XOR errorCode+errorMessage) rather than trying to make
/// Swift's Error cross an NSXPCConnection.
@objc protocol PutBackReceiving {
    func acceptPutBack(dirPath: String, dirEntryJSON: String,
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
