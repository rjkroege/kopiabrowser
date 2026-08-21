---
id: 055
title: "Extract kopia-paths into a standalone jj repo at ~/tools/kopiadeclutter"
status: done
priority: medium
type: refactor
created: 2026-08-21
updated: 2026-08-21
tags: [kopia-paths, kopiadeclutter, repo-split, tooling, jj]
---

## Goal

Split the `kopia-paths` CLI (content/path index over kopia snapshots — build
an index, `notinrightplace`, `repoplaces`, `diff`) out of the kopiabrowser
monorepo into its own, independently-buildable repository at
`~/tools/kopiadeclutter`, version-controlled with `jj` (see the `jj` skill
at `~/.agents/skills/jj/SKILL.md`), created with real git history via
`git filter-repo` rather than a fresh untracked copy. The tool is already
read-only, standalone tooling not wired into the FileProvider extension or
FFI surface (`prompts/runbook.md` §4.1), so it has no real reason to keep
sharing a repo with the app.

**Scope note**: this issue covers the mechanical extraction plus the
binary rename (`kopia-paths` → `declutter`, per discussion) only. Further
functionality changes to the tool itself are forthcoming but not part of
this issue and not yet filed.

## Context

- Tool lives at `gokopiafp/cmd/kopia-paths` (design/rationale:
  `prompts/028-kopia-paths-cli.md` through `prompts/042-...`), backed by the
  `gokopiafp/pathsindex` package. Command reference:
  `prompts/032-kopia-paths-command-reference.md`. Architecture summary:
  `prompts/runbook.md` §4.1.
- It is **not** as decoupled from the rest of `gokopiafp` as it looks.
  Verified by direct inspection (not assumed):
  - `cmd/kopia-paths` and `pathsindex` both import the root `gokopiafp`
    package, but only 5 symbols: `OpenRepository`, `Repo`, `ManifestInfo`,
    `DecodeDirEntry`, `EncodeDirEntry` — all defined in `kopiafp.go` (302
    lines) + `direntry.go` (33 lines) + `backends.go`/`backends_release.go`
    (28 + 18 lines, kopia storage-backend registration).
  - The other four files in that same package —
    `createsnapshot.go`/`overlay.go`/`rebase.go`/`snapshotdiff.go` (~1450
    lines combined) — are FileProvider write-path/overlay machinery that
    `kopiafp.go`/`direntry.go` never call into (checked by grep, not just
    file-listing). They can be **dropped** from the copy; only mentioned in
    a comment (`Repo.CreateSnapshot`), never called. This needs a `go build
    ./...` confirmation after the trim, but the static check found no
    blocking reference.
  - `gokopiafp/go.mod` has `replace github.com/kopia/kopia => ../kopia`.
    `kopia/` is a **vendored fork** (`git subtree add`, one commit, "Add
    kopia subtree at kopia/ from better-storj", 9.3M, 1065 files, Apache
    2.0 licensed, unmodified since the subtree-add). The replace exists
    because this fork adds the Storj blob-storage backend
    (`kopia/repo/blob/storj`, registered by `gokopiafp/backends.go`) that
    isn't in stock upstream kopia. **This whole subtree has to come along**
    — kopia-paths depends on it transitively through `OpenRepository` and
    the backend registration, not just cosmetically.
  - `gokopiafp/cmd/kopia-paths/infer.go` hardcodes KopiaBrowser's app-group
    ID (`L3UL39T9CD.org.liqui.kopiabrowser`) and `KopiaBrowser-<name>` mount
    naming convention to auto-infer `--source`/`--prefix` from CWD when run
    inside a KopiaBrowser FileProvider mount (`resolvePrefixFromMount`,
    `loadDomainConfigs` reads the app group's UserDefaults plist via
    `plutil`). This is a genuine cross-repo coupling to
    `app/Shared/SharedConstants.swift` in kopiabrowser, not incidental —
    keep it working, but document that it's a soft dependency on
    kopiabrowser's app-group ID/domain-naming convention staying stable,
    since the new repo won't have that Swift source to grep when it
    changes.
  - Realrepo/integration tests (`*_realrepo_test.go` in both
    `cmd/kopia-paths` and `pathsindex`) depend on a test fixture built by
    `tools/mkrepo.sh`/`tools/rmrepo.sh` (`/tmp/kopiabrowser-testrepo`,
    `tools/README.md` documents the fixture layout) and self-skip cleanly
    when the fixture is absent. `mkrepo.sh` builds its own `kopia` CLI from
    a `kopia/` subtree relative to the repo root — portable as-is if
    `kopia/` moves to the new repo root too.
