---
id: 066
title: "CLI tool: put back a directory tree (no hydration) from a pinned domain into a read-write domain, without going through Finder/XPC at all"
status: done
priority: low
type: feature
created: 2026-08-28
updated: 2026-11-12
tags: [putback, cli, tooling, bulk, no-hydration]
---

## Goal

A command-line tool that grafts a whole directory tree — not just one item —
from a pinned (read-only, historical-manifest) domain into a read-write
domain's mutable top, without materializing/re-hashing any file content,
for scripted/bulk restores that don't need Finder or a UI at all.

## Context

Filed as a spin-off from [[063-ui-for-cross-domain-putback-send-extension]]'s
third proposal (2026-08-28, Share Extension design, item 7) — a UI-driven,
per-item-or-small-selection Finder flow doesn't cover "restore this entire
old folder back into the live domain" efficiently, and doesn't need to: a
CLI tool can do this directly against the Go layer, in one process, with
none of 063/064's cross-process complexity (see Findings). Read
`prompts/design.md` §5.1 (bbolt: single-writer, one process holds the OS
file lock for a domain's whole lifetime) and §7 ("Snapshot creation") before
starting — the single-writer constraint is this issue's central open
design question, not a detail to discover mid-implementation.
`gokopiafp/session/putback.go` (`opPutBackResolve`/`opPutBackAccept`, the
graft logic every put-back path already shares) is what this tool reuses;
`gokopiafp/session/putback_test.go`'s `openSession`/`openPinned` harness
pattern is the closest existing example of driving both a pinned and a
read-write session in one process.

## Findings (2026-08-28)

- **This tool needs none of 054/062/064's cross-process machinery.** The
  live extension's whole `NSFileProviderServicing`/XPC design exists solely
  because `fileproviderd` runs each domain in its own OS process
  (`prompts/064`). A CLI tool is under no such constraint — it can open
  **both** the pinned session and the destination read-write session
  directly in the same process, the same way
  `gokopiafp/session/putback_test.go`'s existing test harness already does
  (`openSession`/`openPinned`/`retargetSession`). No `PutBackXPC`, no
  `getService`, no `NSFileProviderManager` at all — this is a much simpler
  program than either 063 or 064's Swift-side work, purely a new
  `gokopiafp/cmd/<name>` binary alongside `kvdump`/`actionaudit`/`ffismoke`.
- **The central open question: bbolt's single-writer lock vs. a *live*
  destination domain.** `design.md` §5.1 chose bbolt specifically as a
  single-writer engine, and §5.2 confirms "the only long-held lock is
  bbolt's OS **file** lock, held for the domain's lifetime — which is why
  external inspection (`kvdump`) can't open a live domain's store." A
  destination domain that's currently mounted and being served by its own
  `Provider.appex` process already holds that lock. This CLI tool
  therefore **cannot** graft into a currently-live, actively-mounted
  destination domain by opening its `store.bbolt` directly — confirmed
  live, incidentally, this same session (`kvdump -item` against a live
  domain's store timed out, [[065-fetchcontents-feature-not-supported-cluster]]'s
  investigation). This is a real constraint to design around, not
  something to discover mid-implementation: either (a) the tool requires
  the destination domain to be unmounted/not actively running (a
  maintenance-style tool, matching how `tools/mkrepo.sh`/`tools/testsnap.sh`
  already assume a controlled, not-live-Finder-session state), or (b) it
  talks to the live domain's process the same XPC way the Swift side does
  — which a plain Go CLI can't do without an ObjC/Swift shim, defeating
  the "no cross-process complexity" simplification this tool exists for.
  **Recommendation, not yet decided**: scope this tool to (a) — it operates
  on a domain that is not currently mounted (or the source repository
  directly, independent of any mounted domain at all, opening its own
  session against the App Group's `store.bbolt` the way the live extension
  would if it were running) — and document that constraint prominently in
  `--help` output and this issue, rather than trying to make it safe to run
  alongside a live Finder session.
- **Pathing semantics need their own decision, separate from 063's Share
  Extension choice.** 063's Share Extension proposal deliberately grafts
  each selected item at the destination's *root* (a UX simplification for
  a small, Finder-driven selection). Flattening a whole **directory tree**
  to the destination root would lose its internal structure — this tool
  almost certainly wants to preserve the source's relative structure under
  a caller-specified destination path instead (e.g.
  `-source-domain <pinned> -source-path <dir> -dest-domain <rw>
  -dest-path <path>`), reusing 062's missing-hierarchy-recreation logic
  (`tipDirForPath`) the same way the original same-source `PutBack` action
  does — the opposite pathing choice from 063's Share Extension, for a
  good reason (bulk vs. single-item), not an inconsistency to resolve.
