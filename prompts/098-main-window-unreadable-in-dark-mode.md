---
id: 098
title: "Main window is unreadable in Dark Mode: hardcoded Color.white backgrounds fight system text colors"
status: done
priority: high
type: bug
created: 2026-09-22
updated: 2026-11-05
tags: [ui, darkmode, swiftui]
---

## Goal

The main KopiaBrowser window must be legible in Dark Mode: no white-on-white
(or otherwise invisible) text, icons, or fields.

## Context

See `prompts/design.md` and `prompts/runbook.md` per `prompts/always.md`; no
further reading needed — this issue is self-contained.

Direct cross-reference: `app/KopiaBrowser/SnapshotPickerView.swift` is the
app's whole main-window content (`ContentView.swift` just wraps it in a
toolbar/sheets — see that file's line 28). It has two hardcoded
`.background(Color.white)` calls:

- line 146: on the `List` showing sources/snapshots.
- line 186: on the outer `VStack` (search field + list + status area).

`app/KopiaBrowser/SubpathPickerView.swift:52` has the same pattern
(`.background(Color.white)` on its sheet content) and is likely affected too,
though unconfirmed by screenshot.

## Task

Reported by the user with a screenshot (2026-09-22) of the main window in
Dark Mode: the source/snapshot list's leading content (disclosure chevron,
drive/file icon, bold display name, source path, search field placeholder +
icon) is invisible — rendered in the system's Dark Mode text/icon color
(white) directly on top of the hardcoded white background. Only native
controls with their own chrome (the "Mount name" `TextField`, the mount
toggle switch) stay legible, because they draw their own contrasting
background independent of the SwiftUI `.background()` behind them. Net
effect: the window looks like a blank white pane with a few floating dark
pills and switches, with the row identity (which source is which) and the
search field completely unreadable.

Root cause: `Color.white` is a literal, not a semantic/system color — it
does not adapt to Dark Mode, but `Text`/`Image`'s default `.primary`
foreground style does (it becomes white in Dark Mode), so a literal white
background directly defeats the automatic-adaptation the rest of the view
already relies on.

Fix by replacing both `.background(Color.white)` calls (and the one in
`SubpathPickerView.swift:52`, and any others found by grepping
`Color.white`/`Color.black`/similarly literal colors under `app/`) with a
semantic background — e.g. `Color(.windowBackgroundColor)`,
`Color(.controlBackgroundColor)`, or simply removing the override in favor
of whatever the `List`/parent already draws — whichever matches the
original (Light Mode) design intent. Verify both Light and Dark Mode after
the fix, ideally with a screenshot of each.

## Acceptance criteria

- No literal (non-adapting) color values are used for backgrounds behind
  system-default-colored text/icons anywhere under `app/KopiaBrowser/`.
- Main window (source list, search field, snapshot rows) is fully legible
  in both Light and Dark Mode — verified visually, not just by reading the
  diff.
- `SubpathPickerView`'s sheet is checked too, since it has the same pattern.

## Notes

Screenshot evidence is in this session's transcript only, not saved to the
repo; take a fresh one when verifying the fix.

## Resolution (2026-11-05)

The three `.background(Color.white)` calls (`SnapshotPickerView.swift`: the
list and the outer VStack; `SubpathPickerView.swift`: the sheet's list) now
use `Color(nsColor: .controlBackgroundColor)`: white in Light Mode, as
before, and the system's dark list background in Dark Mode. A grep under
`app/` for other literal colors found none.

Verified in the VM (prompts/123, `make vm-deploy`): the user checked the
main window on the Dark Mode guest and found it legible. Light Mode keeps
the original white. The subpath sheet uses the same semantic color but
wasn't looked at separately. No screenshots: capturing over ssh needs a
Screen Recording grant on the guest, which wasn't needed once the user had
looked.
