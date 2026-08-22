---
id: 056
title: "Remove kopia-paths (cmd/kopia-paths + pathsindex) from kopiabrowser, via git filter-repo"
status: done
priority: low
type: refactor
created: 2026-08-21
updated: 2026-08-22
tags: [kopia-paths, kopiadeclutter, repo-split, git-filter-repo]
---

## Goal

Once [[055-extract-kopia-paths-standalone-repo]] has produced a verified,
working `~/tools/kopiadeclutter` repo, remove `kopia-paths`'s code, tests,
docs, and runbook entries from kopiabrowser itself — via `git filter-repo`
run directly against kopiabrowser's own history, not just a `git rm`
commit — so kopiabrowser's history doesn't keep carrying the now-relocated
tool's full development record.

**Blocked on 055 being done and verified first.** Do not start this until
`~/tools/kopiadeclutter` builds standalone and its subcommands have been
run for real against a live repo (055's Task §5) — this issue deletes the
kopiabrowser-side originals, so there must be a working copy elsewhere
before that happens.

## Context

- Cross-reference: [[055-extract-kopia-paths-standalone-repo]] Notes,
  decision 3 — this issue is the resolution of that decision. 055 itself
  never touches kopiabrowser's real history; it only ever runs
  `git filter-repo` against a disposable sibling copy. This issue is the
  first time `git filter-repo` runs against the actual kopiabrowser
  repository, which is a materially different risk level.
- **The user will create a full archival mirror of kopiabrowser before
  this issue's history-editing step runs** — confirm that mirror exists
  before running `git filter-repo` here; don't proceed on the assumption
  it's been done.
- Scope is narrower than it might look. Verified by direct inspection (055
  did this legwork already, repeated here since it's the load-bearing fact
  for this issue specifically):
  - `gokopiafp/cmd/kopia-paths/` and `gokopiafp/pathsindex/` are the
    **only** kopia-paths-exclusive paths — nothing else in the module
    imports either.
  - `gokopiafp/kopiafp.go`, `direntry.go`, `backends.go`,
    `backends_release.go` (the root `gokopiafp` package) **must not** be
    removed — `gokopiafp/session/*` (the actual FileProvider extension) and
    `gokopiafp/cmd/actionaudit`/`childaudit` depend on them too.
  - `kopia/` (the vendored Storj-patched subtree) **must not** be removed
    — the rest of `gokopiafp` depends on it.
  - `tools/mkrepo.sh`/`rmrepo.sh`/`README.md` (the P0 test-fixture infra)
    **must not** be removed — `kopiafp_test.go`, `rebase_fake_test.go`, and
    several `gokopiafp/session/*_test.go` files depend on the same fixture,
    not just kopia-paths' tests.
- Prompts docs: the 13 `kopia-paths-*`-prefixed files (`028` through `042`)
  are candidates for removal here, along with `runbook.md` §4.1 (trim, not
  whole-file removal — the rest of `runbook.md` covers the FileProvider
  extension and stays). Whether to remove the prompt files outright or keep
  them as historical record in kopiabrowser (in addition to their copies in
  the new repo, per 055 Task §2) is an open call — leaning toward removing
  them here too, since 055 copies them forward, but confirm with the user
  before doing it.

## Task

- Confirm 055 is done and `~/tools/kopiadeclutter` is verified working.
- Confirm the user's archival mirror of kopiabrowser exists.
- Run `git filter-repo` against kopiabrowser itself with `--invert-paths`
  (or equivalent "remove just these paths, keep everything else's history
  intact" mode) for exactly: `gokopiafp/cmd/kopia-paths`,
  `gokopiafp/pathsindex`, the 13 `prompts/0[2-4][0-9]-kopia-paths-*.md`
  files (pending the open call above), and the `runbook.md` §4.1 section
  (handled as a normal edit, not a filter-repo path — you can't
  path-remove "one section of a file" with filter-repo).
- Update `runbook.md` to point at the new repo instead of describing
  `kopia-paths` in place (a pointer, not a full re-description).
- Verify kopiabrowser still builds and all remaining tests pass after the
  rewrite (`go build ./...`, `go test ./...`), and that
  `git log`/`git blame` on unrelated files still look sane (a `filter-repo`
  mistake can rewrite more than intended — check broadly, not just the
  paths that were meant to change).
- Update memory/CLAUDE.md notes that referenced kopia-paths living inside
  kopiabrowser.

## Acceptance criteria

- [x] The user's archival mirror of kopiabrowser is confirmed to exist
      before any `git filter-repo` run against the real repo (user
      confirmed directly, 2026-08-22, before this issue started).
- [x] `gokopiafp/cmd/kopia-paths` and `gokopiafp/pathsindex` are gone from
      kopiabrowser's history (not just working-tree-deleted) — removed via
      `git filter-repo --force --invert-paths` against the real repo
      (3212 → 3199 commits; the 13 fully-emptied prompt-file commits
      account for the difference).
- [x] `gokopiafp/kopiafp.go`/`direntry.go`/`backends*.go`, the `kopia/`
      subtree, and `tools/mkrepo.sh`/`rmrepo.sh`/`README.md` are all
      untouched and still present — confirmed explicitly post-rewrite.
- [x] kopiabrowser builds and its full test suite passes post-rewrite.
      One flake (`TestCreateSnapshotAppliesRetentionPolicy`, a
      known timing-sensitive test under package-level parallelism, per
      053's notes) — reran clean 3/3 in isolation and clean on a full
      package rerun; not a regression from the rewrite.
- [x] `runbook.md` §4.1 replaced with a pointer to
      `~/tools/kopiadeclutter` (done as an ordinary commit *before* the
      `filter-repo` run, per Task, so it's a clean reviewable diff rather
      than swept up in the path removal).
- [x] Decision made (and recorded here) on whether the 13
      `kopia-paths-*` prompt files were removed from kopiabrowser or kept
      as historical record: **removed** — the user chose this explicitly
      when asked, since they're fully preserved in `kopiadeclutter` already.
      055/056 themselves (the extraction/removal record) were deliberately
      *not* included in the removal set and remain in kopiabrowser.
- [x] `git log --follow`/`git blame` spot-checked on unrelated files
      (`gokopiafp/session/session.go`, `gokopiafp/kopiafp.go`,
      `prompts/design.md`) — real history and original authorship/dates
      intact, nothing over-rewritten.

## Notes

- This is deliberately a separate issue from 055, not a follow-up step
  within it — 055's own working copy at each stage before "land at
  `~/tools/kopiadeclutter`" is disposable (`/tmp`), so nothing in 055 is a
  point of no return. This issue is the one operating on kopiabrowser's
  real, permanent history, hence the archival-mirror precondition and the
  lower priority (no rush — kopiabrowser carrying some extra history isn't
  actively harmful, unlike leaving 055 undone).
