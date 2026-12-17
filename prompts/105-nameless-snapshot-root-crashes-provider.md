---
id: 105
title: "A snapshot whose root entry has no name crash-loops the Provider"
status: done
priority: high
type: bug
created: 2026-10-12
updated: 2026-10-12
tags: [crash, fileprovider, hydrate, root-item, declutter, synthetic-snapshot]
---

## Goal

Mounting a snapshot whose manifest `rootEntry` has no `name` should work. Today
`Provider.appex` aborts on the first `item(for: .rootContainer)` and
`fileproviderd` relaunches it in a loop, so the domain never loads.

## Context

- Trigger: manifest `877c4a41524474ed0efd01eca8261ab6`, source
  `declutter@synthetic:/all-pdfs`, root object
  `k2cc12ff0957902d31298ea0551d2d7c0`, created 2026-10-11 20:01 JST by the
  `declutter` tool (`~/tools/kopiadeclutter`), which builds custom snapshots
  showing selected subsets of the repository. The kopia CLI lists and reads it
  without trouble.
- Root-item hydration: design.md §5.1/§5.2; `gokopiafp/store/store.go`
  `Store.Hydrate`; `gokopiafp/session/session.go` repo.open hydration (around
  line 814).
- Swift item mapping: `app/KopiaExtension/Item.swift:26`
  (`var filename: String { ffi.name }`).

## Evidence (2026-10-12)

- The domain exists, and every Provider launch opens it successfully:
  `opened domain all-pdfs @ Oct 11, 2026 at 20:01 handle 1 base 877c4a41…`.
- About 3.5 s later, each launch hits this fault in the unified log:
  `[CRIT] Provider org.liqui.kopiabrowser.provider returned invalid item
  <KopiaExtension.Item …> with identifier NSFileProviderRootContainerItemIdentifier,
  missing filename.`
- Crash reports `~/Library/Logs/DiagnosticReports/Provider-2026-10-12-*.ips`
  (33 of them between 03:59 and 04:38, still going at 04:40): `SIGABRT` in
  `__assert_rtn` ← `__FILEPROVIDER_BAD_ITEM_MISSING_FILENAME__` ←
  `-[FPItem initWithVendorItem:…]` ← `Extension.item(for:request:completionHandler:)`.
- The manifest's `rootEntry` (from `kopia snapshot list --all --json`):
  `{"type":"d","mode":"0755","mtime":"2026-10-07T00:34:09…","obj":"k2cc12ff…"}`
  has **no `name` key**. Every snapshot the kopia uploader makes sets
  `rootEntry.name` to the source path's basename (`MediaStore`, `user2`, …).

## Root cause

`Store.Hydrate` copies `rootEntry.name` into the root record unchanged
(`rec.Name = de.Name`), so the root record's name is `""`. Swift passes it
through as `Item.filename`. FileProvider asserts that every item, including the
root container, has a non-empty filename, and aborts the process. Nothing else
about the snapshot is a problem: the open, the keychain read and the repository
fetches all succeed before the crash.

## Task

1. Go: in `Store.Hydrate`, when the root DirEntry's name is empty, fall back to
   a non-empty name: the basename of the source path (or of the subpath for a
   subpath domain), and `"root"` if that is empty too (source path `/`).
   Hydrate does not currently receive the source, so the caller in
   `session.go` passes it, or the fallback happens there before Hydrate.
2. Swift (defence in depth): `Item.filename` never returns `""`. For the root
   container, fall back to the domain display name.
3. Regression test: a Go test that hydrates from a root DirEntry with no name
   and asserts that the root record (and `repo.open`'s `root` item) has a
   non-empty name.
4. The `declutter` side (separate repo, separate change): set
   `rootEntry.name` to `path.Base(source.path)` (`all-pdfs`) the way the kopia
   uploader does. KopiaBrowser must still tolerate a nameless root, because
   other tools may write one.

## Acceptance criteria

- `go test ./store/... ./session/...` is green and includes the
  nameless-root test.
- After a graceful redeploy (kopiabrowser-deployment skill), the
  `all-pdfs @ Oct 11 20:01` domain browses in Finder, no new
  `Provider-*.ips` reports appear, and the `missing filename` fault is gone
  from the log.

## Notes

- **Immediate mitigation:** while the crash loop runs, `fileproviderd`
  relaunches the Provider every ~4–60 s and each launch reopens the
  repository over the network. Remove the `all-pdfs` domain (app UI or
  `--remove-domain-id`) until the fix is deployed. Removing it is safe: it is
  a read-only pinned-manifest domain with no local edits.
- **Second oddity in the same snapshot, not the cause of this crash:** the
  `unknown-date` directory's mtime is `1754-08-30T22:43:41.128654848Z`, which
  is `time.Unix(0, math.MinInt64)`, an int64-nanosecond underflow sentinel
  (most likely the declutter tool encoding a zero/unknown time). Check that
  directory after the fix lands, since Swift `Date` conversion of that value
  is untested. Better still, have declutter write a sane time.
- Kopia's `snapshot.DirEntry` does not require `name` on a root entry, so
  this is a valid manifest that we mishandle. It is not a malformed one.

## Deploy log (2026-10-12)

- Crash loop stopped 04:47 JST by removing the `all-pdfs` domain
  (`--remove-domain-id 776F5185-…`).
- Go fix (Task 1 + 3) in `12806eea`; `go test ./...` green. Swift fallback
  (Task 2) not done yet.
- With every domain unmounted, `make release` built, notarized and stapled
  `dist/export/KopiaBrowser.app` at `12806eea766d` (build 3331); `spctl`
  says `accepted, source=Notarized Developer ID`. The make run then failed
  signing the `.dmg`: the login keychain holds two identical
  "Developer ID Application: Robert Kroeger (L3UL39T9CD)" identities
  (`B1BA7955…`, `630B034C…`), so codesign calls the name ambiguous.
  The app is fine; the dmg is unsigned.
- The archive step registered its intermediate copy
  (`DerivedData/…/ArchiveIntermediates/…/KopiaBrowser.app`) and pluginkit
  picked *that* as the Provider. Unregistered it and re-registered
  `dist/export` with `lsregister -f -R -trusted`. Also unregistered 74 stale
  LaunchServices records for app bundles inside the long-gone
  `CloudStorage/KopiaBrowser-lifestages` mount.
- **Verified 2026-10-12:** the all-pdfs snapshot was re-added and browses in
  Finder (confirmed by the user); no `Provider-*.ips` after 04:47 and no
  `missing filename` fault in the log. Closed.
- Not done, by decision: Task 2 (Swift fallback for an empty root filename)
  is left out, since the Go fallback guarantees a name for every new store.
  Task 4 belongs to the declutter repo.
