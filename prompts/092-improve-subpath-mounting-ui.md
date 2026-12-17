---
id: 092
title: "Improve the sub-path mounting UI: picker discoverability, disjointness feedback, and removal confirmation"
status: backlog
priority: low
type: refactor
created: 2026-09-16
updated: 2026-11-12
tags: [ui, domain-model, sub-path-mount]
---

## Session handoff, 2026-09-16 (read this first if resuming after a restart)

> **Superseded 2026-09-19:** everything listed below as uncommitted is now
> committed (`1592c656`, "092: fix subpath rebase/commit nesting…"), the deployment
> gap it describes was closed on 2026-09-18, and the current restart/install
> instructions are in [[013-release-target-keychain-icloud-auth]]'s "Session
> handoff, 2026-09-19". Kept below as history.

Written immediately before a deliberate assistant restart (the user's own
words: "restart you to acquire updates"), so a fresh session has exact
state instead of reconstructing it. **This issue's own body (below the
handoff) is untouched design work** — nothing implemented yet.

**Branch**: `evict-hierarchy-proposal`, still not merged to `main`, and —
important — **nothing from the previous session is committed yet**.
`git status --short` at handoff time shows exactly 15 modified files and 4
new ones:

```
 M app/KopiaBrowser.xcodeproj/project.pbxproj
 M app/KopiaBrowser/DomainModel.swift
 M app/KopiaBrowser/KopiaBrowserApp.swift
 M app/KopiaBrowser/SnapshotPickerView.swift
 M app/KopiaBrowserTests/DomainModelTests.swift
 M app/KopiaExtension/DomainSession.swift
 M app/KopiaExtension/KopiaFFI.swift
 M app/KopiaExtensionTests/SharedConstantsTests.swift
 M app/Shared/SharedConstants.swift
 M gokopiafp/createsnapshot.go
 M gokopiafp/overlay.go
 M gokopiafp/session/ops.go
 M gokopiafp/session/session.go
 M prompts/083-domain-slicing-ui-and-system-support.md
 M prompts/091-subpath-domain-mounts-disjoint-slices-shallow-placeholder.md
?? app/KopiaBrowser/SubpathPickerView.swift
?? gokopiafp/subpath.go
?? gokopiafp/subpath_splice_test.go
?? prompts/092-improve-subpath-mounting-ui.md
```

All of it is 091's full implementation plus this issue's own filing. A
fresh session should run `git status`/`git diff` first and decide whether
to commit before starting new work — not done as part of this handoff,
since the user didn't ask for it.

**091 is closed** (`status: done`, 2026-09-16 — see that file). It was
implemented, redeployed, and live-verified the same session: two real
disjoint subpath domains (`lifestages`, `moviez`) are mounted right now
from `rjkroege@adaskin:/a`, each confirmed to get its own `Provider.appex`
process. A real bug was found and fixed live in the same pass —
`removeDomain` never deleted a domain's on-disk state (a 38GB orphan from
the old full-source "a" domain) — fixed via `Shared.removeStateDir`.

**Live deployment state at handoff — read carefully, this is a real gap**:
the fix above is **not yet live**. `app/build/Debug/KopiaBrowser.app`'s
binary was last built at 14:56 on 2026-09-15; `SharedConstants.swift`
(which contains `removeStateDir`) was edited at 15:23, *after* that build.
The two live subpath domains are currently being served by `Provider.appex`
copies under `~/Library/Developer/Xcode/DerivedData/KopiaBrowser-*/...`
(from later `make test-swift-app`/`make test-swift` runs, which do postdate
the fix) — not from `app/build/Debug`. This is the same competing-
registration ambiguity documented in the kopiabrowser-deployment skill's
rule 6, still unresolved from earlier in the session. **Before trusting a
live domain removal to actually clean up state, rebuild `app/build/Debug`
(`make app`) and confirm via `ps aux | grep Provider.appex` which copy is
actually serving before testing** — don't assume the fix is live just
because the source has it.

**Known unrelated pre-existing test failure**: `EnumeratorTests.
testWorkingSetEnumeratorEnumerateChangesHonorsSmallSuggestedBatchSize`
fails even in isolation (`xcodebuild test -only-testing:...`) on this
branch, untouched by any of 091's changes. Filed 2026-09-19 as
[[094-enumeratorTests-working-set-batch-size-test-fails]]. (Also filed
then: [[093-go-fixture-count-tests-broken-by-swift-tests-writing-snapshots]],
three Go tests failing on the shared fixture repo.)

