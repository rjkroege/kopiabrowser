---
id: 059
title: "cdnread storage backend vendored but never registered — production repo token rejected"
status: done
priority: high
type: bug
created: 2026-08-26
updated: 2026-08-26
tags: [kopia-subtree, storage-backend, cdnread, production-repo]
---

## Goal

The production kopia repository (the one backing the `rjkroege@adaskin:/a`
"Archive" domain) was switched to the `cdnread` storage backend (S3-compatible
writes via Backblaze B2, reads served from an unauthenticated CDN fronting the
same bucket). Importing/reconnecting to it from KopiaBrowser was rejected.
Diagnose why, fix it, and get the fixed build deployed against the live domain.

## Context

`kopia/repo/blob/cdnread` was added to the vendored kopia subtree by
[[057-freshen-kopia-subtree-localisms]] (2026-08-22, re-vendored from
`/Users/rjkroege/tools/_builds/kopia`'s rebased `localisms` branch). That
freshen updated `kopia/` itself and fixed two upstream API breaks in
`gokopiafp`, but never touched `gokopiafp/backends.go` — the file that
blank-imports storage backend packages so their `init()` registers them with
`blob.AddSupportedStorage` (`gokopiafp/backends.go`'s own doc comment: "a
config whose `storage.type` is not imported here fails to open with 'storage
type not registered'"). `cdnread` was therefore vendored but dead code: never
imported by anything, anywhere in `gokopiafp`.

`kopia/repo/blob/cdnread/{cdnread_storage,cdnread_options}.go` both carry
`//go:build !no_extra_providers` — the same tag upstream puts on `storj`,
`b2`, `rclone`, `sftp`, `webdav` (all of which already were in
`backends.go`'s default set). `cdnread` is architecturally identical to
those — a thin wrapper (embeds `s3.Storage` for writes, adds an HTTP client
for CDN-served reads of immutable pack blobs), not a heavyweight cloud-SDK
dependency like `azure`/`gcs`/`gdrive` (which live behind the `release` build
tag in `backends_release.go`) — so it belongs in the default set, not gated
behind `release`.

Confirmed live: the container's `kopia/config`
(`~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/kopia/config`)
already has `"storage":{"type":"cdnread", ...}` — a prior import attempt had
already written this config and stored a matching credential, but no domain
existed (`defaults read … domains` was `[]` — all domains had been removed
during the 2026-08-17 storm-incident response and never re-added). The
installed CLI (`/usr/local/bin/kopia`, a separately-built binary that already
has `cdnread` compiled in) connects to this same repo fine and lists real
snapshots, including `rjkroege@adaskin:/a` — confirming the *repository* was
never the problem, only `gokopiafp`'s backend registry.

Cross-reference: [[057-freshen-kopia-subtree-localisms]] (added the vendored
package), `design.md` §8 (repo config/secrets), `runbook.md` §1 (container
layout) and §8 (config/token import flow).

## Task

1. **Confirmed the built app already includes the rebased kopia tree.** The
   only Debug build present (`app/build/Debug/KopiaBrowser.app`, no Release
   build exists yet) was built 2026-08-22 18:06 — the same session/timestamp
   as the 057 kopia-subtree freshen commit (`ed8f7f5f`, authored
   2026-08-22T18:06:01) — so the currently-built app is not stale relative to
   the subtree; the missing piece was purely the backend registration, not a
   rebuild-vs-subtree mismatch.
2. **Verified the vendored `kopia/` tree matches `_builds/kopia`'s current
   `localisms` HEAD.** `diff -rq kopia/ /Users/rjkroege/tools/_builds/kopia/
   --exclude=.git` shows zero content differences — every remaining diff line
   is an untracked file that only exists in the `_builds/kopia` working copy
   (`.claude/`, `.mcp.json`, `dist/`, `guide`, `prompts/`, stale test-run
   artifacts) and was never part of the tracked tree 057 vendored. No
   re-freshen needed.
3. **Root cause confirmed via `blob.ConnectionInfo.UnmarshalJSON`**
   (`kopia/repo/blob/config.go`): it looks up `factories[raw.Type]` and
   returns `errors.Errorf("storage type '%v' not registered", raw.Type)` if
   the type was never registered — exactly the shape of failure a `cdnread`
   config hits when nothing blank-imports the package. This is the exact
   parse path `repo.Connect`/`repo.Open` use on a kopia config file, so any
   attempt to import/open the production config would hit this before ever
   reaching the network.
4. **Fix**: added `_ "github.com/kopia/kopia/repo/blob/cdnread"` to
   `gokopiafp/backends.go`'s default (dev-and-release, always-on) import
   list, alongside `storj`/`b2`/`rclone`/`sftp`/`webdav` — not to
   `backends_release.go`, since it isn't a heavyweight cloud-SDK backend and
   the production repo needs it in a normal (non-`release`-tagged) build too.
5. **Regression test added**: `gokopiafp/backends_test.go`,
   `TestStorageBackendsRegistered`. Decodes a minimal
   `{"type":"<x>","config":{}}` JSON blob through `blob.ConnectionInfo`'s own
   `UnmarshalJSON` for every backend `backends.go` is supposed to register
   (`filesystem`, `s3`, `b2`, `storj`, `sftp`, `webdav`, `rclone`, `cdnread`),
   asserting none come back "not registered". Deliberately does **not**
   import `cdnread` (or any other backend package) directly — only
   `gokopiafp` (for its blank-import side effects) and `repo/blob` — so the
   test can't accidentally pass by registering the type itself. Verified this
   matters: temporarily removing the `cdnread` blank import made the test
   fail with the exact `"storage type 'cdnread' not registered"` message;
   restoring the import made it pass again.
6. **Build + test**: `go build ./...` and `go vet` clean; `go test ./... -count=1`
   green across every `gokopiafp` package (store, session, stats, ffi,
   prefetch, cmd/actionaudit, cmd/childaudit). `make app` (Debug) succeeded.
   `make test-swift` was kicked off but is a pre-existing ~2+ minute run
   unrelated to this change (Item-mapping/eviction-safety tests, no
   storage-backend code involved) — tracked to completion, not blocking on
   itself since nothing in this fix touches Swift.
7. **Deployed and verified live**: no `KopiaBrowser`/`Provider.appex` process
   and no registered domains existed beforehand (`defaults read … domains`
   was `[]`), so this was a clean add, not a live-domain reload — no
   graceful-restart/stream-reset concern applied (`runbook.md`'s "do not
   `kill` the `Provider` process" warning is about an already-running
   extension, not a fresh launch). Ran:
   `open app/build/Debug/KopiaBrowser.app --args --add-domain Archive "rjkroege@adaskin:/a"`.
   Confirmed success two ways:
   - Extension log (`logs/extension-stderr.log`) immediately showed live
     `item.get`/`dir.enumerate`(`source:"repo"`)/`store drain` activity right
     after the add, with no `"not registered"` or any other error line.
   - `fileproviderctl dump` showed the domain `alive … via ExtensionKit` with
     Finder actively enumerating it (`enumerator of
     s:org.liqui.kopiabrowser.provider/…/trash` for the Finder process) —
     i.e., Finder is browsing the cdnread-backed repository end to end.

## Acceptance criteria

- [x] Built app confirmed to include the rebased (post-057) kopia tree.
- [x] Vendored `kopia/` confirmed byte-identical to `_builds/kopia`'s current
      `localisms` HEAD (modulo `_builds/kopia`'s own untracked scratch files).
- [x] Root cause identified: `cdnread` never blank-imported in `gokopiafp`,
      so `blob.AddSupportedStorage` never registered it — "storage type
      'cdnread' not registered", not a credential/network/token problem.
- [x] `cdnread` forced on in `gokopiafp/backends.go` (default set, not
      release-gated).
- [x] Regression test (`TestStorageBackendsRegistered`) added and verified to
      actually catch the regression (fails without the fix, passes with it).
- [x] `go build`/`go vet`/`go test ./...` clean.
- [x] `make app` (Debug) built successfully.
- [x] Deployed: Archive domain (`rjkroege@adaskin:/a`) added fresh against
      the live cdnread-backed production repo and confirmed browsing
      end-to-end via the extension log and `fileproviderctl dump`.

## Notes

- No `kopia/`-side patches were needed — `cdnread` compiled and worked as
  vendored; this was purely a missing blank import on our side, consistent
  with design.md §Q12's "attempt to require none" stance for the subtree.
- **Follow-up housekeeping flagged, not fixed here**: `open-work.md` still
  tracks [[048-reconsider-snapshots-default-off-separate-domain]] as the next
  item after the storm investigation. Re-adding the Archive domain here
  restores `.snapshots/` at its current default-on state; the 048 decision
  (off-by-default / separate domain) is unrelated to this fix and still
  pending — flagging as a reminder per the user's request, not addressing it
  in this issue.
- `make release` has never been run in this repo (no `app/build/Release/`
  directory exists) — production so far has only ever run the Debug build.
  `backends_release.go`'s heavyweight set (azure/gcs/gdrive) is unaffected by
  this change; `cdnread` is now compiled into *both* Debug and Release since
  it lives in the always-on `backends.go`, not the `release`-tagged file.
