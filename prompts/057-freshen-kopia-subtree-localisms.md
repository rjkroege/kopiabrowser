---
id: 057
title: Freshen the kopia/ subtree from the rebased `localisms` branch (adds cdnread backend)
status: done
priority: medium
type: refactor
created: 2026-08-22
updated: 2026-08-23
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
vendoring style. **Empirically verified, not just inferred**: ran
`git subtree pull --prefix=kopia /Users/rjkroege/tools/_builds/kopia
localisms` in a disposable scratch clone (never touched the real repo) —
it produced `CONFLICT (add/add)` on every file both trees happened to
share, because with no shared history git has no basis to tell "same file"
from "same path, unrelated content." Confirms this wasn't a stylistic
choice: `git subtree` genuinely cannot do an incremental update once its
source branch has been rebased past the recorded split point. So this was,
plainly, a re-vendor rather than a subtree pull — and carries no
`git-subtree-split:` trailer, so it doesn't restore subtree-pull viability
either; that would require the `_builds/kopia` side to stop rebasing
`localisms` (or cut a fresh branch merged forward from here).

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

6. Committed as three separate commits, per design.md §Q12's "kopia subtree
   changes always committed separately from main-tree commits": `a87e7f33`
   (kopia/ only), `7bd8d268` (the two API-compat fixes above + this file),
   `8ee5befe` (see below).
7. Full build + test + live restart, done as an explicit follow-up once it
   was safe to touch the running extension:
   - Checked for pending un-snapshotted work first. `store.bbolt` itself
     couldn't be read directly (`gokopiafp/store/store.go`'s `Store.Open`
     holds a persistent, non-`ReadOnly` `bolt.Open` — an exclusive flock for
     the entire mount lifetime, not just per-transaction — so `kvdump`
     structurally cannot open it while a domain is mounted; confirmed via 5
     consecutive `kvdump` timeouts, not a fluke). Used the extension log
     instead: last `stats snapshot` event was 12h prior with nothing since,
     `delta/` leftovers were static and 2 days stale — no evidence of
     pending dirty work, and even a crash would be safe regardless (delta
     content is durable on disk, recovered by the reconcile-on-open pass
     per runbook.md §4).
   - Quit the app gracefully (`osascript ... quit`, never `kill -9`); the
     `Provider.appex` process stays alive independently (system-managed,
     expected) until an explicit reload.
   - `make app` (Debug build, Go archive + Xcode) — succeeded.
   - `make test` — green (same as the earlier gokopiafp-only run).
   - `make test-swift` surfaced a **third, unrelated** pre-existing break:
     `EvictionSafetyTests.swift`, `ItemMappingTests.swift`, and
     `ExtensionTests.swift` all construct `FFIItem` by hand and none had
     been updated when `underGit` was added to `FFIItem.init` back in
     `5fbb4334` (prompts/049) — nothing to do with this session's kopia
     work, just latent breakage nobody had hit because `make test-swift`
     hadn't been run since. Fixed (threaded a default `nil`/`false` through,
     matching the existing optional-flag style) and committed separately as
     `8ee5befe`. Reran: 104/104 Swift tests pass.
   - Relaunched with `open KopiaBrowser.app --args --reload-domains`
     (`DomainModel.reloadExtension` — disconnect/reconnect, tells
     fileproviderd the extension is going away on purpose). Old
     `Provider.appex` process exited cleanly; new one came up immediately.
8. Storm-regression watch: used the `Monitor` tool with the long-run
   pattern from `prompts/skills-reconciliation-monitoring.md` (25 min
   `fileproviderctl dump` cadence against the live `Archive` domain,
   `3F087B9B-21C7-4078-A3F8-C3601C79A6D4`) for **~13 hours** post-restart.
   Result: `stream reset` flag — initially `yes` but pinned to the app-quit
   timestamp, not advancing — flipped to `no` on the 4th check and stayed
   there for the rest of the watch. Reconciliation count was flat for the
   first ~11 hours (fully idle domain overnight), then one real activity
   burst (+913 over two ticks, confirmed via the extension log as ordinary
   `item.get`/`dir.enumerate` browsing traffic, not a bulk op) that settled
   straight back to flat within one check — the textbook benign-spike shape
   per that skill file's checklist. `itemNotFound` throttled (🛑) count
   never moved off the documented benign floor of 1 the entire watch. User
   confirmed this as sufficient; monitor stopped by request.

## Acceptance criteria

- [x] `kopia/` matches `localisms`'s tracked tree exactly (verified via
      `git archive`-based export, not a raw working-copy copy).
- [x] New `cdnread` backend present under `kopia/repo/blob/cdnread/`.
- [x] `kopia/LICENSE` and overall top-level layout intact (only actual
      deletion: a stale `.gometalinter.json`, expected upstream cleanup).
- [x] `go build ./...`, `go vet ./...`, `make libkopiafp` clean.
- [x] `go test ./... -count=1` green across every gokopiafp package.
- [x] `make app` / `make test-swift` (104/104) / graceful live-extension
      reload — done as the follow-up, once the app was safely quit first.
- [x] Post-restart reconciliation-storm regression check: ~13h `Monitor`
      watch, no storm signal, `stream reset` settled to `no`, one real
      activity burst handled cleanly. 046/047's fix holds under the
      freshened kopia tree.

## Notes

- No `kopia/`-side patches were needed or made — both breaks were pure
  call-site fixes in `gokopiafp`, keeping design.md §Q12's "attempt to
  require none" stance intact.
- If `_builds/kopia`'s `localisms` branch gets rebased again, the same
  `git archive localisms | tar -x` → `rsync -a --delete` → `go mod tidy` →
  fix-forward-on-build-errors procedure applies; `git subtree pull` is not
  usable against that branch as long as it keeps getting rebased (no stable
  shared history with what's already split into this repo).
- Four commits total: `a87e7f33` (kopia/ subtree), `7bd8d268` (gokopiafp
  API-compat fixes + this file), `8ee5befe` (unrelated pre-existing Swift
  `underGit` test breakage, fixed because it blocked a clean
  `make test-swift`).
- `gokopiafp/cmd/kvdump`'s runbook.md §4 description ("read-only; safe
  against a live domain") is accurate about safety but not availability —
  worth a runbook clarification that it will reliably time out for the
  whole time a domain is mounted, by design, not just under contention.
  Not fixed here; flagging for whoever next reaches for `kvdump` against a
  live mount expecting it to just work.