**091's own still-open follow-up** (not blocking, tracked in 091's own
closing note): Task 8's `reconciliation_table`-size measurement via 080's
SQL technique, and confirming an independent reader (bare `kopia` CLI or
`kopiaserver`) sees the merged tree after both live subpath domains commit.

## Goal

091 shipped the *mechanism* for sub-path domain mounts — a working
picker, disjointness enforcement, shared-lineage commits — but building
and live-using it in one session surfaced several UI rough edges that
were reasonable to defer while proving the mechanism itself, and are now
worth a dedicated pass. This issue is that pass: pure UI/UX polish on top
of an already-working, already-shipped feature, not new mechanism.

## Context

Found directly while implementing and then actually using 091's
`SubpathPickerView.swift`/`SnapshotPickerView.swift` changes in the same
session — not speculative, each point below reflects a real interaction
that felt rough:

- **No indication, while browsing, of which directories are already
  claimed.** Disjointness (`DomainModel.canMountSubpath`) is only
  evaluated *after* a directory is selected — the picker shows an inline
  rejection message at that point (091's own Task 3/5 requirement), but a
  user browsing a source with several existing slices gets no earlier
  signal ("this directory or one of its ancestors is already sliced")
  while still expanding the tree.
- **The "Mount subpath…" trigger is a small, unlabeled icon button**
  (`folder.badge.plus`, `SnapshotPickerView.swift`'s `sourceRow`) sitting
  next to the "Mount read-write" toggle — low discoverability compared to
  every other picker affordance, which is either a labeled toggle or a
  labeled button.
- **No breadcrumb while deep in the tree.** `SubpathPickerView`'s rows
  only show indentation per level; the only place the full chosen path
  appears is the "Selected: <path>" line in the footer, after picking.
  Fine for a shallow source, could get disorienting several levels down.
- **No confirmation before removing a subpath domain.**
  `subpathDomainRow`'s Remove button fires `DomainModel.removeDomain`
  immediately. Given domain removal's real cost (network round trips,
  and — even after 092's own precondition, the removeStateDir fix —
  still a real, slightly heavyweight teardown), a lightweight confirm
  step seems proportionate, especially since nothing else in this row
  offers an undo.
- **The picker sheet always dismisses after a successful mount** — no way
  to create a second slice from the same source without reopening the
  picker and re-fetching the top level from scratch. Mildly annoying for
  the (091's own stated!) common case of a source getting several slices
  over time.
- **No cancel for a slow directory listing.** `loadChildren` has no
  cancellation path, unlike `repo.validate`'s existing cancellable
  pattern elsewhere in the app (`KopiaFFI.call`'s `requestId` plumbing) —
  fine for a local/fast repo, could matter for a network-backed one.
- **No search/filter within the subpath tree**, unlike
  `SnapshotPickerView`'s top-level source list (which has a search field)
  — only relevant for a source with many top-level directories.
- **`subpathDomainRow` shows less than the full-source row.** Only
  `source → subpath` as caption text; no read-only/materializing state,
  no way to tell at a glance whether it's healthy, unlike the richer
  full-source row.
- **No unmount affordance in Finder itself** (added 2026-09-18, from the
  user's own screenshot of the Finder sidebar): a mounted slice appears as
  **"KopiaBrowser - lifestages"** (and "KopiaBrowser - writing") under
  *Locations*, and there is nothing there — no eject/disconnect control, no
  context-menu item — to unmount it. The only way to remove a slice today is
  to go back to the KopiaBrowser app window and find its row. **Each
  KopiaBrowser domain in the Finder sidebar should get an "Unmount" button**
  (applies to full-source and pinned "Restore from…" domains too, not only
  slices). Mechanism is not yet decided and needs a short investigation: the
  extension already registers a Finder custom action
  (`org.liqui.kopiabrowser.action.FetchNow`, see `ExtensionTests`), so an
  "Unmount" custom action on the domain that asks the app to run
  `DomainModel.removeDomain` (the graceful path, which flushes pending edits)
  is the obvious candidate; whether Finder can surface it on the sidebar
  entry itself, rather than only on items inside the mount, is unverified.
  Whatever it does must go through the same graceful removal — never a
  bare unregister from the extension side.

Found live 2026-09-18 while unmounting slices (all three belong at the top of
this issue's priority list, since each caused real confusion or risk):

- **The full-source "Mount read-write" toggle lit up for a source that only
  had slices**, and switching it off would have removed a slice by accident.
  Fixed in code that day (`DomainModel.fullSourceReadWriteDomain(for:)`,
  3 tests) but not yet built or deployed; kept here so the regression is
  recognisable.
- **`subpathDomainRow`'s "Remove" is `.buttonStyle(.plain)`** — indistinguishable
  from caption text, so the user could not find it. It needs a bordered,
  labelled "Unmount" button (destructive role) with the confirmation
  described above.
- **Slice rows sort by display name among all sources**, so a just-mounted
  slice can be far down a very long list, away from its own source. They
  should render directly under their source row (or in a "Mounted" section
  at the top).

083's own Task D (sizing guidance — an item-count/size hint per directory
before mounting) is deliberately **not** in this list: 091 already
considered and explicitly deferred it (091's own Task 6 note), on the
grounds that a pre-commit estimate would require exactly the kind of
full-subtree walk the picker is designed to avoid. If it's revisited, it
belongs with that constraint front and center, not folded in here as a
free add.

## Task

Not scoped into concrete sub-tasks yet — this is a candidate list, not a
committed plan. Whoever picks this up should:

1. Confirm which of the bullets above still feel like real friction (some
   may turn out to be fine in practice once used more) before designing
   fixes for all of them.
2. Prioritize the unmount-discoverability items first (Finder "Unmount"
   button, visible "Unmount" button + confirmation in the picker, slice
   rows placed under their source), then the disjointness-while-browsing
   and removal-confirmation items — the first group is what a real user
   could not do at all on 2026-09-18, the rest are real "found out too
   late" / irreversible-ish gaps, all qualitatively different from cosmetic
   gaps (breadcrumb, search).
3. Keep 091's own design discipline: no upfront full-tree walk, no new
   mechanism, UI polish on top of what already works.

## Acceptance criteria

Not defined yet — depends on which candidate items get picked up. At
minimum, whatever ships here should not regress 091's live-verified
behavior (mounting, disjointness rejection, removal-with-cleanup).

## Notes

- This is a **backlog** UI-polish item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Read [[091-subpath-domain-mounts-disjoint-slices-shallow-placeholder]]
  in full first — it's the shipped mechanism this issue polishes, and its
  own session-handoff section documents the live-deployment nuance
  (competing `Provider.appex` registrations) still relevant here.

- **Reword the unmount confirmation dialog to inform the data-loss decision
  (added 2026-09-20).** Today it says only: "Pending edits are saved to the
  repository first. The files in the repository are not deleted."
  (`SnapshotPickerView.swift:199`). That is reassuring but hides what the user
  actually needs to weigh. Better wording should say, in plain terms: what
  is committed (a real snapshot may be created if there are edits, which can
  disturb retention — see 072), what is *not* affected (repository contents,
  other snapshots), what local state is discarded (materialized/cached
  copies, the domain's state directory), and what is not recoverable by
  re-mounting. Consider showing the count of pending (uncommitted) edits and
  naming the source/slice being unmounted.

## Update 2026-11-12

- Shipped in `1592c656` (2026-09-19), in every build since: bordered destructive "Unmount" button with a confirmation dialog in `subpathDomainRow`, slice rows ordered under their source (`SnapshotPickerView.swift` `filteredSources` ordering), full-source toggle fix (`DomainModel.fullSourceReadWriteDomain`).
- Confirmation dialog now offers "Loss Check and Unmount" / "Force Unmount" (116, `6224024e`); its wording is still the reassuring text the 2026-09-20 note asks to reword.
- Disjointness rule narrowed by 125 (`1186942d`): only r/w slices are checked for overlap; r/o subdomains mount beside anything.
- Still open: Finder-sidebar Unmount (no such action in `app/Provider/Info.plist`), claimed-dir hints while browsing, unlabeled `folder.badge.plus` trigger, breadcrumb, cancel, search, multi-slice without reopening.
- Resolution (2026-11-12, user): stays backlog, low. The general issue exists, but UI polish can be a large effort and waits until the fundamentals work.

---

## User commentary

<!-- Reserved for the user's own notes/comments on this issue. -->
