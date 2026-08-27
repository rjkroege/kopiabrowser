---
id: 063
title: "UI for put-back to a chosen destination domain, not just the auto-detected same-source sibling"
status: backlog
priority: medium
type: feature
created: 2026-08-27
updated: 2026-08-27
tags: [putback, cross-domain, ui, send-extension, domain-model]
---

## Goal

Today's "Put Back" action (`prompts/054`) only ever targets the one
read-write domain sharing the source item's own source string
(`Manager.readWriteSibling`, `gokopiafp/session/putback.go:179-190`) —
there is no UI path to put an item back into a *different* domain the user
picks. Give the user a way to choose the destination explicitly.

## Context

Read [[054-ondemand-readonly-snapshot-mount-replaces-snapshots-subtree]]'s
Task item 4 (cross-domain put-back design) and
[[062-fix-putback-missing-path-hierarchy-and-sibling-not-open-error]] (the
two live bugs found in the existing same-source path — fix those first;
this issue is purely about the *additional*, currently-nonexistent,
pick-a-destination path and shouldn't be picked up before 062 lands, since
it builds on the same `opPutBack` machinery). Read `prompts/design.md` §3
(architecture) for the app/extension boundary this proposal's "stay cheap"
requirement depends on.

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

## Proposal: a "send" extension (NSFileProviderCustomAction-style),
implemented in KopiaBrowser, that lists destination *domains* not paths

Rather than building a full Finder-native destination-folder picker (which
would force materializing/browsing into an arbitrary destination path — the
exact per-byte-download cost put-back exists to avoid), scope the picker to
**domains**, not arbitrary paths within them, the same granularity
`readWriteSibling` already uses:

1. A new custom action (e.g.
   `org.liqui.kopiabrowser.action.PutBackTo`) alongside the existing
   `PutBack` (`Extension.swift:444-503`), invoked from the same Finder
   context menu, opens a small KopiaBrowser-owned picker UI (an app
   extension window/panel, not a Finder Open/Save panel) listing every
   currently-known read-write `DomainConfig` (`DomainConfig.loadAll()`,
   filtered `!readOnly`), independent of the source item's own source
   string.
2. The user picks one destination domain (and, unavoidably, still needs
   *some* destination path within it — default to mirroring the source
   item's relative path, same as today's auto-detected case, with a way to
   edit it before confirming; this reuses `tipDirForPath`'s
   recreate-missing-hierarchy behavior from 062 as-is).
3. The picker calls a variant of `history.putback` that takes an explicit
   destination handle/domain identifier instead of resolving one via
   `readWriteSibling` — e.g. `history.putbackTo` with a `destHandle` (or
   `destSource`) arg, sharing all of `opPutBack`'s graft logic
   (`putback.go:90-143`) after the sibling-resolution step, which becomes
   "use the caller-supplied handle" instead of "look one up by source
   equality."
4. Because the destination is still resolved to an *already-open* Go
   session on the *same Manager* (same process, prompts/060's finding that
   one `Provider.appex` process hosts every domain's `Extension`), this
   stays exactly as cheap as today's same-source put-back — no new content
   read/hash/upload, no separate process hop, just a different lookup for
   which sibling session to graft into. "Going through an app extension"
   here means the destination-picker UI, not a new process boundary; the
   actual graft still happens in-process via the existing Go store
   reference mechanism.

## Task

- [ ] Design the destination-picker UI (likely a small SwiftUI sheet
      presented from the custom action, listing r/w `DomainConfig` entries —
      could piggyback on `SnapshotPickerView.swift`'s existing domain-list
      rendering rather than building new list UI from scratch).
- [ ] Add `history.putbackTo` (or extend `history.putback`'s args with an
      optional explicit destination) in `gokopiafp/session/putback.go`,
      factoring `opPutBack`'s post-sibling-resolution logic so both entry
      points share it.
- [ ] Wire the new custom action in `Extension.swift` and its Finder
      context-menu registration (wherever `PutBack`'s is declared today).
- [ ] Decide UX for the destination-path-within-domain step (task 2 above):
      default-to-mirrored-path-with-edit vs. always prompting — needs a
      product decision, not just an implementation choice.
- [ ] Tests: a Go-level test that `history.putbackTo` grafts into an
      explicitly named destination session regardless of source-string
      match (proving it's no longer gated on `readWriteSibling`'s equality
      check), plus the existing same-source tests continuing to pass
      unchanged for the original `history.putback` entry point.

## Acceptance criteria

- [ ] A user can put an item back into a read-write domain that does
      *not* share the source pinned domain's source string, via a
      KopiaBrowser-presented picker, without materializing/downloading the
      item's content (verified the same way 054's original AC verified
      clean-reuse: `CleanReuses > 0`/no dirty or clean file opens on the
      destination's next snapshot).
- [ ] The existing same-source auto-detected put-back path (`PutBack`
      action, `history.putback`) is unchanged and still works after this
      lands — this is a new, additional path, not a replacement.
- [ ] Missing-path-hierarchy recreation and the sibling-not-open error
      handling from 062 both apply identically to the new
      explicit-destination path (no separate/duplicated bug surface).

## Notes

- Deliberately scoped to picking a *domain*, not an arbitrary destination
  path via a native Save panel — a native panel would reintroduce the
  materialize-then-reupload cost this whole feature exists to avoid, since
  the system has no way to hand back "a path inside domain X" without the
  extension having already answered `fetchContents` for something along the
  way in the general case.
- This is intentionally filed as a separate, lower-priority feature from
  062's bug fixes — it depends on 062's `opPutBack` machinery being correct
  first, and is new scope (a UI affordance that doesn't exist today at all),
  not a fix to something broken.
