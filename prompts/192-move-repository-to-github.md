---
id: 192
title: "Move the repository's home to GitHub (github.com/rjkroege/kopiabrowser)"
status: open
priority: medium
type: chore
created: 2026-12-07
updated: 2026-12-07
tags: [repository, github, tangled, hosting, release]
related: [055, 112]
---

## Restart notes (2026-12-07)

**State.** Nothing started. Filed at the user's request ("relocate the
project (back to?) github").

**Read first:** this file; `README.md` (its "file bugs in the Tangled
webapp" line); `gokopiafp/go.mod` (module path and the kopia `replace`);
055 (where the Tangled plan came from, for kopiadeclutter).

**Decide before doing anything outward-facing (the user's calls):**
visibility (private or public), whether Tangled stays as a second
remote, and what to do with the inherited kopia history (below). Pushing
publishes; ask first.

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
