---
id: 076
title: "No way to un-materialize (evict) a directory whose descendants are only partially downloaded — Finder's native Remove Download requires the whole subtree fully materialized"
status: backlog
priority: medium
type: feature
created: 2026-09-03
updated: 2026-09-03
tags: [eviction, finder, disk-usage, custom-action, materialization]
---

## Goal

Give the user a way to reclaim local disk space for a directory tree that is
only *partially* materialized (some descendant files downloaded, others
still dataless placeholders), since Finder's native "Remove Download" only
offers itself — and only succeeds — when every descendant under a directory
is already fully materialized.

## Context

Cross-reference: `runbook.md` §3 "Finder integration extras" ("Remove
Download… Finder's **built-in** eviction item handles this… We do NOT ship a
custom action for this: File Provider Info.plist actions cannot carry an
icon and the native item is strictly better") and its "Eviction safety" note
(`NSFileProviderItem.h`'s `isUploaded=false` exclusion rule,
`app/KopiaExtensionTests/EvictionSafetyTests.swift`). Custom-action
precedent to follow: `Extension.performAction` (`Extension.swift:471`,
`org.liqui.kopiabrowser.action.FetchNow`/`.PutBack`/`.SnapshotNow`) — the
same `NSFileProviderCustomAction` mechanism, extended for a new action
identifier.

**Root cause of the observed behavior**, traced in code:
`Item.contentPolicy` (`app/KopiaExtension/Item.swift:89`):

```swift
var contentPolicy: NSFileProviderContentPolicy {
    ffi.type == "f" ? .downloadLazily : .inherited
}
```

with the comment *"Directories have no content to evict, so they keep the
default."* Only **files** individually declare `.downloadLazily` (the flag
that makes a single item evictable at all — required or eviction fails with
`NSFileProviderErrorNonEvictable`, per the same file's doc comment).
Directories themselves are never independently evictable; a directory's
"Remove Download" in Finder is a convenience that recurses over its children,
and (per the user's live observation, matching Finder's documented behavior
for File Provider volumes) that convenience only appears/succeeds when it
can evict *every* descendant — i.e. every descendant file must currently be
materialized and clean (`isUploaded=true`, no open handles). A directory
with a mix of materialized and still-dataless descendants offers no native
way to bulk-evict just the materialized ones.

This matters concretely for domain "a": it contains at least one enormous
real tree (`making/bigtree`, a large source checkout with tens of
thousands of files — the same directory `prompts/073`'s pagination crash was
traced to) where a user browsing/previewing a handful of files can end up
with disk space consumed by scattered materialized files across a huge
subtree, with no way to reclaim it short of evicting each file individually
(if Finder even offers that at the leaf level for files buried that deep) or
waiting for the OS's own opportunistic purge.

## Task

- Add a new `NSFileProviderCustomAction` (e.g.
  `org.liqui.kopiabrowser.action.EvictHierarchy`) following the existing
  `performAction` pattern (`Extension.swift:471`): for each identifier in
  `itemIdentifiers`, recursively walk the store's children
  (`DomainSession`/`Session` already has the machinery `dir.enumerate`
  needs) and call `NSFileProviderManager.evictItem(identifier:completionHandler:)`
  on every descendant file — skipping (not failing the whole walk on) any
  item that's ineligible (dirty/`isUploaded=false`, matching the existing
  eviction-safety invariant `runbook.md` already documents and
  `EvictionSafetyTests.swift` already pins).
- Decide the UI surface: a Finder custom action needs an
  `Info.plist`-declared action with no icon (same limitation noted for why
  "Remove Download" itself isn't reimplemented) — weigh that against a
  button in the app UI (parallel to the existing disabled "Snapshot now"
  button that points users at the Finder action instead, per `runbook.md`
  §3) which *could* carry a proper icon/label.
- Report a count (evicted / skipped-dirty / already-dataless) somewhere
  visible — at minimum an `os_log` line parallel to `performAction`'s
  existing `done`/`failed` logging, ideally a stats event
  (`gokopiafp/stats/`) so `tools/statsview.sh` can show it, consistent with
  every other action in this pipeline being instrumented.

## Acceptance criteria

- A directory with a deliberately-mixed materialization state (some
  descendant files materialized, some not, in a test fixture) can be
  substantially evicted via the new action without requiring every
  descendant to already be materialized first.
- Dirty (un-snapshotted) descendant files are never evicted by this action —
  regression-tested the same way `EvictionSafetyTests.swift` already pins
  the single-file case.
- `runbook.md` §3 updated with the new action, per design.md §11's preamble
  stipulation (every log/store/stat/tool addition updates the runbook in the
  same change).

## Notes

- This is a **backlog** item, not started this session — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
  The next session picking this up should re-confirm current disk usage /
  materialization state on a real large domain before assuming this
  write-up's `making/bigtree` example is still the most relevant one.
- Out of scope for this issue: changing `Item.contentPolicy` so directories
  themselves become independently evictable — Apple's own eviction model
  ties eviction to file content, not directory placeholders, so the fix
  belongs in a recursive *action* (this issue), not a per-item policy change.
