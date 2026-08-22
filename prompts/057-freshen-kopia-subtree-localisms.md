---
id: 057
title: Freshen the kopia/ subtree from the rebased `localisms` branch (adds cdnread backend)
status: done
priority: medium
type: refactor
created: 2026-08-22
updated: 2026-08-22
tags: [kopia-subtree, dependency-refresh]
---

## Goal

Bring `kopia/` (the vendored kopia fork, design.md §Q12/§4.1) up to date with
`/Users/rjkroege/tools/_builds/kopia`'s `localisms` branch, which was rebased
onto a newer upstream and gained a new storage backend (`cdnread`), and get
the build/test suite green again afterward.

## Context

`kopia/` was added as a single `git subtree add` commit (b75588a9, "Add kopia
subtree at kopia/ from better-storj") and, per design.md §Q12, has never been
locally modified since — confirmed this session via `git log b75588a9..HEAD
-- kopia/` (zero commits). `gokopiafp/go.mod` pulls it in via `replace
github.com/kopia/kopia => ../kopia`.

`/Users/rjkroege/tools/_builds/kopia` is a separate local clone of
`rjkroege/kopia`, currently on branch `localisms`. Its history had been
rebased, so the original subtree split-point commit
(`4df564ab07fefbc2c143c411f440e0841b5d780f`) no longer exists there —
`git subtree pull` was therefore not viable (no shared history to diff
against). Since `kopia/` had zero local patches to preserve, the freshen was
done as a wholesale content replace instead, matching the original one-shot
vendoring style.

## Task

1. Exported only the tracked `localisms` tree (`git archive localisms | tar
   -x`) — the working copy had untracked cruft (`.claude/`, `prompts/`, stray
   `guide` files) that must not leak into the vendored copy.
2. `rsync -a --delete` that export over `kopiabrowser/kopia/`, `git add -A
   kopia/`. Result: 986 files changed (44305+/17525-), including the new
   `repo/blob/cdnread/` backend. kopia's own `go.mod` moved `go 1.21` →
   `go 1.25.8`/toolchain `go1.25.13` — within range of the installed
   `go1.27.0`.
3. `cd gokopiafp && go mod tidy` — picked up the new transitive dependency
   graph cleanly (network-fetched, no proxy issues) and, as a side effect,
   pruned four stale direct requires (`bubbletea`, `lipgloss`, `go-isatty`,
   `modernc.org/sqlite`) left over from 055/056's kopia-paths extraction that
   nothing had re-tidied since. Confirmed via `grep -rl` that no `.go` file
   references any of them.
4. `go build ./...` surfaced two upstream API breaks from the rebase, fixed
   in gokopiafp (no kopia/ patches — per §Q12, fixes stay entirely on our
   side):
   - `fs.Symlink` gained a `Resolve(ctx) (fs.Entry, error)` method.
     `overlay.go`'s `cleanSymlink` (a thin delegator to the repo-backed
     symlink) needed a matching `Resolve` that forwards the same way its
     existing `Readlink` does. Upstream's own repo-backed `Resolve` just
     returns "not implemented" today, so this currently just propagates that
     — matches upstream behavior, forward-compatible if upstream ever fills
     it in.
   - `snapshotfs.NewUploader` moved to a new package,
     `github.com/kopia/kopia/snapshot/upload`, same signature. Fixed the two
     call sites: `gokopiafp/createsnapshot.go` and
     `gokopiafp/session/switch_test.go` (both only used `snapshotfs` for this
     one symbol, so the import was swapped outright rather than added
     alongside).
5. Verified: `go vet ./...` clean, `go build ./...` clean, `make libkopiafp`
   clean, `go test ./... -count=1` all green (session package's first
   `make test` run raced its own build cache against a concurrent build —
   a rerun and an uncached `-count=1` run both passed clean, not a real
   flake).

Deliberately **not run this session**: `make app` / `make release`. The
KopiaBrowser app + Provider extension were confirmed running (`ps aux`)
throughout — per runbook.md §0 ("Picking up a code change in the running
extension"), even a plain rebuild while the extension is running has
triggered a full stream reset before, not just a hard kill. `make libkopiafp`
only writes `build/libkopiafp.a`, a path the running process doesn't touch,
so it was safe; `make app` overwrites `app/build/Debug/KopiaBrowser.app` in
place, which was not attempted here.

## Acceptance criteria

- [x] `kopia/` matches `localisms`'s tracked tree exactly (verified via
      `git archive`-based export, not a raw working-copy copy).
- [x] New `cdnread` backend present under `kopia/repo/blob/cdnread/`.
- [x] `kopia/LICENSE` and overall top-level layout intact (only actual
      deletion: a stale `.gometalinter.json`, expected upstream cleanup).
- [x] `go build ./...`, `go vet ./...`, `make libkopiafp` clean.
- [x] `go test ./... -count=1` green across every gokopiafp package.
- [ ] `make app` / `make test-swift` / live-extension reload — **not done
      this session**, deliberately, because the extension was running. Do
      this as a follow-up next time the app can be safely quit first.

## Notes

- No `kopia/`-side patches were needed or made — both breaks were pure
  call-site fixes in `gokopiafp`, keeping design.md §Q12's "attempt to
  require none" stance intact.
- If `_builds/kopia`'s `localisms` branch gets rebased again, the same
  `git archive localisms | tar -x` → `rsync -a --delete` → `go mod tidy` →
  fix-forward-on-build-errors procedure applies; `git subtree pull` is not
  usable against that branch as long as it keeps getting rebased (no stable
  shared history with what's already split into this repo).