- Baseline working conventions for this whole project are `prompts/always.md`
  (not just this one file) plus this user's memory (auto-loaded); the ones
  that matter for standing up a new repo are enumerated in the Task section
  below rather than repeated inline here.
- The user has an established `jj` (Jujutsu) VCS skill at
  `~/.agents/skills/jj/SKILL.md` — use it for the actual `jj git init
  --colocate` / bookmark / commit mechanics when executing this, rather than
  re-deriving jj usage from scratch.

## Task

### 1. Paths of record (code)

These are the paths that matter for the extraction — used below both as
the `git filter-repo --path` arguments (§4) and as the checklist of what
must build standalone afterward. None of these are moved out of
kopiabrowser; kopiabrowser keeps its own copy of everything except
`gokopiafp/cmd/kopia-paths/` and `gokopiafp/pathsindex/` (see §4 and
[[056-remove-kopia-paths-from-kopiabrowser-history]] for why those two
specifically are the only paths kopiabrowser doesn't still need):

- `gokopiafp/cmd/kopia-paths/` — entire directory. **Kopia-paths-exclusive**
  — nothing else in kopiabrowser imports it (verified: `grep` for
  `gokopiafp/cmd/kopia-paths` outside itself finds nothing).
- `gokopiafp/pathsindex/` — entire directory. **Also kopia-paths-exclusive**
  — verified the same way; no other package in the module imports it.
- `gokopiafp/kopiafp.go`, `gokopiafp/direntry.go`, `gokopiafp/backends.go`,
  `gokopiafp/backends_release.go` only — **not** `createsnapshot.go`,
  `overlay.go`, `rebase.go`, `snapshotdiff.go` (see Context; confirm with a
  clean `go build ./...` + `go vet ./...` after trimming, don't just assume
  the static grep was exhaustive). **Not kopia-paths-exclusive** — these
  four files are the root `gokopiafp` package, also imported by
  `gokopiafp/session/*` (the real FileProvider extension) and
  `gokopiafp/cmd/actionaudit`/`childaudit` — kopiabrowser needs its own copy
  forever, this is a shared dependency, not something kopiabrowser can ever
  drop.
- `kopia/` — the entire vendored subtree, including its `LICENSE`
  (Apache 2.0) and `go.mod`. Keep the `replace github.com/kopia/kopia =>
  ./kopia` (or wherever it lands) pointing at it in the new module's
  `go.mod`. Re-evaluate later whether the Storj patch has landed upstream
  and the subtree can be dropped for a normal pinned dependency — out of
  scope for this extraction, don't attempt it as part of the same change.
  **Not kopia-paths-exclusive either** — the whole rest of `gokopiafp`
  depends on it too; kopiabrowser keeps it.
- `tools/mkrepo.sh`, `tools/rmrepo.sh`, `tools/README.md` (test-fixture
  infra) — copy, don't move. Verified these are load-bearing for other
  gokopiafp tests too (`kopiafp_test.go`, `rebase_fake_test.go`,
  `session/*_test.go`), not kopia-paths-specific, so kopiabrowser keeps its
  copy regardless of what 056 later removes. They already resolve the
  `kopia/` subtree and `GOMODCACHE` relative to the script location, so
  they should work unmodified once a `kopia/` copy sits at the new repo's
  root too.
- New `go.mod` for the new module: copy `gokopiafp/go.mod`'s `require`
  block, then run `go mod tidy` against the trimmed source set to drop
  anything only the excluded files (`overlay.go` etc.) needed — don't hand
  copy the whole thing and assume it's minimal.

### 2. Documentation/history to carry over

- `prompts/028` through `042` (13 files, all `kopia-paths-*`-prefixed) —
  copy into the new repo's own `prompts/` (or equivalent) as the historical
  design record; kopiabrowser's copies can stay too (no need to delete
  history from the source repo) or be reduced to a pointer, user's call.
