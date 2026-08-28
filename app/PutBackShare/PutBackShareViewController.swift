// prompts/063 (third proposal, 2026-08-28): "Put Back To…" via a macOS
// Share Extension (com.apple.share-services) — not a FileProviderUI
// extension. Confirmed live that FileProviderUI cannot supply Finder
// context-menu UI on macOS at all (pluginkit never lists such an
// extension, no log trace of it anywhere across a reload); Share
// Extensions are the mechanism behind every real "Share ▸ …" Finder menu
// entry and are confirmed to present real UI. This is a *third* OS
// process, distinct from the app and every domain's own Provider.appex —
// it never opens a gokopiafp session itself, only reads the App-Group-
// shared DomainConfig list and reaches into the pinned and destination
// domains' own processes via the same NSFileProviderServicing/getService
// XPC mechanism prompts/064 built (KopiaExtension.PutBackXPC, shared
// verbatim). Whether getService answers a caller from a Share Extension's
// process specifically is the one thing this file cannot itself prove —
// needs a live, signed-target check (see prompts/063 Task list).
//
// Pathing: always grafts at the destination domain's ROOT
// (PutBackXPC.accept(dirPath: "", …) — Session.tipDirForPath already
// treats an empty path as the root, gokopiafp/session/putback.go:240-242,
// so this needed zero Go changes), not the source's original relative
// path — a deliberate simplification for a Finder-driven selection (see
// prompts/063's Proposal).

import AppKit
import FileProvider
import KopiaExtension
import OSLog

/// Same subsystem as KopiaExtension's own `extLog` (`Extension.swift`),
/// so the existing `log stream --predicate 'subsystem ==
/// "org.liqui.kopiabrowser"'` (runbook.md §2) picks these up too, with no
/// new predicate to remember — just filter on `category == "putbackshare"`
/// to see only this extension's lines. `.info`, not `.debug`, deliberately
/// (runbook.md §2's own rule: unified logging doesn't persist `.debug` to
/// the on-disk store, so a post-hoc `log show` after the fact would find
/// nothing — exactly the observability this file exists to provide, since
/// a Share Extension process is short-lived and easy to miss with `ps aux`
/// alone).
private let shareLog = Logger(subsystem: "org.liqui.kopiabrowser", category: "putbackshare")

/// An NSStackView used as an NSScrollView's documentView needs a flipped
/// coordinate system (origin top-left) or shorter-than-visible content
/// renders pinned to the bottom of the scroll area instead of the top.
private final class FlippedStackView: NSStackView {
    override var isFlipped: Bool { true }
}

final class PutBackShareViewController: NSViewController {
    private struct ResolvedSource {
        let domain: NSFileProviderDomain
        let itemIdentifier: NSFileProviderItemIdentifier
    }

    private var candidates: [DomainConfig] = []
    private var resolvedSources: [ResolvedSource] = []
    private var radioButtons: [NSButton] = []
    private var statusLabel: NSTextField?
    private var confirmButton: NSButton?

    override func loadView() {
        let v = NSView(frame: NSRect(x: 0, y: 0, width: 420, height: 40))
        // A plain assigned .frame otherwise has AppKit auto-synthesize a
        // matching fixed-size constraint (translatesAutoresizingMaskIntoConstraints
        // defaults true) — that fixed height was the real cause of "too much
        // space below the buttons" with short content: the view was pinned
        // to a hardcoded 280pt regardless of how little the content needed.
        // Disabling it lets the view's actual size follow its constraints
        // (below), and preferredContentSize (updatePreferredContentSize())
        // tells the extension host what that computed size actually is.
        v.translatesAutoresizingMaskIntoConstraints = false
        view = v
    }

    override func viewDidLoad() {
        super.viewDidLoad()
        shareLog.info("PutBackShare launched pid \(ProcessInfo.processInfo.processIdentifier)")
        resolveInputItems()
    }

