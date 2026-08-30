---
id: 001
title: Reorganize prompts/ into one issue file per work item, per always.md
status: done
priority: high
type: refactor
created: 2026-08-12
updated: 2026-08-30
tags: [meta, prompts, process]
---

## Goal

Adopt the `prompts/always.md` scheme for real: one markdown file per unit of
work, each with the standard frontmatter and the five required sections, so
that a clean-context work item can find exactly one file to read instead of
guessing which of a dozen-plus sprawling, mixed-status documents to open.

## Context

`prompts/` held 16 files (excluding `always.md`, `design.md`, `runbook.md`)
that predated the new scheme, mixing multi-topic backlogs, design proposals
with embedded status trackers, and documents that were pure history already
superseded by a later doc. This issue is the meta work-item that got
`prompts/` into the target shape, on branch `better-prompts`, uncommitted
pending user review.

**User adjustments to the original proposal (this pass):**
- Pull the Makefile-bundling proposal out of `cli.md` into its own issue
  ([[031-bundle-kopia-paths-into-release-app]]) rather than letting it
  vanish when `cli.md` is archived.
- Merge `cli.md` into the `cli-paths.md` umbrella (its origin/history is now
  folded into [[028-kopia-paths-cli]]'s Context section) rather than giving
  it any separate file.

## Task

### 1. Preamble text in `always.md` — done

The user added the proposed preamble verbatim (before this issue's
execution pass started): read `design.md`/`runbook.md` in full before any
issue, read nothing else in `prompts/*` unless pointed there, and every
split-out issue's Context section states its own specific cross-references.

### 2. `mq`/narsil skills guidance — done

- `prompts/skills-mq.md` created, seeded with the concrete `mq` findings
  from the proposal pass (`.h`, `.h1`, `-F json`, `.yaml` for frontmatter;
  the still-unsolved in-place frontmatter-edit idiom flagged as an open
  item, not blocking).
- `prompts/skills-narsil.md` created as an empty running list (this pass
  didn't need code search, so nothing to seed yet).
- `always.md`'s two "persist an ongoing list" bullets now point at these
  two files by name.

### 3. Division of the 16 files — done, executed

Actual mapping used (verified against the current code/test state per
file, not just the source doc's prose — several statuses differ from the
original proposal's guesses because reading each file in full surfaced
things a title-only skim couldn't):

| Source file | Disposition |
|---|---|
| `basicdesign.md` | Archived, deleted. Confirmed to be the literal seed prompt for `design.md`. |
| `cli.md` | Archived, deleted. Folded into [[028-kopia-paths-cli]]'s Context; its unimplemented Makefile proposal pulled out to [[031-bundle-kopia-paths-into-release-app]] per this pass's adjustment. |
| `cli-domain-list.md` | Archived, deleted. Folded into [[028-kopia-paths-cli]]'s Context. |
| `cli-paths.md` | → [[028-kopia-paths-cli]] (umbrella, done), [[029-kopia-paths-summary-tables]] (backlog), [[030-kopia-paths-phase2-auth]] (backlog), [[031-bundle-kopia-paths-into-release-app]] (backlog). |
| `cli-paths-queries.md` | → [[032-kopia-paths-command-reference]]. **One** issue, not five — every item was already resolved and cross-referenced in `cli-paths.md`'s own implementation-status table; splitting further would have duplicated that tracking. |
| `fetch-contents.md` | → [[014-shell-ops-slow-against-nonreified-files]] (done — its "remaining work" pointer target, [[018-prefetch-cache]], shipped and was live-confirmed). |
| `fetchPartialContents.md` | Folded into [[018-prefetch-cache]] (its as-built design doc, not a separate issue), deleted. |
| `fileproviderd-runs-forever.md` | → [[019-fileproviderd-runs-forever]] (backlog — open questions genuinely unresolved). |
| `followup.md` | → [[020-finder-remove-download]]…[[024-initial-connect-progress]] (P0–P4). All five confirmed **done** by reading the actual code (`TabView`, `isUploaded`/`isUploading`, `connect.stage` events, per-chunk progress all present) — the original proposal guessed these were still-live proposals; they weren't. |
| `graceful-restart-path.md` | → [[025-graceful-restart-path]] (done). |
| `kopia-repo-backed-index.md` | Merged with `open-work.md` issue 4 into [[005-dir-enumerate-cache]] (in-progress), as planned. **Additionally split out [[006-item-get-dominates-storm-call-volume]]** (backlog) — a live 2026-08-11 finding in this doc (item.get, not dir.enumerate, dominates a real storm) that the original proposal's table didn't anticipate, since it postdates a title-only read. |
| `more-issues.md` | → [[010-trash-folder-explained]]…[[013-release-target-keychain-icloud-auth]] (4 issues, as planned). |
| `more-swift-tests.md` | → [[026-swift-test-coverage-70-percent]] (done) + [[027-stats-get-real-aggregation]] (backlog). **Two** issues, not the original proposal's guessed ~7 — the doc's own header ("Status: P1–P5 implemented") made clear only §6 (Go introspection) is still open; the staged P1–P5 sections are one finished body of work, not independent backlog items. |
| `open-work.md` | → [[002-test-suite-clobbered-shared-kopia-config]]…[[009-verify-domain-broken-after-restart]], 8 issues (7 original numbered issues, with #4 merging into [[005-dir-enumerate-cache]] and splitting off [[006-item-get-dominates-storm-call-volume]] as above). |
| `perf-improvement.md` | → [[015-store-lock-invariant-explicit]]…[[018-prefetch-cache]] (4 issues). All four confirmed **done** — the doc's own header already said so ("Status: all three implemented" / "#4 ... implemented"). |
| `better-testing.md` | → [[033-fake-repo-interleaved-test]] (done — confirmed via `gokopiafp/session/fakerepo_test.go` and `interleaved_test.go` matching the proposal almost exactly). |

Final count: **32 new issue files** (002–033), replacing all 16 source
files (11 deleted outright as fully split or archived, 5 more deleted after
folding: `fetchPartialContents.md` and `kopia-repo-backed-index.md` into
existing issues, `basicdesign.md`/`cli.md`/`cli-domain-list.md` as pure
archive). Numbering continues sequentially from this issue (`001`).

### 4. Sign-off — pending, via branch review

Per this pass's instructions, execution proceeded directly on branch
`better-prompts` rather than pausing for a separate confirmation round —
the user reviews via the branch/diff instead. **Nothing on this branch is
committed** (explicit instruction: do not commit).

### 5. Execute the rewrite — done

All 32 files written with standard frontmatter and the five required
sections; the 16 source files deleted (via `git rm`) or left untracked as
new files. `id`/filename convention (`NNN-kebab-slug.md`) established by
this issue (`001-clean-up-issues.md`) and followed throughout.
`created`/`updated` dates: `created` approximates each issue's real-world
origin date (from dates cited in its source doc's text, e.g. incident
dates, "Status (2026-07-14): implemented" headers), not a fabricated or
uniform date; `updated` is 2026-08-12 (this rewrite) throughout.

## Acceptance criteria

- [x] `always.md` has the preamble bullet and points to
      `skills-mq.md`/`skills-narsil.md`.
- [x] `skills-mq.md` and `skills-narsil.md` exist.
- [x] The division table above reflects what was actually executed (with
      documented deviations from the original guesses, each justified by
      what reading the full source doc turned up).
- [x] Every one of the 16 source files has been replaced by ≥1 properly
      formed issue file, folded into another issue, or deleted as archived.
- [x] No open, unresolved item from any source file was lost — each is
      traceable to exactly one new issue file's Task section (including two
      items — [[006-item-get-dominates-storm-call-volume]] and the
      Makefile-bundling pull-out — that the original proposal's table
      hadn't caught).
- [x] User review of branch `better-prompts` (this is the outstanding gate
      before anything here is committed). **Closed 2026-08-30**: the reorg
      commit (`50c51385`, "Reorganize prompts/ into one issue file per work
      item") has been on `main` since, and every issue branch worked since
      — including this repo's ongoing `NNN-kebab-slug.md` convention split
      further to 069 and beyond — is proof the review/merge gate passed.

## Notes

Two consolidations the original proposal's table got right going in:
`open-work.md` issue 4 and `kopia-repo-backed-index.md` really were the
same work item and are now one file
([[005-dir-enumerate-cache]]). `fetchPartialContents.md` really was
`perf-improvement.md` #4's design doc and is now folded into
[[018-prefetch-cache]] rather than duplicated across two files.

Two things the proposal's table got wrong, corrected during execution
(both because a title/header skim isn't the same as reading the full
document): `more-swift-tests.md` and `followup.md` were guessed as
partially-open proposals needing fine-grained splits; both turned out to be
already fully (or near-fully) shipped, confirmed by reading their own
status headers and, for `followup.md`, by grepping the actual Swift/Go code
for the features described.

Still open from the `mq` research in step 2: no working idiom found yet for
scripted in-place frontmatter edits (`mq -U` with a real query, not
`is_yaml()`). Not blocking — frontmatter edits went through the normal Edit
tool throughout this pass.
