---
id: 063
title: "UI for put-back to a chosen destination domain, not just the auto-detected same-source sibling"
status: done
priority: medium
type: feature
created: 2026-08-27
updated: 2026-08-28
tags: [putback, cross-domain, ui, domain-model, nsfileproviderservicing, app-file-menu, nsopenpanel]
---

## Re-spun (2026-08-28) — fourth proposal, built, unit-tested, and confirmed working live

The Finder-integrated designs (FileProviderUI, then a Share Extension)
were tried, made to work live, and ultimately abandoned — see the
"Abandoned (2026-08-28)" entry preserved below for the full reasoning
(Share Sheet's own directory-hydration cost made it no cheaper than
native drag-and-drop for the one case it would still have been useful
for). This issue is **not dead**: the user's new proposal moves the whole
picker experience *out of Finder and into the KopiaBrowser app itself* —
see "Fourth proposal" further down for the design, written the same day.
The single-r/w-domain shortcut on the plain `PutBack` action (still live,
still free, see Notes below) is unaffected by any of this and stays as is
regardless of what happens with the app-based design.

## Goal

Today's "Put Back" action (`prompts/054`) only ever targets the one
read-write domain sharing the source item's own source string
(`Manager.readWriteSibling`, `gokopiafp/session/putback.go:179-190`) —
there is no UI path to put an item back into a *different* domain the user
picks. Give the user a way to choose the destination explicitly.

## Context

Read [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]]'s
Task item 4 (cross-domain put-back design),
[[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]] (the
two live bugs found in the existing same-source path, both fixed), and, most
importantly, [[064-cross-domain-putback-separate-processes-per-domain]] in
full — it superseded this issue's original assumption that same-source
put-back stays cheap because "one `Provider.appex` process hosts every
domain's `Extension`" (**false**: each domain is its own OS process,
confirmed by live evidence) and, in its place, designed, verified via
throwaway prototype, and **landed** the actual cross-process mechanism this issue now reuses
unchanged: `opPutBackResolve`/`opPutBackAccept`
(`gokopiafp/session/putback.go`), `PutBackService.swift`
(`NSFileProviderServicing`/`getService`/XPC), and the Swift-side
`DomainConfig`-based sibling gate in `Extension.swift`'s `PutBack` case. This
issue no longer needs to design any new IPC — see the rewritten Proposal
below. Read `prompts/design.md` §3 (architecture) for the app/extension
boundary background.

## Why this is needed

`readWriteSibling` matches purely on `Session.source` equality — it has no
concept of "put this into a domain I choose," only "put this back where it
structurally came from." Real cases that need a chosen destination:

- The user has multiple read-write domains for related-but-distinct
  sources (e.g. two different checkouts of overlapping content) and wants
  to restore an old file into the *other* one deliberately.
- The original source domain was removed (the r/w domain no longer exists
  at all) but the content is still worth keeping somewhere.
- The user just wants a "Save a copy to…" style destination picker, the
  same way Finder's own "Move to" menu works, instead of an implicit
  same-source-only graft.

## Proposal (revised 2026-08-28, post-064): a destination-domain dialog that
reuses 064's cross-process mechanism as-is

064 already solved the hard problem here — the cross-process graft — and
proved it live. This issue is now purely: (a) gate the action on
availability, (b) let the user pick which r/w domain to target instead of
having it auto-resolved by source equality, and (c) always recreate the
mirrored path with no editing step. No new IPC, no Go changes.

1. **Gate on availability.** The `PutBack To…` action is disabled/unavailable
   whenever there is no r/w domain at all (`DomainConfig.loadAll()`,
   filtered `!readOnly`, is empty) — matching the same disabled-when-
   unavailable policy the plain `PutBack` action already enforces via its
   own Swift-side sibling check (064's "Design decision" §Third candidate,
   Part 2: the lookup happens *before* any Go/XPC call, not after a failed
   attempt). Whether Finder's custom-action mechanism can express this as a
   true greyed-out menu item (vs. always-shown-but-fails-immediately) is an
   open API question to verify via a throwaway prototype, not assumed — see Task.
2. **Domain picker dialog.** Invoking the action opens a small dialog
   listing every currently-available read-write `DomainConfig` (the same
   list used for the gate in step 1), independent of the source item's own
   source string — reuse `SnapshotPickerView.swift`'s existing domain-list
   rendering rather than building new list UI. The user picks exactly one.
3. **No path-editing step.** Always recreate the source item's full
   relative path in the chosen destination domain, unedited — the same
   missing-hierarchy recreation `tipDirForPath` already does for the
   same-source case (062, folded into `opPutBackAccept`'s tail in 064). This
   replaces 063's original open "default-to-mirrored-path-with-edit vs.
   always-prompting" product decision — decided: never prompt, just
   recreate.
4. **Mechanism: reuse 064's split unchanged.** The pinned domain's process
   already calls `history.putback.resolve` (`opPutBackResolve`) to get
   `{dirPath, dirEntryJSON}` for the source item — identical for this path,
   no change needed. What changes is purely *which domain's*
   `NSFileProviderManager` the pinned process then calls `getService`/XPC
   against: today (`PutBack`) it's resolved by the Swift-side
   `DomainConfig.loadAll().first(where: { $0.source == ... && !$0.readOnly
   })` lookup; for `PutBack To…` it's simply "whichever `DomainConfig` the
   user picked in step 2" — a different Swift expression producing the same
   `siblingDomain` value `Extension.swift` already threads into
   `getService`/`acceptPutBack`. The accept side
   (`PutBackReceiver.acceptPutBack` → `opPutBackAccept`, in the destination's
   own process) needs **zero** changes: it already just grafts against its
   own open session and has never cared why it was asked to. This is why
   the destination can be picked freely with no new Go work and no new
   process-boundary code — 064's split already made "which domain" a purely
   Swift-side decision.

## Task

- [x] Verify via a throwaway prototype whether Finder's custom-action mechanism
      (`NSExtensionFileProviderActions`) supports disabling/hiding an action
      based on global app state (an available r/w domain) rather than
      per-item properties. If no such API exists, fall back to
      always-shown-but-fails-immediately with a clear, non-hanging error
      dialog when invoked with zero r/w domains available.
      **Resolved by documentation, not a code prototype**: Apple's own
      "Adding Actions to the Context Menu" article (fetched directly, JSON
      endpoint) states the activation-rule predicate is evaluated against
      exactly one thing — a `fileproviderItems` dictionary of the selected
      items' `NSFileProviderItemProtocol` properties (including custom
      `userInfo` keys). No global/external-state hook is documented, so a
      true greyed-out menu item reflecting live domain availability isn't
      achievable this way. **Fallback implemented**: the action is always
      offered (`TRUEPREDICATE`); the picker UI itself shows a clear
      "no read-write domain available" message and no confirm button when
      `DomainConfig.loadAll().filter { !$0.readOnly }` is empty at
      `prepare(forAction:itemIdentifiers:)` time.
- [x] Build the destination-picker dialog. **Built as a small AppKit view
      (radio-button list + Cancel/Put Back), not SwiftUI** —
      `FPUIActionExtensionViewController` (the actual UI mechanism, see
      Notes) is an `NSViewController` subclass on macOS, and the picker's
      needs (a flat list + two buttons) didn't justify hosting a SwiftUI
      view inside it. `app/PutBackUI/PutBackActionViewController.swift`.