    /// Maps every shared item's file URL to its owning FileProvider domain
    /// + item identifier via `getIdentifierForUserVisibleFile(at:)` — never
    /// reads file content (no `loadFileRepresentation`, which would copy/
    /// materialize bytes; `loadItem(forTypeIdentifier:)` for a plain
    /// "public.file-url" attachment just hands back the existing URL).
    private func resolveInputItems() {
        let items = (extensionContext?.inputItems as? [NSExtensionItem]) ?? []
        let providers = items.compactMap(\.attachments).flatMap { $0 }
        shareLog.info("resolveInputItems: \(items.count, privacy: .public) extensionItem(s), \(providers.count, privacy: .public) attachment(s)")

        guard !providers.isEmpty else {
            buildUI(error: "No items were selected.")
            return
        }

        let group = DispatchGroup()
        let lock = NSLock()
        var resolved: [ResolvedSource] = []

        for provider in providers {
            // Diagnostic (2026-08-28 live finding: resolution completed in
            // ~2ms, far too fast for a real getIdentifierForUserVisibleFile
            // round trip — meaning the "public.file-url" conformance check
            // below almost certainly never passed). Log what's actually
            // registered so this doesn't need a second guess.
            shareLog.info("attachment registeredTypeIdentifiers=\(provider.registeredTypeIdentifiers.joined(separator: ","), privacy: .public)")

            guard provider.hasItemConformingToTypeIdentifier("public.file-url") else {
                shareLog.error("attachment does not conform to public.file-url, skipping")
                continue
            }
            group.enter()
            // 2026-08-28 live finding, a real bug (not the earlier
            // Finder-hydration one): `getIdentifierForUserVisibleFile`
            // below is itself async, nested a level deeper than
            // `loadItem`'s own completion — `group.leave()` must fire when
            // *that* finishes, not when `loadItem`'s completion handler
            // merely returns after just starting it. The original code put
            // `defer { group.leave() }` at the outer level, so
            // `group.notify` could fire (and did, confirmed live: logged
            // "0 resolved" 0.6ms before the inner call's own "resolved
            // domain=…" line) before the inner lookup had actually
            // finished — a real race, not something that happened to work
            // by luck on the earlier successful tries. Every exit path now
            // calls `group.leave()` exactly once, always from the
            // innermost point that's actually done.
            provider.loadItem(forTypeIdentifier: "public.file-url", options: nil) { item, error in
                if let error {
                    shareLog.error("loadItem(public.file-url) failed: \(error.localizedDescription, privacy: .public)")
                    group.leave()
                    return
                }
                // 2026-08-28 live finding: NSItemProvider hands this back as
                // raw Data (the URL string's UTF-8 bytes, NSSecureCoding's
                // representation for NSURL), not a URL directly — a
                // documented NSItemProvider quirk, not a bug in our
                // conformance check. Decode both shapes rather than assuming
                // either.
                guard let loadedURL = PutBackShareViewController.decodeURL(from: item) else {
                    shareLog.error("loadItem(public.file-url) returned undecodable value: \(String(describing: item), privacy: .public)")
                    group.leave()
                    return
                }
                // Finder hands back a file-reference URL (opaque
                // "file:///.file/id=…", confirmed live) rather than a
                // path-based one — resolve to the real CloudStorage path
                // before asking FileProvider about it.
                let url = (loadedURL as NSURL).filePathURL ?? loadedURL
                shareLog.info("loaded URL \(url.path, privacy: .public) (was reference: \((loadedURL as NSURL).isFileReferenceURL(), privacy: .public))")

                NSFileProviderManager.getIdentifierForUserVisibleFile(at: url) { itemID, domainID, error in
                    defer { group.leave() }
                    if let error {
                        shareLog.error("getIdentifierForUserVisibleFile failed: \(error.localizedDescription, privacy: .public)")
                        return
                    }
                    guard let itemID, let domainID else {
                        shareLog.error("getIdentifierForUserVisibleFile returned nil identifier/domain with no error")
                        return
                    }
                    shareLog.info("resolved domain=\(domainID.rawValue, privacy: .public) item=\(itemID.rawValue, privacy: .public)")
                    let domain = NSFileProviderDomain(identifier: domainID, displayName: "")
                    lock.lock()
                    resolved.append(ResolvedSource(domain: domain, itemIdentifier: itemID))
                    lock.unlock()
                }
            }
        }

        group.notify(queue: .main) { [weak self] in
            guard let self else { return }
            self.resolvedSources = resolved
            shareLog.info("resolveInputItems done: \(resolved.count, privacy: .public) resolved to a KopiaBrowser item")
            if resolved.isEmpty {
                self.buildUI(error: "None of the selected items belong to a KopiaBrowser domain.")
            } else {
                self.buildUI(error: nil)
            }
        }
    }

    /// NSItemProvider's loadItem completion hands back either a URL
    /// directly or, per this file's own live finding (2026-08-28), Data
    /// holding the URL's coded representation — decode both shapes.
    private static func decodeURL(from item: NSSecureCoding?) -> URL? {
        if let url = item as? URL {
            return url
        }
        if let data = item as? Data {
            return URL(dataRepresentation: data, relativeTo: nil)
        }
        return nil
    }

