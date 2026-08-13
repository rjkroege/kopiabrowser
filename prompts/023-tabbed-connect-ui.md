---
id: 023
title: "Tabbed connect UI (token tab default)"
status: done
priority: low
type: feature
created: 2026-07-13
updated: 2026-08-12
tags: [finder-ux, connect-ui, swiftui]
---

## Goal

Replace the stacked creation `Section`s in `ContentView` with a `TabView` so
the three mutually-exclusive ways to attach a repository are tabs, with
"Paste a connection token" as the default (first, selected) tab.

## Context

Part of the P0–P4 Finder-UX follow-up phase (see
[[020-finder-remove-download]] for the shared preamble). Original layout:
`ContentView`'s `Form` had, top to bottom: filesystem create-new,
use-existing-config, paste-token, add-domain, then the Domains list and
status line.

## Task

**Decided: all four creation sections become tabs**, ordered Token
(default) · Existing config · New filesystem repo · Add domain. The
Domains list and status line stay always-visible below the `TabView` —
verified present in `app/KopiaBrowser/ContentView.swift` (`TabView(selection:
$selectedTab)`). The Add domain tab is inert (with a hint) until a repo is
attached; the `.alert("Switch repository?", …)` gate stays view-level,
firing regardless of which tab initiated the import; token-field security
behavior (`SecureField`, the "Run kopia repository status -st" caption,
`tokenText = ""` clear on submit) preserved verbatim.

## Acceptance criteria

- App launches with the Token tab selected.
- Switching among the four tabs shows the correct form; each attach path
  works end-to-end and still triggers the switch-confirmation when a repo
  is already attached.
- The Add domain tab is inert (with a hint) until a repo is attached.
- The Domains list and status remain visible without tab-switching.

## Notes

Verified via code inspection (`TabView` present, wired to `selectedTab`
state). Full interactive UI walkthrough against a live app was not
independently re-run as part of this rewrite.
