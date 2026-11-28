---
id: 189
title: "A package modify that fails part-way leaves the package half-imported, and the next snapshot commits it"
status: done
priority: high
type: bug
created: 2026-11-27
updated: 2026-11-28
tags: [package, writer, snapshot, data-integrity]
related: [181, 182, 139, 074]
---

## Seen live (host, 2026-11-27, Release 1d18df45)

The user started `virtual-machines/Debian 11 (Xfce).utm` from the r/w
"software" domain. fileproviderd sent `modifyItem i18 fields=1
contents=true` for the package (182 reports a `.utm` as one item), and
every attempt failed after ~15 ms:

    replacing package contents: removing xattr "com.apple.quarantine" of
    cloned delta content: operation not permitted

(181 part 1's clone path tried to strip the quarantine xattr off a cloned
member; the sandboxed writer may not. Fixed separately on
`fix-181-quarantine`, 2e5233a2: the strip is best-effort.)

Two metadata-only modifies of the same package (`fields=8` last-used
date, `fields=128` mtime) had succeeded just before and scheduled the
debouncer. The debounce snapshot at 16:46:55 (manifest 4b6e8cd6, source
`rjkroege@adaskin:/a`) recorded the package as **0 files, 2 dirs**: the
`.qcow2`, `efi_vars.fd`, `config.plist`, `screenshot.png` and
`snapshots.plist` are missing from it. The store after that held only an
empty `Data` directory under i18. Finder showed an error badge on the
bundle while fileproviderd retried. The local bundle was intact; it was
cloned to `~/kopiabrowser-181-backup/` before anything else was done.

## Problem

`replacePackageContents` (`session/package.go`) deletes every child of
the package, then calls `importTree`. Any error in `importTree` (this
EPERM, ENOSPC, a member vanishing mid-walk, a read error) returns with the
children deleted and the import half done. Nothing rolls back, and the
op's failure doesn't stop a snapshot: any other successful op schedules
the debouncer, and the session close flush commits too. The snapshot then
records the package as whatever was imported before the error.

## Options

1. **Import first, swap after.** Build the new tree under a hidden
   staging parent (or in memory), and only on success delete the old
   children and reparent the new ones, under `muPackage`. On failure,
   delete the staging tree; the package stays as it was.
2. **Block commits of a package mid-replace.** Mark the package
   "replacing" in the store before clearing it and clear the mark on
   success. The overlay serves the Base (last committed) tree for a
   marked package, and a failed replace leaves the mark, so snapshots keep
   the last good version until a retry succeeds.

(1) is cleaner; (2) is smaller. Either needs the failure to leave the
package as it was before the modify.

## Verify

- Go test: a package modify whose `importTree` fails part-way (a hook
  that fails on the Nth member) leaves the package's children and the
  next snapshot exactly as before the modify; a retry that succeeds
  replaces them.
- Same for a failure in the first member and in the last.
- §10 gate.

## Recovery of the host's Debian bundle

After the fixed build is on the host: copy
`~/kopiabrowser-181-backup/Debian 11 (Xfce).utm` back into
`virtual-machines/` in the mount (replacing the empty package), let it
commit, and check the snapshot has every member at the right size.
Snapshots before 4b6e8cd6 still have the bundle as of its previous
commit.

## Update 2026-11-27: fix (branch fix-189, 85065c76)

Both options were needed, because a snapshot could also catch a replace
that *succeeds*. The overlay lists each directory's children lazily while
the upload runs (`overlay.go`, `ChildrenOf` in the directory iterator),
and snapshots never took `muPackage`.

- **Import first, swap after** (`replacePackageContents`): the bundle is
  imported into a hidden directory inside the package
  (`.kopiabrowser-replacing-<ns>-<n>`). Only once that has worked are the
  old children deleted and the staged ones `Rename`d up, then the staging
  directory is removed. A failed import deletes the staging tree and
  leaves the package as it was.
- **Exclusion** (`createSnapshotChecked`): `muPackage.RLock` across the
  upload and its commit. A snapshot waits for a replace in flight and a
  replace waits for an upload. Nothing in the snapshot path takes
  `muPackage` again (checked), so a writer waiting on it can't deadlock a
  snapshot. Cost: a package modify that arrives during a long upload
  waits for it (the same as `package.materialize` already did).

Tests (`session/package_atomic_test.go`):
- `TestPackageModifyFailingPartWayChangesNothing`: an import failing at
  the 1st, 3rd and 6th entry (`importEntryHook`) leaves no staging
  directory, materialize returns the old tree, the snapshot that another
  item's edit triggers has the old tree, and a retry replaces it.
- `TestSnapshotDuringPackageReplaceSeesWholeTree`: a snapshot started
  mid-replace records the whole new tree.
Mutation checks: without the RLock the second test's snapshot recorded
the staging directory inside the package; with the old clear-first order
the first test's failed import left the package empty.

## Update 2026-11-28: gate and actionaudit pass on 95176a37

§10 gate PASS: `go test -race -timeout 30m ./session/ ./store/` (about
12 min, over Go's 10-minute default timeout), `make test`,
`vm-test-swift ARGS=--fixture` (ext 224/1 skipped/0 failures, app
104/0), `vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e`, `vm-fixture`.

actionaudit over a live package modify on the guest: `R189.rtfd`
(`TXT.rtf` + a 50 MB `attach/blob.bin`) ditto'd into the mount (an
`.rtfd` is a package to fileproviderd; a `.t182vm` ditto'd in was
handled as a folder), then `TXT.rtf` rewritten and 1 MB of `blob.bin`
rewritten in place: `item.modify package ok`, 2 uploads,
**0 UNEXPLAINED, 0 MISMATCH**, 6 MISSING. The MISSING are the children of
the new package (first upload) and the package's directories, re-created
by the replace (second upload): the usual diff blind spots. Snapshot
49baf901 has `TXT.rtf` = v2, `blob.bin` with the mount's SHA-1
(570337d4c71b), and no staging directory.

## Closed 2026-11-28

Merged into main as 27b48d0d and deployed in host Release ffec32b4 (build
3726) with 181 part 2. On the host's Debian run on 3726 both package
modifies succeeded, and no snapshot ran while the package was held. Closed with
181.