    private func buildUI(error: String?) {
        defer { updatePreferredContentSize() }

        view.subviews.forEach { $0.removeFromSuperview() }

        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 8
        stack.translatesAutoresizingMaskIntoConstraints = false
        view.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.topAnchor.constraint(equalTo: view.topAnchor, constant: 16),
            stack.leadingAnchor.constraint(equalTo: view.leadingAnchor, constant: 16),
            stack.trailingAnchor.constraint(equalTo: view.trailingAnchor, constant: -16),
            stack.bottomAnchor.constraint(lessThanOrEqualTo: view.bottomAnchor, constant: -16),
        ])

        let title = NSTextField(labelWithString: "Put Back To…")
        title.font = .boldSystemFont(ofSize: 14)
        stack.addArrangedSubview(title)

        if let error {
            let msg = NSTextField(wrappingLabelWithString: error)
            msg.preferredMaxLayoutWidth = 380
            stack.addArrangedSubview(msg)
            addButtonRow(stack, showConfirm: false)
            return
        }

        candidates = DomainConfig.loadAll().filter { !$0.readOnly }

        guard !candidates.isEmpty else {
            let msg = NSTextField(wrappingLabelWithString:
                "No read-write domain is currently available. Open or add a read-write "
                + "domain in KopiaBrowser, then try Put Back To… again.")
            msg.preferredMaxLayoutWidth = 380
            stack.addArrangedSubview(msg)
            addButtonRow(stack, showConfirm: false)
            return
        }

        radioButtons = candidates.enumerated().map { index, cfg in
            let b = NSButton(radioButtonWithTitle: cfg.displayName, target: self,
                             action: #selector(radioSelected(_:)))
            b.tag = index
            return b
        }
        radioButtons.first?.state = .on
        stack.addArrangedSubview(scrollableDomainList())

        let status = NSTextField(labelWithString: "")
        status.textColor = .secondaryLabelColor
        statusLabel = status
        stack.addArrangedSubview(status)

        addButtonRow(stack, showConfirm: true)
    }

    /// Tells the extension host (Finder's Share sheet) the dialog's actual
    /// content size instead of leaving it pinned to `loadView`'s nominal
    /// frame — the documented mechanism for sizing an extension-hosted
    /// view controller's presented panel. Without this, a fixed frame is
    /// either too small to fit a longer error message or leaves dead space
    /// below the buttons for a short one (both symptoms reported live,
    /// 2026-08-28).
    private func updatePreferredContentSize() {
        view.layoutSubtreeIfNeeded()
        let fitting = view.fittingSize
        preferredContentSize = NSSize(width: 420, height: fitting.height)
    }

    /// `radioButtons` inside a vertically-scrolling `NSScrollView`, capped
    /// at `maxVisibleHeight` — with only a handful of r/w domains this just
    /// never needs to scroll, but an unbounded plain NSStackView (the
    /// original version of this method) would silently push the Cancel/Put
    /// Back buttons below the extension's fixed-size view for a longer
    /// domain list, clipping them out of reach entirely.
    private func scrollableDomainList() -> NSScrollView {
        let maxVisibleHeight: CGFloat = 140

        // Plain NSStackView is not flipped (origin bottom-left) — as an
        // NSScrollView's documentView, content shorter than the visible
        // clip area then renders pinned to the *bottom* of that area
        // instead of the top (reported live, 2026-08-28: "the one choice
        // is at the bottom"). A flipped document view is the standard fix.
        let radioStack = FlippedStackView(views: radioButtons)
        radioStack.orientation = .vertical
        radioStack.alignment = .leading
        radioStack.spacing = 4
        radioStack.translatesAutoresizingMaskIntoConstraints = false

        let scrollView = NSScrollView()
        scrollView.hasVerticalScroller = true
        scrollView.autohidesScrollers = true
        scrollView.drawsBackground = false
        scrollView.translatesAutoresizingMaskIntoConstraints = false
        scrollView.documentView = radioStack
        scrollView.heightAnchor.constraint(lessThanOrEqualToConstant: maxVisibleHeight).isActive = true
        // NSScrollView otherwise happily stretches to fill available
        // vertical space up to the cap above even with only one or two
        // rows ("so much space below the buttons", reported live,
        // 2026-08-28) — prefer to shrink to the actual content height.
        scrollView.setContentHuggingPriority(.defaultHigh, for: .vertical)

        NSLayoutConstraint.activate([
            radioStack.leadingAnchor.constraint(equalTo: scrollView.contentView.leadingAnchor),
            radioStack.trailingAnchor.constraint(equalTo: scrollView.contentView.trailingAnchor),
            radioStack.topAnchor.constraint(equalTo: scrollView.contentView.topAnchor),
            // Deliberately no bottom constraint to the clip view: leaving
            // the stack free to be taller than the visible area is what
            // makes it scroll instead of being squashed.
            radioStack.widthAnchor.constraint(equalTo: scrollView.widthAnchor),
        ])

        return scrollView
    }

    @objc private func radioSelected(_ sender: NSButton) {
        for b in radioButtons where b !== sender { b.state = .off }
        sender.state = .on
    }

    /// macOS HIG: Cancel and the primary action cluster at the dialog's
    /// trailing edge (Cancel to the left of the primary button), never
    /// left-aligned — reported live, 2026-08-28, that this rendered flush
    /// left instead. Two things were needed, not just a stack alignment
    /// tweak: a leading flexible spacer to push the buttons rightward, and
    /// pinning the row to the dialog's full content width directly — the
    /// parent stack's `.leading` alignment (buildUI) only ever sizes an
    /// arranged subview to its own intrinsic width, so without an explicit
    /// width the spacer would have had no room to expand into.
    private func addButtonRow(_ stack: NSStackView, showConfirm: Bool) {
        let row = NSStackView()
        row.orientation = .horizontal
        row.spacing = 8
        row.translatesAutoresizingMaskIntoConstraints = false

        let spacer = NSView()
        spacer.setContentHuggingPriority(.defaultLow, for: .horizontal)
        row.addArrangedSubview(spacer)

        let cancel = NSButton(title: "Cancel", target: self, action: #selector(cancelTapped))
        cancel.keyEquivalent = "\u{1b}" // Escape — standard Cancel shortcut
        row.addArrangedSubview(cancel)

        if showConfirm {
            let confirm = NSButton(title: "Put Back", target: self, action: #selector(confirmTapped))
            confirm.keyEquivalent = "\r"
            confirmButton = confirm
            row.addArrangedSubview(confirm)
        }

        stack.addArrangedSubview(row)
        NSLayoutConstraint.activate([
            row.leadingAnchor.constraint(equalTo: view.leadingAnchor, constant: 16),
            row.trailingAnchor.constraint(equalTo: view.trailingAnchor, constant: -16),
        ])
    }

    @objc private func cancelTapped() {
        shareLog.info("cancelled")
        extensionContext?.completeRequest(returningItems: nil, completionHandler: nil)
    }

    @objc private func confirmTapped() {
        guard let selectedIndex = radioButtons.firstIndex(where: { $0.state == .on }),
              candidates.indices.contains(selectedIndex) else {
            showFailure("Pick a destination domain first.")
            return
        }

        let destination = candidates[selectedIndex]
        shareLog.info("confirmTapped: \(self.resolvedSources.count, privacy: .public) item(s) -> \(destination.displayName, privacy: .public)")
        statusLabel?.stringValue = "Putting back into \(destination.displayName)…"
        setControlsEnabled(false)

        let destDomain = NSFileProviderDomain(
            identifier: NSFileProviderDomainIdentifier(rawValue: destination.id),
            displayName: destination.displayName)
        let sources = resolvedSources

        DispatchQueue.global(qos: .userInitiated).async { [weak self] in
            do {
                for source in sources {
                    let resolved = try PutBackXPC.resolve(itemIdentifier: source.itemIdentifier, on: source.domain)
                    shareLog.info("resolved item=\(source.itemIdentifier.rawValue, privacy: .public) dirEntry len=\(resolved.dirEntryJSON.count, privacy: .public)")
                    // Always graft at the destination's root (see file header) —
                    // Session.tipDirForPath treats "" as the root directly.
                    try PutBackXPC.accept(dirPath: "", dirEntryJSON: resolved.dirEntryJSON, into: destDomain)
                    shareLog.info("accepted into \(destination.displayName, privacy: .public)")
                }
                shareLog.info("confirmTapped done, \(sources.count, privacy: .public) item(s)")
                DispatchQueue.main.async {
                    self?.extensionContext?.completeRequest(returningItems: nil, completionHandler: nil)
                }
            } catch {
                shareLog.error("confirmTapped failed: \(error.localizedDescription, privacy: .public)")
                DispatchQueue.main.async {
                    self?.showFailure(error.localizedDescription)
                }
            }
        }
    }

    private func setControlsEnabled(_ enabled: Bool) {
        radioButtons.forEach { $0.isEnabled = enabled }
        confirmButton?.isEnabled = enabled
    }

    private func showFailure(_ message: String) {
        statusLabel?.stringValue = message
        setControlsEnabled(true)
    }
}
