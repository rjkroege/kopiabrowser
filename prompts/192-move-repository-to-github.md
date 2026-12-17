---
id: 192
title: "Move the repository's home to GitHub (github.com/rjkroege/kopiabrowser)"
status: in-progress
priority: medium
type: chore
created: 2026-12-07
updated: 2026-12-17
tags: [repository, github, tangled, hosting, release]
related: [055, 112]
---

## Restart notes (2026-12-16): do this next

**State.** Nothing started. Last session closed 191 (merged main
899d1427) and filed 196; main is at bcb0f7ee, clean, nothing pushed.
Host runs Release build 3810; nothing about this issue touches the app,
the host deploy, or the VM.

**Read first:** this file to the end; `README.md` line 25 ("Or file bugs
in the Tangled webapp."); `gokopiafp/go.mod` (module path and the kopia
`replace`); 055 (where the Tangled plan came from).

**Facts re-checked 2026-12-16** (they supersede the counts below):
- `origin` = Tangled, last pushed 2026-09-23. Local main is **487
  commits ahead** of `origin/main`; 3,816 commits on main; 33.3 MiB
  packed; no tags.
- `origin/readme-improvements` is **not merged**: 3 commits ahead of
  main. Look at it before deciding (merge, push as a branch, or drop).
- Local branches not merged into main (one commit each unless noted):
  `099-measure-cold-warm-walk-and-random-read-performance` (18),
  `106-picker-discovers-new-sources-without-restart`,
  `107-track-working-set-size-of-mounted-subtree`,
  `108-analyze-removing-rebase-single-writer-mutable-top`,
  `release-sign-dmg-with-app-cert`, `swift-format-all`. Decide which
  to push; `fix-191-progress` is merged and can be deleted.
- One worktree only (the main checkout); `~/tools/kopiabrowser-126` is
  gone.
- `gh` is logged in as `rjkroege` (https, keyring).
  `rjkroege/kopiabrowser` doesn't exist yet.
- No secret scanner installed (`gitleaks`, `trufflehog` absent). If the
  repository is to be public, install one (for example with pixi, see
  the pixi skill) and scan the whole history before the first push.

**Ask the user first (outward-facing; pushing publishes):**
1. Private or public.

public

2. Keep Tangled as a second remote, or retire it.

retire it after 

3. Full history (kopia's included), or not. Recommended: keep it,
   plain repository (not a fork: `rjkroege/kopia` already is one).

keep it all.

4. Which branches to push (see the list above), and what to do with
   `readme-improvements`.

push main.


Then follow "Task" below: scan if public, `gh repo create`, add the
remote, push, repoint `origin` (rename Tangled to `tangled` if kept),
fix README line 25, and record the result here as an Update section.

## Where it is now (checked 2026-12-07)

- `origin` is Tangled: `git@tangled.org:did:plc:obabftwigq6odo2zsfzj2hyl`.
  Remote branches: `main`, `readme-improvements`. `origin/main` was last
  pushed 2026-09-23; local main is **438 commits ahead** of it.
- There is no `github.com/rjkroege/kopiabrowser` (`gh repo view` can't
  resolve it). "Back to" GitHub is only half true: the code has always
  *said* GitHub. The Go module path is
  `github.com/rjkroege/kopiabrowser/gokopiafp`, and the kopia fork it
  depends on is `github.com/rjkroege/kopia` (`replace` in `go.mod`, 112).
  The repository itself started as a fork of kopia, whose upstream is on
  GitHub.
- Size: about 34 MiB packed, 3,767 commits on main (3,795 on all refs).
  Most of the history is kopia's: the oldest commit is `d3a68a70`
  (2016-03-21, kopia's "initial"), and the authors are mostly kopia's
  contributors and dependabot. The user's own commits start 2021-02-18.
- No tracked file looks like a credential (no `.p12`, `.mobileprovision`,
  `.env`). The team ID `L3UL39T9CD` and the notary profile *name* appear
  in the tree; neither is a secret, but scan before any public push.
- The sibling `~/tools/kopiadeclutter` is also on Tangled (its own DID).
  Moving it is a separate decision, not part of this issue.

## Task

1. **Decisions (user):**
   - Private or public. Public needs the scan in step 2 first.
   - Keep Tangled as a second remote (push to both), or retire it.
   - Keep the full history (kopia's included), or not. Keeping it is the
     simplest and keeps `git blame` into kopia code; GitHub shows it as
     an ordinary repository, not a fork of kopia/kopia, unless created
     as a fork. A fork of `kopia/kopia` would collide with the existing
     `rjkroege/kopia` fork (GitHub allows one fork per account), so
     create a plain repository.
2. **Scan before the first push:** `gitleaks detect` (or similar) over
   the whole history, and a look at `prompts/` for anything that names
   private people, paths or data the user wouldn't publish (the issue
   files quote real folder names from the user's own repositories, e.g.
   lifestages' top-level folders). Matters only if public.
3. **Create and push:** `gh repo create rjkroege/kopiabrowser --private`
   (or `--public`), add it as a remote, push `main` and any branches
   worth keeping (`readme-improvements` on Tangled: check whether it's
   merged). Push tags if any.
4. **Repoint:** make GitHub `origin` (rename Tangled to `tangled` if it
   stays). Update `README.md`'s bug-filing line. The worktrees
   (`~/tools/kopiabrowser-126`, `.claude/worktrees/*`) share the repo's
   remotes; nothing to do there.
5. **Optional, separate follow-ups:** GitHub Actions for `make test`
   (macOS runner; the fixture-backed tests need `tools/mkrepo.sh`; Swift
   and VM tests can't run there), and whether issues stay in `prompts/`
   (they should: every restart note and decision lives there) or are
   mirrored.

## Acceptance criteria

- `github.com/rjkroege/kopiabrowser` exists with the chosen visibility,
  and its `main` matches local main.
- `git remote -v` shows GitHub as `origin`; Tangled kept or removed as
  decided.
- README names the new place to file bugs.
- If public: the scan ran, and its findings were resolved or accepted by
  the user.

# Additional Tasks

- create a "release flow" tool that uses git-lfs to push the notarized version with
release notes


## Update 2026-12-17: moved to GitHub

- `https://github.com/rjkroege/kopiabrowser` exists: public, a plain
  repository, only `main` pushed. It is now `origin`.
- **History rewritten before the push.** Names of people and some private
  folder names were replaced in every commit from 2026-08-12 on
  (`git filter-repo`, files and messages). Commit IDs from there on
  changed; earlier ones, including kopia's, didn't. The graph, dates and
  commit count are the same, so bisecting works.
- **Old history:** the private archive
  `~/tools/kopiabrowser-private.git`. It also holds the unmerged branches
  and one stash. `rewrite-commit-map.txt` in it maps old IDs to new.
  **Never push from it.** To reuse a branch from it, move the changes over
  as a patch, so the old history doesn't come along.
- Commit IDs quoted in the issue files were updated. Builds and `.dmg`
  files made before today still carry old revisions: look them up in the
  map.
- gitleaks over the whole history: 30 hits, none a live secret (29 in
  kopia contributors' commits, one false alarm in issue 127).
- Checked: `make test` passes; the affected Go tests give the same results
  at all six commits that changed the rewritten test files. Swift wasn't
  rebuilt, because nothing under `app/` changed.

**Left to do**

1. Tangled: the user deletes the repository there. Its `main` still has
   the old history with the names in it. `readme-improvements` has nothing
   main lacks except one reworded line.
2. Release flow (Additional Tasks). Suggested: GitHub Releases rather than
   git-lfs. Then replace README's Google Drive download link.
