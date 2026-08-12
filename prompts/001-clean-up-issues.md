---
id: 001
title: Reorganize prompts/ into one issue file per work item, per always.md
status: backlog
priority: high
type: refactor
created: 2026-08-12
updated: 2026-08-12
tags: [meta, prompts, process]
---

## Goal

Adopt the `prompts/always.md` scheme for real: one markdown file per unit of
work, each with the standard frontmatter and the five required sections, so
that a clean-context work item can find exactly one file to read instead of
guessing which of 16 sprawling, mixed-status documents to open.

## Context

`prompts/` currently holds 16 files (excluding `always.md`, `design.md`,
`runbook.md`) that predate the new scheme. They mix several things in one
document: multi-topic backlogs (`open-work.md`, `more-issues.md`), design
proposals with embedded status trackers (`cli-paths.md`,
`kopia-repo-backed-index.md`), narrowly-scoped proposals that are effectively
done (`graceful-restart-path.md`), and documents that are pure history,
already superseded by a later doc (`basicdesign.md`, `cli.md`,
`cli-domain-list.md`). None have frontmatter. `always.md` itself is also
incomplete: it tells the agent to "read the contents of prompts/* to
understand where we are" (expensive and about to get worse once this split
multiplies 16 files into ~40+) and it asks to "persist an ongoing list of
[narsil/mq] skills" without saying where that list lives.

This issue is the meta work-item that gets `prompts/` into the target shape.
It should not itself do the rewriting yet — steps 1-3 below are proposals for
review; step 4 is the checkpoint; step 5 is the actual execution, done only
after sign-off.

## Task

### 1. Add preamble text to `always.md`