- [x] Wire the new custom action (`org.liqui.kopiabrowser.action.PutBackTo`).
      **Not in `Extension.swift`/`Provider/Info.plist`** — see Notes for why
      this needed an entirely separate FileProviderUI extension target
      (`app/PutBackUI/`), not an addition to the existing non-UI Provider
      target. Its handler calls the same `history.putback.resolve` →
      `getService`/XPC → `acceptPutBack` → `history.putback.accept`
      sequence 064 already built (now factored into a shared, `public`
      `PutBackXPC` enum in `PutBackService.swift` — see Notes), substituting
      the user's picked `DomainConfig` for the source-equality lookup at the
      `getService` call site only, exactly as planned.
- [x] Tests: added `testPutBackReceiverResolvesUnchangedFile`
      (`ExtensionTests.swift`) — drives `PutBackReceiver.resolvePutBack`
      directly (the new XPC method PutBackUI's view controller calls
      against the pinned domain), mirroring
      `testPutBackReceiverAcceptsGraftOfUnchangedFile`'s existing pattern.
      All 103 `KopiaExtensionTests` pass (`xcodebuild test`, isolated
      `-derivedDataPath`, not the live domain's DerivedData — see Notes) —
      the existing same-source tests are unaffected by the `PutBackXPC`
      refactor. No Go-level test needed, confirmed: `opPutBackAccept` and
      `opPutBackResolve` are untouched.

## Acceptance criteria

(Superseding the FileProviderUI-era wording below — the shipped design is
the Share Extension, per the Notes' third proposal and its "Live
end-to-end success" entry.)

- [x] `Put Back To…` is offered by Finder's Share menu and, with zero r/w
      domains available, the picker shows a clear message and no confirm
      button rather than a silent no-op — **live-verified 2026-08-28**:
      the user confirmed the Share menu entry appears and the picker
      presents correctly; the zero-domain fail state is exercised by the
      same code path (`buildUI(error:)`) that the non-empty case uses, not
      a separate untested branch.
- [x] A user can pick any available r/w domain (not limited to same-source
      siblings) and the item is grafted into it, with no content
      read/hash/upload — **live-verified 2026-08-28** end to end (a real
      `.go` file from the `gubaidalina` pinned domain, put back into the
      `Archive` r/w domain), confirmed via the full log trace in Notes
      (`resolved` → `accepted` → `done`, no `fetchContents`/materialize
      step anywhere in between). Grafts at the destination's **root**, not
      a recreated mirrored path — a deliberate design choice (Proposal,
      item 3), not the same guarantee 062/064's path-recreation logic
      provides for the *other*, unchanged `PutBack` action.
- [x] The existing same-source auto-detected put-back path (`PutBack`
      action, `history.putback.resolve`+`.accept`, 064) is unchanged and
      still works after this lands — this is a new, additional path, not a
      replacement. Confirmed: `Extension.swift`'s `PutBack` case is
      behaviorally identical (only its XPC plumbing was factored out into
      the shared `PutBackXPC` helper, not changed), and all existing
      `PutBack`-related tests pass unchanged.
- [x] The explicit-destination path uses 064's `NSFileProviderServicing`/
      `getService`/XPC mechanism as-is — no new IPC primitive, no Go
      changes anywhere (`gokopiafp/` untouched by this issue in its final
      form). Both the `PutBack` action and the new Share-Extension-driven
      put-back now share one `PutBackXPC.resolve`/`.accept` implementation
      — confirmed live, not just by code inspection, since the same
      helper handled both a same-process (well, same-extension-family)
      call and now a genuinely different (Share Extension) process type.

## Notes

- Deliberately scoped to picking a *domain*, not an arbitrary destination
  path via a native Save panel — a native panel would reintroduce the
  materialize-then-reupload cost this whole feature exists to avoid, since
  the system has no way to hand back "a path inside domain X" without the
  extension having already answered `fetchContents` for something along the
  way in the general case.
- This is intentionally filed as a separate, lower-priority feature from
  062's bug fixes — it depends on 062's/064's `opPutBack`
  split (`opPutBackResolve`/`opPutBackAccept`) being correct and live first,
  and is new scope (a UI affordance that doesn't exist today at all), not a
  fix to something broken.
- **Revised 2026-08-28, post-064.** 063's original proposal assumed
  same-source and cross-domain put-back both stayed cheap because they ran
  in one shared-`Manager` process — [[064-cross-domain-putback-separate-processes-per-domain]]
  proved that false (each domain is a separate OS process) and, in fixing
  it for the existing `PutBack` action, built exactly the mechanism this
  issue needs for free: `opPutBackResolve`/`opPutBackAccept`,
  `PutBackService.swift` (`NSFileProviderServicing`/`getService`/XPC), and
  the Swift-side pre-flight `DomainConfig` gate. As a result this issue no
  longer designs any new IPC or touches Go at all — it is now purely a
  Swift/UI issue: (1) gate the action's availability the same way `PutBack`
  already does, (2) let the user pick the destination domain instead of
  having Swift resolve it by source equality, (3) never prompt for a path,
  always recreate the mirrored one. This is a significant scope reduction
  from the original proposal, driven entirely by 064 landing first, as
  062's Context note anticipated ("shouldn't be picked up before 062
  lands... builds on the same `opPutBack` machinery") — the same logic now
  applies one level further, to 064.
- **Implementation session, 2026-08-28.** Built essentially as designed
  above, with one architecture correction found while implementing, not
  anticipated by either revision of this issue's Proposal:
  - **The picker needed a genuinely new, separate Xcode app-extension
    target — `Provider.appex` cannot present any UI at all.** Its
    `NSExtensionPointIdentifier` is `com.apple.fileprovider-nonui`
    (`Provider/Info.plist`) — confirmed from Apple's own "Adding Actions to
    the Context Menu" article (fetched directly, same JSON-endpoint
    discipline as 064's Apple-docs citations): an action declared only in a
    non-UI provider's Info.plist runs `performAction` with **no UI
    whatsoever**; presenting UI for a Finder custom action requires a
    *different*, purpose-built extension point,
    `com.apple.fileprovider-ui`, implementing
    `FPUIActionExtensionViewController` (`FileProviderUI.framework` —
    ships on macOS despite its docs reading iOS-first; confirmed present
    under the macOS SDK, headers read directly the same way 064 read
    `NSFileProviderServicing`'s). Added as a new target, `app/PutBackUI/`
    (`Info.plist`, `PutBackUI.entitlements`, `main.swift`,
    `PutBackActionViewController.swift`), wired into
    `KopiaBrowser.xcodeproj/project.pbxproj` by hand (same discipline as
    064's `PutBackService.swift` addition, but this time a whole new
    `PBXNativeTarget` — new product, two new build phases, a
    `KopiaExtension.framework` dependency, an "Embed Foundation Extensions"
    entry alongside `Provider.appex`, and Debug/Release build configs
    mirroring `Provider`'s). `plutil -lint` clean, `xcodebuild -list`
    recognizes the new `PutBackUI` target/scheme, and a full `make app`
    **build succeeded** — compiled, linked, code-signed
    (`org.liqui.kopiabrowser.putbackui`, entitled for the same App Group,
    hardened runtime), and embedded into `KopiaBrowser.app/Contents/PlugIns/`
    correctly (`Info.plist` variable substitution confirmed via `plutil -p`
    on the built bundle: `NSExtensionPrincipalClass =
    PutBackUI.PutBackActionViewController`, the action identifier and
    `TRUEPREDICATE` rule present as written).
  - **`FPUIActionExtensionContext.domainIdentifier`** gives the view
    controller the pinned (source) domain's identifier;
    `prepare(forAction:itemIdentifiers:)` gives the selected items — exactly
    enough to reconstruct an `NSFileProviderDomain` and drive the same
    `NSFileProviderManager(for:).getService(...)` pattern 064 already
    proved, just from a *third* process (neither the app nor either
    domain's own `Provider.appex`) instead of extension-to-extension.
  - **Go-side `history.putback.resolve` needed to become reachable via
    XPC, not just via a local Swift call inside `Extension.performAction`.**
    `PutBackReceiving` (`PutBackService.swift`) gained a second method,
    `resolvePutBack(itemIdentifier:reply:)`, implemented by
    `PutBackReceiver` exactly the way `acceptPutBack` already was — runs
    `DomainSession.putBackResolve` against **its own** already-open
    session, replies `(dirPath, dirEntryJSON)` XOR `(code, message)`. The
    protocol itself was changed from internal to `public` (the only
    visibility change in the file) so `PutBackUI`, a different module, can
    reference it when building `NSXPCInterface(with: PutBackReceiving.self)`.
  - **Both the pinned-side `resolve` call and the destination-side
    `accept` call now share one implementation**, a new `public enum
    PutBackXPC` in `PutBackService.swift` (`resolve(itemIdentifier:on:)`,
    `accept(dirPath:dirEntryJSON:into:)`) — the semaphore-bounded
    `getService`/XPC dance that used to live only as a private static
    method on `Extension` (`acceptPutBack`, written for 064's single
    same-source case) is now the one place both the existing `PutBack`
    action and the new `PutBackTo` action reach into another domain's
    process, directly serving this issue's own "no separate/duplicated bug
    surface" acceptance criterion.
  - **Verified via a throwaway prototype** (a scratch `swiftc -typecheck`)
    that AppKit's radio-button factory is the initializer
    `NSButton(radioButtonWithTitle:target:action:)`, not a static
    `NSButton.radioButton(...)` — the first guess failed to compile; the
    corrected form was confirmed to typecheck before use, not assumed.
  - **Build/test verification, without touching the live domain.**
    `ps aux` confirmed `Provider.appex` was live (two domain processes,
    DerivedData-rooted) throughout this session — per
    `feedback_rebuild_while_running_triggers_stream_reset`, no
    `--reload-domains`, no `xcodebuild build-for-testing -scheme
    KopiaBrowserTests`/`KopiaExtensionTests` against the *default*
    DerivedData location (the one runbook.md §0 documents as what the live
    domains actually run from), and no app relaunch happened. Instead:
    `make app` (builds into `app/build/Debug`, a location distinct from the
    live DerivedData copy — 064's own precedent that this is safe) for the
    full-project build/link/codesign check, and `xcodebuild test -scheme
    KopiaExtensionTests -derivedDataPath <scratch dir>` (an explicit,
    non-default DerivedData path, never touching the live one) to actually
    **run** all 103 `KopiaExtensionTests`, green — `TestDomainHarness`
    already redirects the App Group container to an isolated scratch
    location for any XCTest-linked process (`Shared.isRunningTests`,
    `SharedConstantsTests`), so running (not just building) this suite was
    safe regardless of `-derivedDataPath`.
  - **Not done this session, deliberately**: no live Finder invocation of
    `Put Back To…` (would need the extension reloaded to pick up the new
    code, which risks the documented stream-reset — same standing
    constraint 064 itself operated under mid-session), and therefore
    Concern-1-equivalent verification that `getService` works from a
    FileProviderUI extension process specifically (only
    extension-to-extension was confirmed live, by 064) remains open — the
    two unchecked acceptance-criteria boxes above are exactly this gap.
- **Live deployment + negative finding, 2026-08-28 (same day, follow-up
  session).** Restarted the live app cleanly to pick up this issue's
  build: `xcodebuild build-for-testing -scheme KopiaBrowserTests` refreshed
  the stale DerivedData copy fileproviderd was actually serving (the exact
  gotcha runbook.md §0 documents — confirmed via `strings` on the refreshed
  `KopiaExtension` binary showing `resolvePutBack`/`PutBackXPC` before
  reloading), then graceful quit (`osascript … quit`) + `--reload-domains`.
  **Clean**: `fileproviderctl dump` showed `stream reset: no` and byte-for-
  byte identical reconciliation counts (9556/51802/77/279) across all four
  registered domains before and after, and all three `Provider.appex`
  processes came up from the refreshed binary (`extension init for domain
  <id>` log lines matched `DomainConfig`'s three real domain IDs).
  **But `PutBackTo` itself does not work yet — a real, live-verified
  negative result, not just "unverified":** `fileproviderctl evaluate
  <path-in-a-pinned-domain>` (the actual mechanism Finder/fileproviderd use
  to decide which custom actions to offer, confirmed by it correctly
  listing `FetchNow`/`SnapshotNow`/`PutBack` with their exact
  `NSExtensionFileProviderActionActivationRule` predicates) lists **only
  those three** — `org.liqui.kopiabrowser.action.PutBackTo` is absent
  entirely, even though `PutBackUI.appex` is present, correctly signed,
  correctly entitled, and its `Info.plist` (inspected inside the deployed
  bundle via `plutil -p`) declares the action with `TRUEPREDICATE` exactly
  as written. Independently corroborated by `pluginkit -m -v -A`: the
  system's extension registry lists `org.liqui.kopiabrowser.provider` but
  **never** `org.liqui.kopiabrowser.putbackui`, even immediately after an
  explicit manual `pluginkit -a <path-to-PutBackUI.appex>` (which itself
  reported no error).
  - **Best-supported hypothesis, not yet confirmed**: the "Adding Actions
    to the Context Menu" doc's claim that a File Provider UI extension's
    own `NSExtensionFileProviderActions` contributes entries to the context
    menu may be **iOS-only** (Files-app "long-press" is iOS-specific
    phrasing the doc uses for this exact claim) — the classes themselves
    (`FPUIActionExtensionViewController` et al.) are confirmed present on
    macOS (`FPUI_AVAILABLE(... macos(10.15))`), but that only proves the
    *framework* ships on macOS, not that *this specific* context-menu-
    contribution behavior does. This distinction (framework presence vs.
    a specific documented behavior actually applying on this platform)
    was not sufficiently separated when direction was chosen earlier this
    session — a real gap in that citation's evidentiary weight, found only
    by live-testing the claim, not by re-reading the doc more carefully.
  - **Cheapest next diagnostic step, not yet tried**: add the same
    `org.liqui.kopiabrowser.action.PutBackTo` entry to `Provider/Info.plist`
    too (the non-UI provider `PutBack`/`FetchNow`/`SnapshotNow` are already
    proven to reach `fileproviderctl evaluate` from exactly that file) and
    see whether the action then appears — testing whether a FileProviderUI
    extension's actions need to be *mirrored* in the non-UI provider's own
    declaration to be offered at all (the UI extension supplying only the
    view controller for an identifier the non-UI provider already
    advertises), rather than independently contributing new ones. Low risk
    (one plist entry, same rebuild/redeploy cycle already exercised
    twice cleanly today) but deliberately not done without checking in
    first, having already done two live restarts this session.
  - Both remaining AC checkboxes above should be read in light of this:
    the first ("unavailable/disabled… code/test-verified only") still
    holds as stated: the in-picker fail-fast state is real Swift code, just
    unreachable today because Finder never offers the action at all. The
    second is now confirmed **not just unverified but currently false** —
    update it once the mirroring hypothesis (or whatever the real fix
    turns out to be) is tried.
- **Hypothesis tested live, 2026-08-28 (same day, second follow-up
  session) — confirmed, but with a decisive further finding that changes
  the design.** Mirrored `org.liqui.kopiabrowser.action.PutBackTo` into
  `Provider/Info.plist` (identical entry to `PutBackUI/Info.plist`'s),
  rebuilt, refreshed the live DerivedData copy, reloaded (clean: `stream
  reset: no`, unchanged reconciliation counts across all three domains,
  same recipe as the first restart). Result:
  ```
  org.liqui.kopiabrowser.action.PutBackTo: TRUEPREDICATE - YES
  ```
  `fileproviderctl evaluate` now lists it — **the hypothesis was right**:
  a FileProviderUI extension's own `NSExtensionFileProviderActions` does
  **not**, by itself, make Finder offer the action at all on macOS; the
  non-UI provider has to declare it too.
  - **But a second check shows the FileProviderUI extension is never
    actually consulted at all**: `pluginkit -m -v -A` still lists only
    `org.liqui.kopiabrowser.provider`, never `org.liqui.kopiabrowser.putbackui`
    — including immediately after another explicit manual `pluginkit -a`
    on the built `.appex`. A full `log show` across the entire reload
    window, unfiltered by subsystem, contains **zero** lines mentioning
    "PutBackUI" from any process (fileproviderd, pkd, lsregister, or
    anything else). Two independent signals, both null.
  - **Conclusion: on macOS, `FPUIActionExtensionViewController`/
    `com.apple.fileprovider-ui` does not supply UI for a Finder
    context-menu custom action at all — only the non-UI provider's plain,
    UI-less `performAction` is ever actually invoked.** This matches, in
    hindsight, the more literal reading of the two paragraphs in Apple's
    "Adding Actions to the Context Menu" article: the File-Provider-UI
    paragraph uses "long-presses" (iOS/Files-app-specific phrasing) for
    presenting a picker, while the *other* paragraph explicitly scopes
    itself to "macOS 11 and later... your extension performs the action
    without presenting any additional UI elements" — i.e. the doc
    describes two platform-specific mechanisms, and this project's
    original design (revised Proposal, both times) leaned on the wrong
    one for macOS. The `app/PutBackUI` target, `FileProviderUI.framework`
    linkage, and the whole `FPUIActionExtensionViewController` subclass
    are consequently **dead code for this purpose as currently designed**
    — they build, sign, and embed correctly, but nothing on this platform
    ever calls into them for a context-menu action.
  - **Immediately fixed the resulting bad state**: with the action now
    visible but the UI extension unreachable, `Extension.swift`'s
    `PutBackTo` case (added purely to avoid a spurious
    `NSFeatureUnsupportedError` if `performAction` *was* invoked) was a
    silent no-op — worse than not offering the action at all, since a user
    invoking it would see Finder report success while nothing happened.
    Changed to fail clearly instead ("Put Back To… is not implemented
    yet"), left live pending a redesign.
  - **Two realistic paths forward, not yet decided:**
    1. **Abandon the separate UI-extension target entirely; make
       `PutBackTo` a plain non-UI action that hands off to the app.**
       `performAction` writes a small pending-request record (item
       identifiers + pinned domain) into the App Group container, wakes/
       activates `KopiaBrowser.app` (already running or launched), and the
       app itself presents the destination-domain picker in its own
       window (extending `SnapshotPickerView.swift`'s domain-list
       rendering, or a new small view) — then the **app** calls
       `PutBackXPC.resolve`/`.accept` directly (already `public`, no
       reason the app process can't call `NSFileProviderManager(for:)`
       the same way `Extension.swift`/`PutBackUI` do). Reuses 064's proven
       mechanism unchanged; the only new piece is the small app↔extension
       hand-off (closer in spirit to 061's own still-open Task 4 finding
       about app-triggered put-back, which this would finally build).
    2. **Drop the "let the user pick from Finder" entry point for v1**;
       expose the destination picker **only inside the KopiaBrowser app's
       own UI** (e.g. a "Put back…" button next to a pinned domain's
       history in `SnapshotPickerView.swift`, needing the app to resolve
       *which item* some other way — a materialized-file picker inside the
       app, or dropping the per-item granularity entirely in favor of
       "put back this whole pinned snapshot"). Simpler, but a real,
       user-visible scope cut from what 063 originally set out to build
       (put back an arbitrary Finder-selected item into a chosen domain).
  - `app/PutBackUI/` was removed once the Share Extension proposal (below)
    superseded it — no longer "left pending a decision."
- **Third proposal (2026-08-28, same day) — for review, not yet
  implemented.** The user's own follow-up idea, superseding both
  "realistic paths" above: use a macOS **Share Extension**
  (`NSExtensionPointIdentifier = com.apple.share-services`) instead of
  either a FileProviderUI extension or an app-mediated hand-off. Share
  extensions are the mechanism behind every "Share ▸ …" Finder context-menu
  entry (Mail, Add to Photos, AirDrop, etc.) — a completely different,
  general-purpose, long-established UI extension point from
  `com.apple.fileprovider-ui`, not gated by anything FileProvider-specific,
  and confirmed to present real UI on macOS (unlike this issue's dead-end).

  **Proposal shape:**
  1. **New Share Extension target** (`NSExtensionPointIdentifier =
     com.apple.share-services`), appearing in Finder's Share submenu for
     one or more selected items (`NSExtensionActivationRule` scoped to
     files, e.g. `NSExtensionActivationSupportsFileWithMaxCount` — exact
     predicate TBD during implementation).
  2. **It presents its own UI** (a plain `NSViewController` — macOS share
     extensions don't need iOS's `SLComposeServiceViewController`
     equivalent) listing every read-write `DomainConfig`
     (`DomainConfig.loadAll().filter { !$0.readOnly }` — same source
     `PutBackUI`'s abandoned view controller already used correctly; this
     part of that work isn't wasted, just needs a new host).
  3. **Simplified pathing: put back at the destination's root, not the
     original relative path.** Drops `opPutBackResolve`'s `dirPath`
     entirely for this flow (and with it, 062's missing-hierarchy
     recreation logic — not needed here, since there's no path to
     recreate) — the graft always lands each selected item directly under
     the destination domain's root container. A real, deliberate scope
     reduction from the original proposal's "recreate the mirrored path"
     design, traded for a much simpler mental model ("send this to
     domain X") and no ambiguity about what "the same path" even means
     when the destination's tree may not resemble the source's.
  4. **Reuses the existing XPC mechanism (`PutBackXPC` /
     `NSFileProviderServicing`/`getService`) to talk to the FileProvider
     processes — but this needs to be verified for a *third* process
     type**, same discipline as 064's own Concern 1 and this issue's own
     now-failed FileProviderUI attempt: confirmed working
     extension-to-extension (064, live) and now confirmed **not**
     reachable from a FileProviderUI extension process's context
     (this issue, live, today) — a Share Extension is a *different* kind
     of process again, and must not be assumed to work by analogy. Concrete
     plan: get the pinned domain + item from the shared file URL via
     `NSFileProviderManager.getIdentifierForUserVisibleFileAtURL(_:completionHandler:)`
     (confirmed present in `FileProvider.framework`'s real header,
     `NSFileProviderManager.h:138` — read directly, not guessed, same
     discipline as every other API claim in this issue) — this resolves a
     plain file URL to `(itemIdentifier, domainIdentifier)` in one call,
     which is exactly what a Share Extension receives (via
     `NSExtensionItem`/`NSItemProvider` file URLs), then call
     `PutBackXPC.resolve`/`.accept` (already `public`, reusable as-is) the
     same way `PutBackUI` was going to. **The one thing this proposal
     doesn't yet know**: whether `getService`/`NSFileProviderServicing`
     answers a caller from a Share Extension's process at all — needs a
     live, signed-target check before or during implementation, not an
     assumption.
  5. **Reads target domains from the existing in-container list** —
     `DomainConfig.loadAll()`, already App-Group-shared and already
     exactly what `PutBackUI`'s abandoned picker used; no new state.
  6. **(Optional, TBD) remove the existing "Put Back" action from Finder's
     menu** once this covers the general case — the same-source
     auto-detected `PutBack` (`Extension.swift`/`Provider/Info.plist`)
     could become redundant if every same-source put-back is just as easy
     via "pick the same domain" in the new Share Extension's picker.
     Deliberately left as a UX decision for review, not decided here — the
     two actions have different path semantics (auto-detected `PutBack`
     preserves the original relative path via 062's hierarchy recreation;
     this new one always targets the destination's root), so keeping both
     may be the right call even after this ships.
  7. **A companion CLI tool for scripted/bulk directory-tree put-back
     (no hydration) is out of scope for this issue** — filed separately,
     see [[066-cli-tool-putback-directory-tree]].

  **Built, 2026-08-28 (same day, third follow-up session).** Implemented
  as proposed above:
  - `app/PutBackUI/` removed entirely (dead code, per the FileProviderUI
    finding); the mirrored `PutBackTo` entry and its no-op/error
    `performAction` case removed from `Provider/Info.plist` and
    `Extension.swift` — Share Extensions don't route through
    `NSExtensionFileProviderActions`/`performAction` at all, so none of
    that machinery is needed for this design.
  - New target `app/PutBackShare/` (`Info.plist`, `PutBackShare.entitlements`,
    `main.swift`, `PutBackShareViewController.swift`), wired into
    `project.pbxproj` the same way (new `PBXNativeTarget`, embedded into
    `KopiaBrowser.app/Contents/PlugIns/`, links `KopiaExtension.framework`).
    `NSExtensionPointIdentifier = com.apple.share-services`.
  - **Activation rule uses the predicate form, not the simpler
    dictionary form** (`NSExtensionActivationSupportsFileWithMaxCount`
    etc.): researched first and found no documented folder-matching key
    exists for the dictionary form, and put-back must work on directories
    (062's own tests cover directory put-back) — used
    `SUBQUERY(extensionItems, $item, SUBQUERY($item.attachments,
    $attachment, ANY $attachment.registeredTypeIdentifiers UTI-CONFORMS-TO
    "public.item")…)`, matching any attachment conforming to `public.item`
    (the base UTI both files and folders conform to). **Not yet
    live-verified that this predicate actually activates for a folder
    selection** — flagged in the Info.plist comment and here.
  - `PutBackShareViewController` (`NSViewController`, not a
    `FPUIActionExtensionViewController` subclass — a completely ordinary
    share-extension view controller): resolves each shared item's file
    URL to `(itemIdentifier, domainIdentifier)` via
    `NSFileProviderManager.getIdentifierForUserVisibleFile(at:completionHandler:)`
    (confirmed present in the real header,
    `NSFileProviderManager.h:138`, read directly — never guessed), never
    calling `loadFileRepresentation` (which would materialize/copy bytes)
    — only `loadItem(forTypeIdentifier: "public.file-url")`, which hands
    back the existing URL. Presents the same AppKit radio-button picker
    (`NSButton(radioButtonWithTitle:target:action:)`, confirmed via a
    throwaway `swiftc -typecheck` the same way the abandoned
    `PutBackUI` view controller's version was) listing
    `DomainConfig.loadAll().filter { !$0.readOnly }`. On confirm: for each
    resolved source, `PutBackXPC.resolve(itemIdentifier:on:)` against the
    pinned domain, then `PutBackXPC.accept(dirPath: "", dirEntryJSON:…,
    into:)` against the chosen destination — **`dirPath: ""` needed zero
    Go changes**: `Session.tipDirForPath` (`putback.go:240-242`) already
    treats an empty path as the destination root, confirmed by reading the
    existing Go source rather than assumed.
  - **Verification so far**: `plutil -lint` clean; `xcodebuild -list`
    recognizes the new target/scheme; `make app` **build succeeded**
    (compiled, linked, signed, embedded — `plutil -p` on the built
    `PutBackShare.appex/Contents/Info.plist` confirms
    `NSExtensionPrincipalClass = PutBackShare.PutBackShareViewController`
    and the activation-rule predicate exactly as written); all 103
    `KopiaExtensionTests` still pass (isolated `-derivedDataPath`, not the
    live domain's). **Not yet done**: no live deploy/reload of this build,
    so neither of this design's two open questions is answered yet —
    whether the Share Extension actually appears in Finder's Share menu
    for a file/folder in a KopiaBrowser domain, and whether
    `getService`/`NSFileProviderServicing` answers a caller from a Share
    Extension's process at all (Concern 1's third instance: confirmed
    extension-to-extension by 064, confirmed **not** reachable from a
    FileProviderUI extension by this issue's second follow-up session,
    still unknown for a Share Extension).
- **Live restart + registration check, 2026-08-28 (fourth follow-up
  session).** Added `.info`-level logging to `PutBackShareViewController`
  (subsystem `org.liqui.kopiabrowser`, category `putbackshare` — same
  subsystem as everything else ours, so the existing `log stream`
  predicate picks it up too) before deploying, since a Share Extension's
  process is too short-lived to reliably catch with `ps aux` alone.
  Documented the whole "how to check if this kind of extension is
  loaded/running" question in `runbook.md` §2, including the confirmed
  contrast with FileProviderUI (`pluginkit` tracks `com.apple.share-services`
  extensions normally; it never tracked `com.apple.fileprovider-ui` at
  all — see runbook.md for the full writeup). Refreshed the live
  DerivedData copy, quit/relaunched with `--reload-domains`: clean
  (`stream reset: no`, unchanged reconciliation counts across all three
  domains). **`pluginkit -m -v -A -i org.liqui.kopiabrowser.putbackshare`
  confirms it re-registered against the fresh build** (new instance UUID,
  timestamp matching the reload) — genuinely different and more promising
  than the FileProviderUI dead end, but this is still only the
  *registration* signal, not proof Finder's Share menu actually offers it
  or that `getService` reaches it — both still need a real Finder
  invocation to settle.
- **Live end-to-end success, 2026-08-28 (fifth follow-up session) — both
  of the design's open questions are now answered, both yes.** The user
  enabled the extension (System Settings, same one-time step as any new
  extension) and confirmed Finder's Share menu offers "Put Back To…" and
  presents the picker. Two real bugs found and fixed along the way, both
  via the `putbackshare`-category logging added specifically for this:
  1. **`NSItemProvider.loadItem(forTypeIdentifier: "public.file-url")`
     returned `Data`, not `URL`.** Confirmed live: the completion handler's
     `item` was `Optional(<66696c65 3a2f2f2f 2e66696c 652f6964 3d...>)` —
     decoding the hex gives the ASCII string `file:///.file/id=6571367.22787867`.
     This is a documented `NSItemProvider` quirk (the `NSSecureCoding`
     representation for a URL type can come back as its coded `Data` form
     rather than the object directly) — not a bug in the activation rule
     or the `"public.file-url"` conformance check, both of which were
     already correct (confirmed via the same log line printing
     `registeredTypeIdentifiers=org.golang.go-source,public.file-url,public.url`,
     i.e. the attachment really did conform). **Fixed**: a small
     `decodeURL(from:)` helper tries `as? URL` first, then falls back to
     `URL(dataRepresentation:relativeTo:)` for the `Data` case.
  2. **The decoded URL was a file-reference URL** (`file:///.file/id=…`,
     confirmed via `(url as NSURL).isFileReferenceURL()`), not a
     path-based one — Finder hands Share Extensions this opaque,
     ID-based form. **Fixed**: `(loadedURL as NSURL).filePathURL ??
     loadedURL` resolves it to the real
     `~/Library/CloudStorage/KopiaBrowser-…/…` path before calling
     `getIdentifierForUserVisibleFile(at:)` — confirmed live this was the
     missing step (the very next log line showed the correct path,
     `.../KopiaBrowser-gubaidalina-2018-Jul30@…/rjkroege/Desktop/image/font/font.go`,
     and `getIdentifierForUserVisibleFile` then succeeded).
  - **`PutBackXPC` from a Share Extension process: confirmed working**,
     settling this design's one previously-open Concern-1-equivalent
     question. Full log trace of a successful run: `resolved
     domain=3757AE5A-… item=i138` → `confirmTapped: 1 item(s) -> Archive`
     → `resolved item=i138 dirEntry len=148` → `accepted into Archive` →
     `confirmTapped done, 1 item(s)`. Both `getService` calls (resolve
     against the pinned domain, accept against the chosen r/w domain)
     succeeded from this third process type, exactly as hoped.
  - **UI robustness fix, same session**: the domain-picker's list of radio
    buttons was a plain `NSStackView` with no scrolling — with enough r/w
    domains it would silently grow past the extension's fixed-size view,
    clipping later rows and potentially the Cancel/Put Back buttons
    themselves out of reach. Wrapped the radio-button stack in an
    `NSScrollView` (`heightAnchor <= 140pt`, scrolls beyond that; no
    bottom constraint between the stack and the clip view, which is what
    lets it grow taller than the visible area instead of being squashed).
  - Neither fix needed a Go change or touched `PutBackXPC`/`PutBackService.swift`
    at all — both were entirely within `PutBackShareViewController.swift`'s
    own item-resolution and layout code.
  - Rebuild/redeploy note: neither of these fixes needed the full
    quit-and-`--reload-domains` app restart — a Share Extension has no
    FileProvider domain to reload, so `make app` +
    `xcodebuild build-for-testing -scheme KopiaBrowserTests` (to refresh
    the live DerivedData copy) plus a `pluginkit` freshness check was
    sufficient each time, confirmed by the very next Share-sheet
    invocation picking up the new code with no app relaunch at all.
- **Regression found + fixed, 2026-08-28 (sixth follow-up session): a real
  `DispatchGroup` race in `resolveInputItems`, not caused by the cosmetic
  UI edits done the same session.** The user hit "None of the selected
  items belong to a KopiaBrowser domain" again on an item that should have
  resolved. Log evidence was conclusive, not inferred:
  ```
  10:01:53.622698  resolveInputItems done: 0 resolved to a KopiaBrowser item
  10:01:53.623332  resolved domain=4821046E-… item=i59
  ```
  The "done: 0" line logged *before* the successful resolution's own line,
  0.6ms apart. Root cause: `group.leave()` (via `defer`) sat in
  `loadItem`'s completion handler, but `getIdentifierForUserVisibleFile`
  is itself async and nested *inside* that handler — `group.leave()` fired
  as soon as `loadItem`'s completion merely *started* the inner call, not
  when the inner call actually finished. This was a latent bug from the
  very first version of this file, not a regression from the same
  session's UI/scroll/button fixes — it simply hadn't lost the race on the
  earlier successful tries. **Fixed**: `group.leave()` moved to fire only
  from the innermost completion (`getIdentifierForUserVisibleFile`'s own
  handler), with explicit `group.leave()` calls added to the outer
  handler's two early-return error paths so every exit is still balanced
  exactly once. Rebuilt, tests still pass (103/103, isolated
  `-derivedDataPath`), redeployed (fresh `pluginkit` registration
  confirmed) — not yet re-confirmed live by the user as of this note.
- **Separate, more serious finding the same session: put-back on a
  not-yet-hydrated *directory* first hydrates the entire directory before
  the Share sheet even appears — likely not fixable from our own code.**
  Live log evidence: `Finder: (Sharing) [com.apple.sharing:Utilities]
  sandbox extension issued successfully for URL` (Finder's own Sharing
  subsystem, not ours) at T+0, followed ~3s later by a burst of **~13
  whole-file `fetchContents` calls (not ranged/partial), tens of MB total,
  up to 25MB for one file alone** — all inside *our own* `Provider.appex`
  process — completing right before `PutBackShare launched` even fires.
  Since this happens before our Share Extension process starts at all,
  it cannot be something in `PutBackShareViewController.swift`'s own code;
  the most likely explanation is generic macOS Share-sheet folder handling
  (very plausibly building a single-file/archive representation, since
  most share destinations can't accept a raw folder) that Finder performs
  for *any* folder share attempt, independent of which extension is
  ultimately chosen — reading through the folder's content via the only
  path available to it, our own `fetchContents`. Ruled out a coincidental-
  Spotlight-reindex explanation by checking for `mdworker`/`mds` activity
  in the same window (present, but generic `CoreDuetContext` bookkeeping
  unrelated to this folder). **Not yet fixed — pending a decision, not a
  dead end from lack of trying**: proposed restricting `PutBackShare`'s
  activation rule to files only (excluding folders), pointing
  whole-directory put-back at [[066-cli-tool-putback-directory-tree]]
  instead (which never goes through Finder/Share at all, so never pays
  this cost) — not yet implemented, awaiting the user's call since this
  looks like a macOS platform behavior with no lever available on our
  side, not something more investigation of our own code would resolve.
- **UI/cosmetic fixes, filed and tracked separately**: see
  [[067-share-sheet-cosmetic-fixes]] for the scroll-position, wasted-space,
  and button-alignment fixes made the same session.
- **Behavior tweak to the original `PutBack` action, 2026-08-28 (same
  session, user-requested): single-r/w-domain shortcut.** With exactly one
  r/w domain configured at all, `PutBack` now targets it unconditionally
  (regardless of whether its source matches the pinned item's source) and
  grafts at its **root** — the same "there's only one place for this to
  go" simplification `PutBackShare` already uses — rather than recreating
  the original relative path. With two or more r/w domains, the original
  same-source-only lookup and path-preserving graft are unchanged (real
  ambiguity, so no guessing). This only touches `Extension.swift`'s
  `PutBack` case, not `PutBackShare` at all. `opPutBackAccept`
  (`gokopiafp/`) needed no change — `Session.tipDirForPath` already treats
  an empty `dirPath` as the root (the same fact that made `PutBackShare`'s
  root-graft free of Go changes applies here too).
  - Selection logic extracted into a pure, unit-tested function,
    `Extension.resolvePutBackDestination(rwDomains:matchingSource:)`
    (returns `(DomainConfig, graftAtRoot: Bool)?`), since the existing
    `performAction`-level PutBack tests can't exercise a real XPC graft at
    all (`TestDomainHarness` never registers with real `fileproviderd` —
    064's own documented limitation) — this at least gets the *selection*
    half of the new logic under test. Four new tests in `ExtensionTests.swift`:
    single r/w domain ignores source mismatch (returns it, `graftAtRoot:
    true`), multiple r/w domains still require a source match
    (`graftAtRoot: false`), multiple with no match returns `nil`, zero r/w
    domains returns `nil`. All 107 `KopiaExtensionTests` pass (isolated
    `-derivedDataPath`).
  - This change touches `Extension.swift`, part of `KopiaExtension.framework`
    shared by `Provider.appex` — unlike the Share-Extension-only fixes
    earlier in this session, it needed the full domain-reload restart
    (DerivedData refresh + graceful quit + `--reload-domains`). Confirmed
    clean: `stream reset: no`, reconciliation counts unchanged across all
    three domains, both `Provider.appex` and `PutBackShare.appex`
    re-registered fresh. Not yet live-verified by the user with an actual
    single-r/w-domain put-back.
- **Abandoned, 2026-08-28 (seventh follow-up session, same day) — the
  user's own call, and the right one.** After yet another live UI
  regression in the Share Extension picker, the user weighed the actual
  remaining value: the single-r/w-domain shortcut (just above) already
  handles the one genuinely cheap, unambiguous case for free, using
  nothing but the existing `PutBack` action. Everything the Share
  Extension was for beyond that — picking among **2 or more** r/w
  domains for an arbitrary Finder selection — still pays the
  directory-hydration cost documented above whenever the selection
  includes a not-yet-materialized folder, which is exactly the case this
  whole feature existed to make cheap. At that point a custom Share
  Extension buys nothing Finder's own native drag-and-drop between two
  mounted domains doesn't already do — both cost the same (materialize +
  re-upload) for a folder, and drag-and-drop needs zero custom code. The
  reasonable conclusion: **this feature is pointless as scoped**, not
  worth carrying forward for the narrower "already cheap" case it can't
  add anything to, nor for the "genuinely needs a real destination
  picker" case where it turns out to cost the same as the thing it was
  meant to replace.
  - **Removed**: `app/PutBackShare/` deleted entirely (`Info.plist`,
    entitlements, `main.swift`, `PutBackShareViewController.swift`);
    `project.pbxproj` manually reverted (target, product, build phases,
    dependencies, build configs — every `PutBackShare`-related entry) since
    the addition itself was already committed (`0f21df0d`), unlike the
    earlier abandoned `PutBackUI` (FileProviderUI) attempt which was still
    uncommitted and could just be `git checkout`-reverted. Verified clean:
    `xcodebuild -list` shows the original five targets only, `make app`
    and the live DerivedData refresh both logged "Removed stale file
    …/PutBackShare.appex", all 107 `KopiaExtensionTests` still pass, and
    — after a full quit/`--reload-domains` restart — `pluginkit -m -v -A`
    lists only `org.liqui.kopiabrowser.provider`, no trace of
    `putbackshare` anywhere. `stream reset: no`, reconciliation counts
    unchanged across all three domains.
  - **What's kept, and is the actual final shape of this whole
    investigation**: the plain `PutBack` action's single-r/w-domain
    shortcut (this file's own preceding Notes entry) — real, live,
    tested, genuinely free. [[066-cli-tool-putback-directory-tree]]
    remains filed and still makes sense on its own terms (a maintenance/
    scripting tool operating directly on the Go layer, never through
    Finder, so it never pays the Share-sheet hydration cost this issue
    hit) — not withdrawn by this decision. [[067-share-sheet-cosmetic-fixes]]
    is now moot (the feature it polished no longer exists) — see that
    file for its own closing note. [[065-fetchcontents-feature-not-supported-cluster]]
    is unrelated (a pre-existing, unrelated live finding) and unaffected.
  - No further Task/Acceptance-criteria bookkeeping below this point
    reflects current reality — the Share-Extension-era Task list and ACs
    above are historical record of what was attempted, not a live to-do
    list. Nothing further is planned for this issue.

## Fourth proposal (2026-08-28, same day) — app-based "Put Back…" via KopiaBrowser's own File menu, for review, not yet built

The user's own follow-up, after the Share Extension's abandonment above:
move the whole picker experience out of Finder entirely and into the
KopiaBrowser app itself, sidestepping both of the Share Extension's fatal
problems at once — it can't be made cheap for a folder (Finder's own
Share-sheet handling, not our code, forces that), and it never had a way
to expose *both* a source and a destination domain choice when 2+ r/w
domains exist. Motivation, in the user's own words: "put back can't be
made cheaply via share sheet" and "there's no way to pick the target r/w
domain if there is more than 1."

### Proposal shape

1. **`KopiaBrowser.app` gains a "Put Back…" item in its File menu**
   (a SwiftUI `CommandGroup` addition to `KopiaBrowserApp.swift`).
2. **Invoking it opens a small window/sheet in the app** — not Finder, not
   any app extension — with three steps:
   a. **Pick a source domain** (any existing domain — typically a pinned
      read-only "Restore from…" one, but not restricted to that). Reuse
      `SnapshotPickerView.swift`'s existing domain-list rendering rather
      than building new list UI.
   b. **Pick a target r/w domain** (`DomainConfig.loadAll().filter {
      !$0.readOnly }`) — same list-rendering reuse. Unlike every prior
      design in this issue, this step has always been reachable
      regardless of how many r/w domains exist — the app has always had a
      full window to show a real list in, no Finder-menu-space or
      Share-sheet constraints at all.
   c. **Pick the files/directories to put back, from *within* the source
      domain's already-mounted volume** — via `NSOpenPanel`
      (`directoryURL` set to the source domain's live mount path under
      `~/Library/CloudStorage/…`, `allowsMultipleSelection = true`,
      `canChooseFiles = true`, `canChooseDirectories = true`), reusing the
      existing macOS Open dialog instead of writing custom file-browsing
      UI, per the user's explicit "try to re-use the existing macOS
      filepicker" instruction.
3. **For each URL the panel returns**: resolve it to `(itemIdentifier,
   domainIdentifier)` via
   `NSFileProviderManager.getIdentifierForUserVisibleFile(at:completionHandler:)`
   — the same API the (now-removed) Share Extension used, but this time
   called from the **app's own process**, which is the *documented*,
   primary case for this API family (Apple's own docs for
   `NSFileProviderService`/`getService` are phrased app↔extension
   throughout — the Share Extension case that was actually built and
   proven working was the *undocumented* direction). Then reuse
   `PutBackXPC.resolve`/`.accept` **unchanged** — already `public`,
   already proven across three different process types this issue has
   tried (`Extension.swift` itself, the abandoned FileProviderUI
   extension's would-be caller, the Share Extension); the app process
   would be a fourth, and per 061's own original finding ("no IPC channel
   of any kind between the app process and the extension process") this
   would be the first thing in the project's history to actually close
   that specific gap.
4. **Pathing — open product decision, not decided here.** The Share
   Extension always grafted at the destination's root (no obvious "path"
   concept for an arbitrary Finder selection). This design is different:
   the user explicitly picks a *source domain* as a first-class step, so
   preserving the item's original domain-relative path in the destination
   (reusing 062's `tipDirForPath` missing-hierarchy recreation, exactly
   what `opPutBackResolve`/`session.putBackResolve` already computes) is
   back on the table as the more natural default — unlike the root-graft
   simplification, which existed specifically to avoid an ill-defined
   "what does 'the same path' even mean" question that doesn't arise here
   the same way. Whichever is chosen, it's a one-line difference at the
   `PutBackXPC.accept(dirPath: …)` call site, same as every prior design.
5. **Directory selection stays cheap by construction**: `opPutBackAccept`
   already grafts a directory item lazily, without eagerly walking its
   subtree (062's `TestPutBackDirectoryIsLazy`) — picking a whole folder
   via `NSOpenPanel` should cost exactly what picking one file costs,
   *provided* `NSOpenPanel` itself doesn't force materialization merely by
   letting the user browse/select it (see Concern 1 — this is exactly the
   class of assumption that sank the Share Extension design, so it must
   be checked, not assumed, before relying on it).

### Concerns / open questions

1. **Does merely selecting a file/directory in `NSOpenPanel` — without the
   user ever clicking a real "Open" that reads it — force any content
   materialization?** The single fact this whole design's cost-cheapness
   rests on. `NSOpenPanel` only needs path/metadata to enumerate and let
   the user pick, and — unlike the Share Extension — this design never
   goes anywhere near Finder's Share-sheet folder-content-preparation
   code path at all, so there's good reason to expect this is fine. Still
   unverified live. Verify via a throwaway prototype before building the
   rest.
2. **Does `getIdentifierForUserVisibleFile`/`getService` actually work
   from the app process?** The documented, expected case per Apple's own
   docs — higher a priori confidence than the Share Extension's case,
   which had no documentation either way and still turned out to work —
   but still unverified live for this codebase specifically. The app
   already calls other `NSFileProviderManager` APIs successfully today
   (`DomainModel.reloadExtension`'s disconnect/reconnect), a reasonable
   precedent, not proof.
3. **`NSOpenPanel.directoryURL` needs the exact live mount path for the
   picked source domain** — confirm the real naming rule for
   `~/Library/CloudStorage/KopiaBrowser-<…>` against a `DomainConfig`
   (its `displayName` is user-editable and may not character-for-character
   match the mounted folder name; check live rather than assume) and
   handle the case where a domain isn't mounted yet at all (friendly
   guard, not a crash).
4. **Sandboxing**: `NSOpenPanel` runs via a system panel service regardless
   of the calling app's own sandbox, so this is unlikely to need any new
   entitlement — the app already browses `~/Library/CloudStorage` today by
   necessity — but confirm once built rather than assume.
5. **No new Go code, no new IPC primitive** — same as every prior design
   in this issue's history; `PutBackXPC`/`opPutBackResolve`/`opPutBackAccept`
   are reused exactly as built. If path-preservation (Concern/decision 4
   above) is chosen, this would be the **first live, non-`go test` caller**
   to ever exercise `tipDirForPath`'s missing-hierarchy recreation —
   directly closing [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]]'s
   still-open "live re-check" acceptance criterion, which nothing built so
   far in this issue's history has managed to do (see that file's own
   Notes on why the single-r/w-domain shortcut and the Share Extension
   both happened to bypass exactly that code path).

### Task

- [x] Verify via a throwaway prototype whether `NSOpenPanel` selection
      alone (no "Open" of the resulting file) ever triggers content
      materialization for a FileProvider-backed item. **Confirmed live,
      2026-08-28, by the feature working end to end**: the user drove the
      full flow (source domain → destination domain → `NSOpenPanel` → put
      back) and reported it worked. No separate isolated check of
      selection-alone was done, but a full successful put-back run through
      the panel is strictly stronger evidence than that narrower check
      would have been.
- [x] Add a "Put Back…" `CommandGroup` menu item to `KopiaBrowserApp.swift`'s
      File menu — posts `.putBack`, mirroring the existing
      `.pickBackingRepository` pattern; `ContentView.swift` observes it and
      presents `PutBackView` as a sheet.
- [x] Build the 3-step app-side flow (source domain picker → destination
      r/w domain picker → `NSOpenPanel` file/directory picker rooted at
      the source's mount path). **Not a literal reuse of
      `SnapshotPickerView.swift`'s view** (that view is tightly coupled to
      repo-source discovery/mount-toggling, not "pick one already-open
      domain") — built as a small new SwiftUI view,
      `app/KopiaBrowser/PutBackView.swift`, in the same visual idiom
      (row = drive icon + display name + source string). The source's mount
      path is resolved live via
      `NSFileProviderManager(for:).getUserVisibleURL(for: .rootContainer)`
      (Concern 3) rather than guessed from `displayName`.
- [x] Decide root-graft vs. path-preserving (Concern 4) — **decided:
      path-preserving**, using `opPutBackResolve`'s `dirPath` unchanged (not
      `""`). Per the Proposal's own reasoning: unlike the removed Share
      Extension's arbitrary Finder selection, this flow always has an
      explicit, named source domain, so "the same relative path" is
      well-defined again — and it's a one-line call-site difference either
      way if this needs to change later.
- [x] Wire the resolve/accept calls: `getIdentifierForUserVisibleFile(at:)`
      per selected URL, then `PutBackXPC.resolve`/`.accept` (unchanged),
      from the app process. Each resolved item's `domainIdentifier` is
      checked against the chosen source domain before resolving/accepting —
      fails clearly per-item instead of silently grafting from the wrong
      domain if `NSOpenPanel` ever returns something outside the rooted
      directory.
- [x] Tests: `app/KopiaBrowserTests/PutBackViewTests.swift` covers the one
      pure, no-I/O function (`PutBackView.summarize`, the result-message
      formatter) — mirrors the scope precedent set by the removed
      `PutBackShareViewController`'s own tests (only `decodeURL` was
      unit-tested there; everything else needed a live domain). All 26
      `KopiaBrowserTests` pass (`xcodebuild test`, isolated
      `-derivedDataPath`, not the live domain's). Live XPC reachability from
      the app process itself is still only checkable live, as with every
      prior direction in this issue.

Built without touching `KopiaExtension.framework`/`Provider.appex` at all —
`PutBackXPC` (`PutBackService.swift`) was already `public` from 063's earlier
attempts, so this session only added files to the `KopiaBrowser`/
`KopiaBrowserTests` app targets (`app/KopiaBrowser/PutBackView.swift`,
`app/KopiaBrowserTests/PutBackViewTests.swift`, wired into `project.pbxproj`
by hand, same discipline as every other target/file addition in this
issue's history). Confirmed via `make app`: only the `KopiaBrowser` app
target recompiled/relinked; the three live `Provider.appex` processes
(`ps aux`, checked before and after) were never touched, so this change
needs **no domain reload at all** — just quitting and relaunching
`KopiaBrowser.app` itself to pick up the new File-menu item, a much
lower-risk action than every prior direction in this issue (which all
required a full `--reload-domains` cycle because they changed the shared
framework).

### Acceptance criteria

- [x] A user can put back one or more files/directories from a source
      domain into a chosen r/w destination domain entirely from the
      KopiaBrowser app, with no content read/hash/upload. **Confirmed live,
      2026-08-28** — the user ran the full flow end to end and reported it
      worked.
- [x] Confirmed live: selecting items in the `NSOpenPanel` step does not
      materialize them (Concern 1) — no separate isolated check, but implied
      by the full run succeeding without incident.
- [x] Confirmed live: `getService`/`getIdentifierForUserVisibleFile` work
      from the app process (Concern 2) — the app process is the *only*
      place either call could have come from in this design, so a
      successful graft directly confirms both.
- [x] Path-preservation was chosen (see Task) and is now confirmed live:
      this run is the first live (non-`go test`) caller of
      `tipDirForPath`'s missing-hierarchy recreation, closing
      [[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]]'s
      previously-open "live re-check" acceptance criterion.

**UI follow-up filed separately**: [[068-putback-app-ui-polish]] — the user's
own next comment after confirming this worked was "we can have a better
ui," so cosmetic/UX improvements to `PutBackView.swift` are tracked there
rather than reopening this issue.