- `prompts/runbook.md` §4.1 — extract into a new, standalone doc in the new
  repo (the rest of `runbook.md` is FileProvider-extension-specific and
  doesn't belong).
- `prompts/skills-mq.md` — copy; general-purpose `mq` usage notes, not
  kopiabrowser-specific. (A more general baseline version of this already
  exists at `~/.agents/skills/mq/SKILL.md` if the new repo's sessions should
  just rely on that instead of duplicating a project-local copy — pick one,
  don't maintain both as sources of truth.)
- **Do not** copy `prompts/skills-narsil.md` or
  `prompts/skills-reconciliation-monitoring.md` as-is — both are
  fileproviderd/reconciliation-storm-specific and don't apply to a
  standalone CLI tool with no FileProvider extension. **narsil-mcp itself
  should keep being used in the new repo** — copy/adapt `.mcp.json`
  (see the general `narsil` skill at `~/.agents/skills/narsil/SKILL.md` for
  baseline usage; start a fresh project-local `skills-narsil.md` there
  rather than carrying over kopiabrowser's, since it has no real entries
  yet anyway).

- `prompts/always.md` — write a new, trimmed version for the new repo.
  Rules that still apply as-is: single doc per work item with the
  YAML-frontmatter schema, `mq` for markdown querying, `editinacme -nw` for
  review, never interfere with the production kopia repo (read-only via the
  installed `/usr/local/bin/kopia` — see this user's `kopia CLI location`
  memory), reading order (read the new repo's design doc + this repo's own
  runbook-equivalent before touching an issue). Rules that don't transfer:
  anything about `fileproviderd`/reconciliation-storm monitoring (no
  FileProvider extension here).

### 3. Conventions/state that live outside any file (must be re-established, not copied)

- `GOMODCACHE=/Users/rjkroege/.go-mod` — already global-environment, not
  repo state; no action needed, but worth a one-line note in the new repo's
  docs since `tools/mkrepo.sh` exports a default inline already.
- `/usr/local/bin/kopia` is the production CLI to use for any read-only
  live-repo inquiry from a coding-agent session against the new repo too
  (this user's standing rule, not kopiabrowser-specific).
- Cache/bundle identity: `pathsindex/cache.go` currently keys the on-disk
  SQLite index cache path on `org.liqui.kopiabrowser` (`~/Library/Caches/
  org.liqui.kopiabrowser/tools/kopia-paths/<hash>.sqlite3`), and
  `cmd/kopia-paths/infer.go` hardcodes the same app-group ID for a
  *different* reason (reading KopiaBrowser's live domain config — see
  Context). These are two separate concerns wearing the same string:
  - The cache-path identity is free to change to something like
    `org.liqui.kopiadeclutter` since it's a purely rebuildable cache (safe
    even if the rename means old caches are silently orphaned/ignored).
  - The app-group ID in `infer.go` **must stay
    `L3UL39T9CD.org.liqui.kopiabrowser`** unchanged — it's KopiaBrowser's
    real app-group identity, not this tool's, and inference breaks silently
    if it's "helpfully" renamed along with the cache identity.
  - Decide (see Open decisions) whether to rename the cache identity at
    all; simplest correct option is leaving it alone entirely and not
    touching either string.

### 4. New repo setup (resolved: `git filter-repo` on a disposable sibling copy, then `jj git init --colocate`)

**Precondition**: kopiabrowser's working tree must be clean before the
sibling copy is made — that's why the unrelated outstanding changes were
committed first (this issue's own commit is the last thing to land before
starting §4). A dirty tree makes the copy an untrustworthy basis for a
"nice backup."

1. Make a disposable sibling copy of kopiabrowser (`git clone
   --no-hardlinks ~/tools/kopiabrowser /tmp/kopiabrowser-extract` or
   equivalent) — **run `git filter-repo` against this copy only, never
   against the real kopiabrowser repo.** A mistake here just means deleting
   the copy and re-cloning; it's the whole point of not doing this in
   place. (Separately: rewriting kopiabrowser's *own* history to remove
   kopia-paths, once the new repo is verified, is a different, higher-stakes
   operation — see [[056-remove-kopia-paths-from-kopiabrowser-history]] —
   and the user will make a full archival mirror of kopiabrowser before
   that one happens, not before this step.)
2. In the sibling copy, run `git filter-repo` with `--path` for each entry
   in §1's list (or a `--path-glob` for the 13 `prompts/028`–`042`
   kopia-paths files rather than spelling out all 13) to produce a
   history-preserving repo containing only those paths' commits. Exact
   invocation (flags, whether to include `runbook.md` whole and trim §4.1
   out afterward vs. some other approach) still needs working out at
   execution time — this is a plan, not a tested command line.
3. On top of the filtered history, as ordinary follow-up commits: drop
   `createsnapshot.go`/`overlay.go`/`rebase.go`/`snapshotdiff.go` if
   confirmed unneeded (§1), trim `runbook.md` down to just what became the
   new design doc, `go mod tidy`.
4. Move the filtered copy to `~/tools/kopiadeclutter`, then `jj git init
   --colocate` on it (get git interop for free — GitHub remote,
   `go get`-ability, familiar `git log`/blame — while using jj day to day;
   see the `jj` skill for the mechanics).
5. Set up jj config for the user's planned future use of Tangled as the
   forge, in the new repo's own jj config (or `~/.jjconfig.toml` if it
   should apply globally instead — user's call at execution time):
   ```toml
   [git]
   write-change-id-header = true
   ```
6. New Go module path: `github.com/rjkroege/kopiadeclutter` (or similar) —
   update all intra-repo import paths in the copied `cmd/kopia-paths` and
   `pathsindex` files from `github.com/rjkroege/kopiabrowser/gokopiafp` to
   the new module path.
7. Rename the tool: `gokopiafp/cmd/kopia-paths` → `cmd/declutter`, binary
   name `declutter` (resolved — see Notes). This is a rename only; no
   behavior changes bundled in.

Confirm with the user before step 4 actually lands the repo at
`~/tools/kopiadeclutter` — everything through step 3 happens in a disposable
`/tmp` copy, but placing it at its permanent home is the real
repo-creation action.

### 5. Verify after the move

- `go build ./...` and `go test ./...` (including realrepo tests, after
  running `tools/mkrepo.sh` once) both green in the new repo, standalone —
  no accidental remaining reference back into kopiabrowser's tree.
- Confirm `kopia-paths index`/`repoplaces`/`notinrightplace`/`diff` still
  work end-to-end against a real repo from the new location (this user's
  `verify against live mount, not just store` rule — don't call this done
  from a green test suite alone if it touches live-repo behavior; run it
  for real once, read-only, against `/usr/local/bin/kopia`-managed state).

## Acceptance criteria

- [x] New repo exists at `~/tools/kopiadeclutter`, created via
      `git filter-repo` on a disposable sibling copy (not a fresh untracked
      copy — real history for the moved code should carry over), then
      `jj git init --colocate`, with `write-change-id-header = true` set
      for future Tangled-forge use. (39 commits carried over, real
      per-path history; `jj bookmark list`/`git branch -v` agree on
      `main`.)
- [x] Builds standalone (`go build ./...` inside the new repo, no
      `GOPATH`/module tricks reaching back into kopiabrowser). Verified
      from the final `~/tools/kopiadeclutter` location, not just the `/tmp`
      staging copy.
- [x] Binary renamed `kopia-paths` → `declutter`; all four subcommands
      (`index`, `cache`, `repoplaces`, `notinrightplace`, `diff`) run
      successfully under the new name from the new location, against a
      real (or the `tools/mkrepo.sh`) test repository. All five
      `*_realrepo_test.go` tests pass post-rename
      (`TestIndexAgainstRealRepoEndToEnd`, `TestCachePurgeAgainstRealRepo`,
      `TestRepoplacesAgainstRealRepo`, `TestNotInRightPlaceAgainstRealRepo`,
      `TestDiffAgainstRealRepo`, plus pathsindex's
      `TestIndexSourceAgainstRealRepo`). Additionally ran the built
      `declutter` binary's `cache path` against the real production
      repository config (`/usr/local/bin/kopia`-managed, Storj-backed) —
      resolved to the exact pre-existing cache
      (`.../org.liqui.kopiabrowser/tools/kopia-paths/f43306bd83dd86a2.sqlite3`),
      confirming the systemKopiaPassword/keychain auth path and
      `Repo.UniqueID()` identity both still work unchanged against live
      state, read-only.
- [x] `createsnapshot.go`/`overlay.go`/`rebase.go`/`snapshotdiff.go`
      confirmed unnecessary and excluded — clean `go build ./...`/`go vet
      ./...`/`go test ./...` without them, plus `go mod tidy` dropped only
      `go.etcd.io/bbolt` (the one dependency those files needed that
      nothing else does).
- [x] `kopia/` subtree present with its `LICENSE`, `replace` directive
      resolves, Storj backend still registers — confirmed by
      `tools/mkrepo.sh` successfully building a working `kopia` CLI from
      the copied subtree and creating a real filesystem repository with
      it.
- [x] New repo has its own trimmed `always.md`-equivalent, a `.mcp.json`
      for narsil-mcp, a design doc excerpting `runbook.md` §4.1 (folded
      into a single new `runbook.md`, since the new repo has no separate
      `design.md` to begin with), and the 13 `kopia-paths-*` prompt files
      plus this issue's own file, all copied forward.
- [x] kopiabrowser's own copy of `gokopiafp/cmd/kopia-paths` +
      `gokopiafp/pathsindex` is left in place, untouched, once the new repo
      is verified working — confirmed via `git status` (clean) and a
      successful `go build ./...` in kopiabrowser's `gokopiafp` after the
      extraction. Their removal from kopiabrowser is
      [[056-remove-kopia-paths-from-kopiabrowser-history]], a separate
      issue, not part of this one's acceptance.
- [x] Memory/CLAUDE.md note added (or updated) recording that kopia-paths
      (now `declutter`) lives in `~/tools/kopiadeclutter`, so a future
      session doesn't keep looking for it inside kopiabrowser.

## Notes

### Decisions (resolved 2026-08-21, from discussion with the user)

1. **jj colocation**: colocated (`jj git init --colocate`), not pure jj —
   GitHub hosting and familiar `git log`/`git blame` stay available. The
   user also plans to use Tangled as the forge eventually, so the new
   repo's jj config should set `write-change-id-header = true` under
   `[git]` (either the repo-local jj config or `~/.jjconfig.toml`, decide
   which at execution time) so change IDs surface in a form Tangled can
   use. See Task §4 steps 4–5.
2. **History preservation**: real history, not a fresh untracked copy —
   via `git filter-repo`, but run **only against a disposable sibling copy**
   of kopiabrowser (e.g. a fresh `git clone` into `/tmp`), never against the
   real kopiabrowser repo directly. See Task §4 steps 1–2. This is also why
   this issue's own outstanding-changes commit had to land first: the
   sibling copy is only a trustworthy backup/basis if kopiabrowser's tree
   was clean when it was made.
3. **What happens to the code left behind in kopiabrowser**: left in place
   for now; its removal is its own separate issue,
   [[056-remove-kopia-paths-from-kopiabrowser-history]] (created alongside
   this one), to be done via `git filter-repo` run against kopiabrowser
   itself this time — which is why the user will make a full archival
   mirror of kopiabrowser before *that* issue's history-editing step, not
   before this one's (this one only ever filter-repos a throwaway copy).
4. **Binary/repo naming**: rename the binary `kopia-paths` → `declutter`
   (repo is `kopiadeclutter`, binary is `declutter`) as part of this
   extraction. Other functionality changes to the tool are forthcoming
   separately, not bundled into this rename.
5. **Cache-identity string** (`org.liqui.kopiabrowser` in `cache.go`):
   leave alone for now — probably wants to change eventually (to something
   kopiadeclutter-specific) but not worth doing as part of this issue.
6. **`infer.go`'s KopiaBrowser coupling**: leave as-is — the CWD-inference
   convenience for KopiaBrowser mounts stays a documented soft dependency
   on kopiabrowser's app-group ID (§Context), not generalized away.

### Done, 2026-08-21

Executed same-day. `~/tools/kopiadeclutter` exists, colocated jj+git, 39
carried-over commits, builds/tests/vets clean standalone (including
realrepo tests and a live `cache path` check against the real production
Storj repo, reusing the pre-existing cache unchanged). Module renamed to
`github.com/rjkroege/kopiadeclutter/gokopiafp`, binary renamed
`kopia-paths` → `declutter`. kopiabrowser itself untouched (`git status`
clean throughout, its own `gokopiafp` still builds). See Acceptance
criteria above for the itemized verification. [[056-remove-kopia-paths-from-kopiabrowser-history]]
is the deliberately-separate, not-yet-started follow-up.