Problem: "read the contents of prompts/* to understand where we are" is fine
today (16 files) but won't scale once each work item is its own file — a
clean-context agent shouldn't have to read 40 files to start one task, and
per-file reading lists (several files currently open with their own "Reading
list" section pointing at `design.md`/`runbook.md` sections) would otherwise
be duplicated across every split-out issue file.

Proposed replacement text for that bullet in `always.md`:

> - before starting any issue, read `prompts/design.md` in full (architecture
>   ground truth) and `prompts/runbook.md` in full (build/ops procedures and
>   recovery commands). Then read only the current issue's own file, plus any
>   files it explicitly cross-references.
> - do not read the rest of `prompts/*` unless the issue file tells you to —
>   each issue file is self-contained by design.

This also means every split-out issue file's "Context" section should state
its own specific cross-references (e.g. "see design.md §5.1") rather than
repeating a generic reading list, since `design.md`/`runbook.md` are now
always read.

### 2. Add `mq` guidance to `always.md`

Findings so far (to seed the skills list — exact placement decided in step
4/5, proposed as a new `prompts/skills-mq.md`, mirroring a `skills-narsil.md`
for the existing narsil bullet, both referenced from `always.md`):

- `mq '.h' <file>` — dump all headings (any depth) as `#`-prefixed lines.
  Good for verifying a file's section structure matches the required
  Goal/Context/Task/Acceptance criteria/Notes schema, and for building a
  table of contents.
- `mq '.h1' prompts/*.md` — one-line title index across every issue file at
  once (useful for a future "list all issues" report).
- `mq -F json '.' <file>` — full AST dump; frontmatter shows up as a node
  with `"type": "Yaml"`.
- `mq '.yaml' <file>` — extract just the frontmatter block as text.
- `mq -U ...` (`--update`/`--in-place`) exists for rewriting a file in place,
  but I have **not** yet found the correct query to select-and-replace just
  the frontmatter block (`is_yaml()` is not a real function; guessed syntax
  failed). Open item for step 5: either find the right mq idiom for editing
  a single frontmatter field, or explicitly scope mq to *read-side*
  querying/reporting and do frontmatter edits with the normal Edit tool.
  Don't block the rewrite on this — resolve it opportunistically while doing
  step 5's mechanical edits.
- `.h1, .h2` (comma-separated selectors) is not valid syntax — use separate
  invocations or `.h` for "any heading".

### 3. Proposed division of the 16 files

| Source file | Proposal | Est. issues |
|---|---|---|
| `basicdesign.md` | Archive, no issue file. It's the literal seed prompt that produced `design.md`; content is fully superseded. | 0 |
| `cli.md` | Archive, no issue file. Explicitly says its two proposals "were merged into" `cli-paths.md`/`cli-domain-list.md`. **Exception:** item 4's Makefile-bundling proposal (`kopia-paths` into the release app `Resources/`) does **not** appear implemented (`grep kopia-paths Makefile` is empty) — carry that one forward as a real backlog issue under the `cli-paths.md` split, not lost. | 1 |
| `cli-domain-list.md` | Archive, no issue file. Explicitly superseded by `cli-paths.md` (says so in its own title/body). | 0 |
| `cli-paths.md` | Split: one umbrella issue for the shipped `kopia-paths` tool (status mostly done, becomes Context/Notes), plus separate backlog issues for each row still marked "Not implemented" in its own §"Implementation status" table (e.g. §12 Phase 2, §11 scaling). | ~3 |
| `cli-paths-queries.md` | Split into one issue per numbered ask (report duplicates, "teiichi", `ls -w`, collapse output, `ls -0`). Several look already shipped per recent git log (`-w`, `-0`) — verify against `kopia-paths --help`/source in step 5 and mark `done` accordingly rather than leaving stale `backlog`. | ~5 |
| `fetch-contents.md` | Close as `done`/superseded — its one issue is already diagnosed and the real remaining work is `perf-improvement.md` #4. Keep as a one-line pointer, don't duplicate. | 0-1 |
| `fetchPartialContents.md` | Do **not** make a separate issue — this is the design doc for `perf-improvement.md` #4 (the sparse-region read-ahead cache). Fold it in as that issue's Context/Notes so the design and the backlog entry aren't split across two files. | 0 |
| `fileproviderd-runs-forever.md` | One issue, status backlog (investigation unresolved per its own "Not resolved" note). Distinct from `open-work.md` #6 (different symptom — reconciliation convergence vs. an unscoped query running away) — keep separate. | 1 |
| `followup.md` | Split cleanly along its existing P0-P4 structure into 5 issues; verify each against the current tree before assigning status (the "Decisions (signed off)" section suggests some were approved/actioned already). | 5 |
| `graceful-restart-path.md` | One issue, status `done`, with the one unchecked acceptance item ("test-suite isolation for the shared kopia config") noted — possibly a 6th tiny follow-up issue if it's still live and not covered elsewhere. | 1 (+0-1) |
| `kopia-repo-backed-index.md` | **Merge with `open-work.md` #4** — same work item (dir.enumerate cache), described twice. One issue, status `in-progress` ("implemented, live storm verification still pending" — matches project memory). | 1 |
| `more-issues.md` | Split its 4 numbered "Issues To Fix/Explain" into 4 issues. #1 and #3 already marked RESOLVED in text → `done`; #2 and #4 need a status check (#4 is explicitly cross-referenced as a blocker by `cli-paths.md` §12). | 4 |
| `more-swift-tests.md` | Split along its 7 sections/staged plan. Given how many `*Tests.swift` files already cite specific sections of this doc in comments, most are likely `done` already — verify per section in step 5. Section 6 ("Go-side state introspection") is explicitly still deferred. | ~7 |
| `open-work.md` | Split its 7 numbered issues (`### 1.` … `### 7.`) into 7 issues, 1:1, carrying over each one's own RESOLVED/Unresolved/IMPLEMENTED marker as the new `status`. #4 merges with `kopia-repo-backed-index.md` (see above), so this becomes 6 new files + 1 merge. | 6 |
| `perf-improvement.md` | Split its 4 numbered backlog items into 4 issues. #4 absorbs `fetchPartialContents.md` as noted above. #1-3 need a status check against current code (bbolt lock discipline, delta-file deletion, read/upload handle separation) before assigning `backlog` vs `done`. | 4 |
| `better-testing.md` | One issue. Likely `done` — `gokopiafp/session/fakerepo_test.go` and `rebase_fake_test.go` appear to be exactly this proposal's fake-repo/interleaved-mutation test; confirm in step 5. | 1 |

Rough total: **~40 issue files**, replacing 16 documents (plus 3 files
archived with no replacement and 1 folded into another issue). Exact count
and numbering finalized during step 5, not fixed here.

### 4. Get sign-off

Stop here. Do not touch `always.md` or any `prompts/*.md` file beyond this
one until the division table above (and the `always.md` preamble text in
step 1) is explicitly approved, amended, or rejected.

### 5. Execute the rewrite

For each source file, per the agreed table:

- Write new file(s) named `NNN-<kebab-slug>.md`, `NNN` continuing the
  sequence from this issue (`001`).
- Standard frontmatter (`id`, `title`, `status`, `priority`, `type`,
  `created`, `updated`, `tags`) and the five required sections.
- `status` reflects a real check against the current tree/tests, not just
  the source doc's prose — several files above are marked "verify" rather
  than a firm status for exactly this reason.
- `created` preserves the source file's original intent/date where
  knowable (e.g. from its content or git history via `git log --follow`);
  `updated` is the rewrite date.
- Delete (via `git rm`) source files that are fully superseded
  (`basicdesign.md`, `cli.md`, `cli-domain-list.md`, `fetchPartialContents.md`
  after folding, `kopia-repo-backed-index.md` after merging).
- Leave no dangling cross-references: grep the new files for the old
  filenames afterward.

## Acceptance criteria

- `always.md` has the new preamble bullet (design.md/runbook.md always read;
  rest of `prompts/*` read only on pointer) and references
  `skills-mq.md`/`skills-narsil.md` for the ongoing skills lists.
- `skills-mq.md` and `skills-narsil.md` exist, seeded with the findings in
  Task §2 (mq) and whatever narsil-mcp usage has been logged so far.
- The division table in Task §3 has been explicitly agreed (possibly amended)
  by the user before any file is rewritten.
- Every one of the 16 source files has been either replaced by ≥1 properly
  formed issue file, folded into another issue, or deleted as archived —
  none simply left as-is.
- No open, unresolved item from any source file is lost — each is traceable
  to exactly one new issue file's Task section.
- `grep -rl "documents/\|open-work.md\|more-issues.md\|cli-paths-queries.md"` etc.
  (the old filenames) across the repo returns nothing outside of the deleted
  files' own git history.

## Notes

- This issue is itself file `001-clean-up-issues.md` — establishing the
  `NNN-kebab-slug.md` naming convention `always.md` doesn't currently specify.
- `mq --list` shows no built-in query library beyond `repl`; useful selectors
  discovered so far are node-type based (`.h`, `.h1`, `.yaml`, `.code`, ...)
  plus `-F json` for full-fidelity structural dumps. Frontmatter is an AST
  node of `"type": "Yaml"`, not a distinct top-level construct.
- Cross-checked every `documents/` → `prompts/` reference already updated in
  the prior commit (`167e6105`); this rename is unrelated to and precedes
  this reorganization.
