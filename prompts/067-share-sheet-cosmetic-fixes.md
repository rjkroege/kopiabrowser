---
id: 067
title: "Cosmetic fixes to the \"Put Back To…\" Share Extension dialog: list position, wasted vertical space, button alignment"
status: done
priority: low
type: bug
created: 2026-08-28
updated: 2026-11-08
tags: [ui, share-extension, appkit, cosmetic]
---

## Closed (2026-11-08)

Was `moot`; closed at the user's request, nothing left to do (see the moot resolution below).

## Moot (2026-08-28)

[[063-ui-for-cross-domain-putback-send-extension]], the feature this
issue's dialog belonged to, was abandoned and its code removed the same
day — see that file's own closing Notes entry for why (the Share
Extension's directory-hydration cost made it no cheaper than Finder's
existing drag-and-drop for the one case it would have still been useful
for). `app/PutBackShare/` no longer exists, so none of these three fixes
apply to anything live anymore. Left as historical record (the AppKit
layout lessons below are still individually correct and may be useful if
a future Share Extension is ever built), not deleted, matching this
project's convention of keeping abandoned-design history rather than
erasing it.

## Goal

Fix three AppKit layout bugs in `PutBackShareViewController`'s picker
dialog, found live once the underlying feature ([[063-ui-for-cross-domain-putback-send-extension]])
started working end to end: the domain list rendered at the bottom of its
scroll area instead of the top, the dialog left a large empty gap below
the buttons, and Cancel/Put Back were left-aligned instead of trailing per
macOS's Human Interface Guidelines.

## Context

Purely cosmetic/layout — filed separately from 063 at the user's explicit
request, to keep that issue's history focused on the functional design
(Share Extension architecture, XPC reachability, pathing) rather than
AppKit Auto Layout details. All three fixes live entirely in
`app/PutBackShare/PutBackShareViewController.swift`; no other file changed.
Read that file's `scrollableDomainList()`, `addButtonRow(_:showConfirm:)`,
and `loadView()`/`updatePreferredContentSize()` for the current (fixed)
state.

## Findings and fixes (2026-08-28, live)

1. **The one domain choice rendered at the bottom of the scroll area.**
   Root cause: a plain `NSStackView` used as an `NSScrollView`'s
   `documentView` is not flipped (origin bottom-left) — content shorter
   than the visible clip area renders pinned to the bottom of that area,
   not the top. Fixed with a small `FlippedStackView` subclass
   (`override var isFlipped: Bool { true }`) used in place of the plain
   `NSStackView` for the radio-button list specifically.
2. **A large empty gap below the Cancel/Put Back buttons.** Two
   compounding causes, both fixed:
   - `loadView()` assigned a plain `.frame` to the root view without
     disabling `translatesAutoresizingMaskIntoConstraints` — AppKit
     auto-synthesizes a matching fixed-size constraint from that frame,
     which pinned the whole dialog to a hardcoded 280pt height regardless
     of how little the actual content needed. Fixed: disable it, and add
     `updatePreferredContentSize()` (sets `NSViewController.preferredContentSize`
     from `view.fittingSize` after every `buildUI(error:)` call) — the
     documented mechanism for telling an extension host what size its
     presented panel should actually be.
   - Independently, `NSScrollView` defaults to a low vertical
     content-hugging priority (it's normally the kind of view that *wants*
     to expand to fill available space) — even capped at its 140pt max
     height, it would stretch toward that cap with only one or two rows of
     actual content. Fixed: `scrollView.setContentHuggingPriority(.defaultHigh,
     for: .vertical)`, so it only grows toward the cap when content
     actually needs to.
3. **Cancel/Put Back were left-aligned, not trailing.** Root cause: the
   button row was only ever as wide as its own buttons' intrinsic size
   (the parent stack's `.leading` alignment doesn't stretch arranged
   subviews to fill available width), so a leading flexible spacer had no
   room to push anything anywhere. Fixed: pin the button row's leading/
   trailing directly to the dialog's content margins (`view.leadingAnchor`/
   `trailingAnchor`, matching the same 16pt insets used elsewhere), and add
   a low-hugging-priority spacer `NSView` before the buttons so they
   cluster at the trailing edge, Cancel to the left of the primary action
   — the standard macOS dialog button layout. Also added the Escape key
   equivalent to Cancel (`"\u{1b}"`) while touching this code, matching the
   same HIG section's documented default shortcut.

## Task

- [x] Fix scroll-position (flipped document view).
- [x] Fix wasted vertical space (root-view frame/constraint fix +
      `preferredContentSize` + scroll view hugging priority).
- [x] Fix button alignment (trailing-aligned row, spacer, pinned width).
- [x] Rebuilt (`make app`), all 103 `KopiaExtensionTests` still pass
      (isolated `-derivedDataPath`), redeployed to the live DerivedData
      copy (`pluginkit` fresh-registration check).

## Acceptance criteria

- [ ] User confirms live: a single r/w domain candidate appears at the top
      of the list, not the bottom.
- [ ] User confirms live: the dialog sizes itself to its actual content,
      no large dead space below the buttons for a short list.
- [ ] User confirms live: Cancel and Put Back are right-aligned, Cancel to
      the left of Put Back.

## Notes

- Found and fixed in the same session as 063's own two live bugs (the
  `NSItemProvider` Data-vs-URL/file-reference-URL bug and the
  `DispatchGroup` race) — this file exists purely to keep that history
  separate from the unrelated AppKit layout details, per explicit request.
- None of these three fixes touch `resolveInputItems`, `PutBackXPC`, or
  any Go code — purely `buildUI`/`scrollableDomainList`/`addButtonRow`
  layout code.
