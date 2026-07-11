// Minimal item model for the P4 skeleton. P5 replaces this with the
// FFIItem → NSFileProviderItem mapping (DirEntry-backed metadata, ObjectID
// content versions).

import FileProvider
import UniformTypeIdentifiers

final class RootItem: NSObject, NSFileProviderItemProtocol {
    let domain: NSFileProviderDomain

    init(domain: NSFileProviderDomain) {
        self.domain = domain
        super.init()
    }

    var itemIdentifier: NSFileProviderItemIdentifier { .rootContainer }
    var parentItemIdentifier: NSFileProviderItemIdentifier { .rootContainer }
    var filename: String { domain.displayName }
    var contentType: UTType { .folder }

    var itemVersion: NSFileProviderItemVersion {
        NSFileProviderItemVersion(contentVersion: Data("p4".utf8), metadataVersion: Data("p4".utf8))
    }

    var capabilities: NSFileProviderItemCapabilities {
        [.allowsReading, .allowsContentEnumerating]
    }
}