- **"No hydration" is the whole point and already proven possible**:
  `opPutBackAccept`'s existing graft tail (`putback.go:90-146`) is exactly
  the zero-read/zero-hash mechanism `TestPutBackGraftsWithoutMaterialization`
  already pins at the single-item level — this tool's job is walking a
  whole subtree and calling that same tail once per item (or a new,
  batched variant that avoids repeating per-item overhead like store drain
  batching, `markItemsChanged` calls, etc. — an implementation efficiency
  question, not a design blocker).

## Task

- [ ] Decide and document the mounted-vs-unmounted-destination constraint
      (see Findings) before writing any code — this shapes the whole tool,
      not an incidental detail.
- [ ] New `gokopiafp/cmd/<name>` (name TBD — `treeputback`? `restoretree`?)
      taking source domain/session identification, a source path, a
      destination domain/session identification, and a destination path.
- [ ] Walk the source subtree lazily (the same one-level-at-a-time fault-in
      pattern `dir.enumerate`/`resolveOrFaultChild` already use — design.md
      §5.2's "directory put-back ends up lazy/not-hydrated" test from 062
      is the existing regression guard for *not* eagerly walking a whole
      subtree on a single-item graft; this tool is the deliberate
      exception that needs to walk the whole thing, on purpose).
- [ ] For each item: resolve (`opPutBackResolve`-equivalent, run against the
      source/pinned session) then accept (`opPutBackAccept`-equivalent, run
      against the destination session) — both in-process, no XPC.
- [ ] Recreate missing destination directories as needed (reuse
      `tipDirForPath`, per the pathing-semantics finding above), and ensure
      the working-set change feed sees every recreated directory and
      grafted leaf (062's bug 1 fix — `markItemsChanged` on the full
      `append(created, id)` set, not just the leaf), so a *live* observer
      of the destination (if any — see the mounted-domain question) still
      gets a correct signal for whatever wasn't excluded by the
      mounted-destination constraint.
- [ ] Tests: a Go-level test driving the new command's core logic (or the
      shared function it wraps) against the P0 test repo fixture, asserting
      a whole recreated subtree — not just one file — grafts without any
      hashed bytes (mirroring `TestPutBackGraftsWithoutMaterialization`,
      extended to a multi-item subtree).
- [ ] Update `runbook.md` with the new tool's usage, per `design.md` §11's
      "every prompt that adds a … tool updates runbook.md" stipulation.

## Acceptance criteria

- [ ] A directory tree with N items grafts from a pinned domain into a
      read-write domain's store in one CLI invocation, with the
      destination's stats/store confirming zero hashed bytes and zero
      content reads for the operation (mirroring 054/064's own
      clean-reuse verification standard).
- [ ] The mounted-destination constraint (see Findings) is enforced or at
      least clearly checked-and-reported, not silently corrupting a live
      domain's `store.bbolt` by racing its own process's writer.
- [ ] Missing intermediate directories are recreated exactly once each,
      not per-leaf-item redundantly, for a tree with multiple items sharing
      ancestor directories.
- [ ] `runbook.md` documents the tool the same way `kvdump`/`actionaudit`
      are documented.

## Notes

- Deliberately scoped as a maintenance/scripting tool, not a live-Finder-
  session feature — this is what lets it skip all of 063/064's
  cross-process design entirely. If a future need arises for "bulk put-back
  while both domains are actively mounted," that's a materially different,
  harder problem (needs the same XPC bridge 063/064 built, extended to a
  multi-item batch call) and should be its own issue, not folded into this
  one's simpler scope.
- No live testing implications for this issue by itself — a CLI tool
  against the P0 test repo fixture, not the production repository, the
  same way every other `gokopiafp/cmd/*` tool is developed and tested.

## Update 2026-11-12

- Premise of the central open question changed: since 124 (4b076df5) every r/w session runs in one KopiaWriter process, which holds every r/w store, so a tree graft into a mounted domain could be a writer-side `Store.Graft` + one commit instead of option (a) or a per-domain XPC shim (124 "With the writer").
- 124 C task 2 (an issue for writer-brokered grafts / "Copy into…") is not yet filed; no `gokopiafp/cmd` tree-put-back tool exists.
- Resolution (2026-11-12, user): closed, obsolete and unnecessary. A directory Put Back already grafts the whole tree as one base-backed entry with no hydration (`Store.Graft`; `TestPutBackDirectoryIsLazy`, 062), so Finder Put Back covers the goal; the per-item walk design is worse, and the live-store question is moot since 124 (KopiaWriter holds every r/w store). A scripted front end, if ever wanted, is a new small issue (one directory put-back through the writer). Put Back UI under the writer: 173.
