// P4 placeholder enumerator: the domain mounts with an empty root. P5
// replaces this with FFI-backed dir.enumerate.

import FileProvider

final class EmptyEnumerator: NSObject, NSFileProviderEnumerator {
    let container: NSFileProviderItemIdentifier
    let domain: NSFileProviderDomain

    init(container: NSFileProviderItemIdentifier, domain: NSFileProviderDomain) {
        self.container = container
        self.domain = domain
        super.init()
    }

    func invalidate() {}

    func enumerateItems(for observer: NSFileProviderEnumerationObserver, startingAt page: NSFileProviderPage) {
        if container == .rootContainer || container == .workingSet {
            observer.finishEnumerating(upTo: nil)
        } else {
            observer.finishEnumeratingWithError(NSFileProviderError(.noSuchItem))
        }
    }

    func enumerateChanges(for observer: NSFileProviderChangeObserver, from anchor: NSFileProviderSyncAnchor) {
        observer.finishEnumeratingChanges(upTo: anchor, moreComing: false)
    }

    func currentSyncAnchor(completionHandler: @escaping (NSFileProviderSyncAnchor?) -> Void) {
        completionHandler(NSFileProviderSyncAnchor("p4-empty".data(using: .utf8)!))
    }
}
