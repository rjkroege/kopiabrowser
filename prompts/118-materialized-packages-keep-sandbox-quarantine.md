---
id: 118
title: "Materialized package files carry the sandbox's com.apple.quarantine: write them the way plain-file fetches are written"
status: done
priority: medium
type: bug
created: 2026-10-31
updated: 2026-11-04
tags: [package, quarantine, xattr, sandbox, materialize, prefetch-cache]
---

## Summary of existing text (2026-11-03)

- **Bug.** Every file `package.materialize` writes (fetchContents for a
  package) comes back with `com.apple.quarantine = 0086;<time>;Provider;`.
  Plain files fetched through the prefetch cache (`content.ensure` + APFS
  clone into `NSFileProviderManager.temporaryDirectoryURL()`) do not.
  Harmless for a `.nib`; a materialized `.app` would be Gatekeeper-quarantined.
- **Stripping from inside the Provider failed** (115, both commits reverted):
  `Lremovexattr` on the restore root gave EPERM and failed every package
  fetch; with EPERM tolerated, the tag was still there and the strip logged
  nothing, so it found no `Provider` tag when it ran. Where and when the tag
  is added is not established.
- **Plan in the text:** first find where the tag comes from (Task 1), then
  build packages the way that avoids it: restore into an untagged location
  and clone the tree out (2a), or assemble the package from cache clones
  (2b), or document the limit in design.md Q5 (2c). Keep a stored
  quarantine with another agent, and keep removing the package mark.
- **Landed since 2026-10-31:**
  - 113 closed (64bb030e, live 2026-11-03 on `debugexercise`): import stores
    a package's BSD flags and birth time; restore treats a flag or birth time
    it can't set as a warning. Live, an evicted package came back `hidden`
    and born 2020, and still quarantined. 118 is the remaining gap.
  - 115 closed: EvictHierarchy evicts a package as one item, so a package
    can be evicted and re-read on demand. `FileManager.evictUbiquitousItem`
    also works for this (used in 113's live check).
  - 112 merged: restore writes stored xattrs, so a real quarantine (e.g.
    `…;Safari;…`) overwrites the sandbox's tag on that file.
  - 119 merged; 116/117 closed (unrelated to the tag).
- **Stale doc:** design.md Q5 "Limits" still says the quarantine is
  stripped by prompts/115 ("prompts/115 strips it"). It isn't; fix that line
  as part of 118 whatever the outcome.

## Step 1 results (2026-11-04, live on `debugexercise`)

Throwaway build `f40209e5` (branch `q118-instrument`, never merged;
signed + notarized release, Go logging forced on) logged the raw
`Lgetxattr`/`getxattr(com.apple.quarantine)` at each stage. Re-read of
`Gap113b.nib` (i2) after Evict Downloaded Files, 05:15:14, and of plain
file `pupu` (i6), 05:18:58:

| Where | quarantine |
|---|---|
| Package tree right after `restore.Entry` (scratch dir, Go) | `0086;6aeb05b2;Provider;` on root and every file |
| Same tree as handed to fileproviderd (Swift) | same |
| 2a prototype: restored into `<store>/q118/` in the App Group | same, root and every file |
| 2a prototype: `clonefile` of that tree | same (clone copies the xattr) |
| Empty scratch file `makeScratchFile` creates | `0086;…;Provider;` |
| Prefetch cache file `<store>/prefetch/i6` on creation | `0086;6aeb0692;Provider;` |
| Its `copyItem` clone handed to fileproviderd | same |
| **Mount:** `pupu` | **none** (`com.apple.macl`, `com.apple.provenance` only) |
| **Mount:** `Gap113b.nib` (package root) | **none** |
| **Mount:** `Gap113b.nib/{classes,info,keyedobjects}.nib` | **`0086;6aeb05b2;Provider;`** |

Conclusions:
- The sandbox tags **every file the Provider creates, at creation**,
  whatever the location (its temp dir or the App Group). fileproviderd
  doesn't add it. Go can read it.
- 115's strip was not early. 3d95b6e5 ran as a release build with Go
  logging off, so its `sandbox kept` line (EPERM) was never written. The
  "no line logged" evidence in Context below is void.
- The plain-file path is not clean at the source: cache file and clone are
  tagged. **fileproviderd drops the tag on the top-level item it imports**
  (file or package root; quarantine is a syncable xattr, 112, so it
  likely applies the item's `extendedAttributes` instead). Inside a
  package it keeps the on-disk xattrs, so the descendants keep the tag.
- So **2a and 2b can't work**: any file the Provider creates is tagged.
  Remaining: overwrite (not remove) the tag with a value Gatekeeper
  ignores, if the sandbox allows it (untested: 112 never confirmed that
  restore's write of a stored quarantine replaces the sandbox's); else 2c.

**Overwrite probe (2026-11-04 05:28, build `239d885c`, same branch).**
Right after restore, on each file of `Gap113b.nib`, `Lsetxattr` of a
replacement quarantine, and `Lremovexattr` on the root:

| Target | Write | Result | Read back / on the mount |
|---|---|---|---|
| root | remove | EPERM | `0086;00000000;Provider;` |
| `classes.nib` | `0000;…;Provider;` (no flags) | EPERM | `0086;6aeb08cd;Provider;` |
| `info.nib` | `0080;…;Provider;` (sandbox+hard bits off) | EPERM | same |
| `keyedobjects.nib` | `0081;…;Safari;` (as a Safari download) | EPERM | same |

- **The sandbox refuses every change to the quarantine it set**, removal
  or overwrite, whatever the new value. Nothing the Provider can do to a
  file it created changes the tag.
- **Consequence for 112:** restore can't write a stored quarantine either.
  The fork's restore treats a refused xattr as a warning
  (`snapshot/restore/local_fs_output_attrs.go` `o.warnings.add`), so the
  package still materializes, but inside a package the stored value (e.g.
  `…;Safari;…`) is lost and the sandbox's `…;Provider;` comes back
  instead. A plain file's quarantine reaches fileproviderd through
  `Item.extendedAttributes` (it is syncable, 112), not through the file, so
  it should be unaffected (not checked live).
- **Outcome so far (superseded below): 2c.** No location, copy method or overwrite avoids the tag.
  Documented in design.md Q5 "Limits". Untried, and outside the Provider:
  fileproviderd moving the tree in is the only step that could drop it,
  and it does so only for the top-level item.

**iCloud Drive comparison (2026-11-04 05:32).** An untagged `Q118.app`
and `Q118.nib` (both packages, `fpfs#P`) and a `plain.txt` in
`iCloud Drive/q118-test/`: uploaded, `brctl evict`, re-read. **No
`com.apple.quarantine` anywhere**, top level or inside the packages.
iCloud's `com.apple.CloudDocs.iCloudDriveFileProvider.appex` is sandboxed
too, but has two entitlements ours lacks:
`com.apple.security.files.user-selected.executable` (public) and
`com.apple.security.temporary-exception.sbpl = (allow qtn-user)`.

**Entitlement test 1 (05:40, build `b9425a39`, branch `q118-instrument`).**
`com.apple.security.files.user-selected.executable = true` on the
Provider (debug + release entitlements). Notarized and accepted
(`spctl`: Notarized Developer ID), and in the running Provider's signature.
**No change:** files still created tagged `0086;…;Provider;`, remove and
all three overwrites still EPERM, mount copy still tagged. Why, from
`/System/Library/Sandbox/Profiles/application.sb` (lines 308–313): that
entitlement grants `qtn-exec-no-quarantine`, a different operation, and
only under a `com.apple.app-sandbox.read-write` extension (user-selected
files), which our temp dir and App Group aren't. `qtn-user` appears in
exactly one system profile, `nsurlsessiond.sb:136`
(`(allow file-read* file-write* qtn-user download-store)`); the app
sandbox (`application.sb`, `container.sb`) never grants it.

**Entitlement test 2 (05:50, build `a1e916e8`, same branch), with the
user's OK.** `com.apple.security.temporary-exception.sbpl = (allow
qtn-user)`. Notarized and accepted, in the running signature.
**Fixed:** files come out of `restore.Entry` with no quarantine
(`attribute not found`), and the mount shows only `com.apple.provenance`
on `Gap113b.nib/{classes,info,keyedobjects}.nib`. Removing or writing a
quarantine is still EPERM (probe: remove, `0000;…;Provider;`,
`0081;…;Safari;`). So no strip code is needed, and a stored quarantine
inside a package still can't be restored (now: comes back untagged, not
Provider-tagged).

**Correction (06:10, build `0992c6c1`, branch `118-qtn-user`).** Test 2's
build still had test 1's `files.user-selected.executable`. The fix branch
shipped `(allow qtn-user)` alone, and live the package files came back
`0082;6aeb12bd;Provider;` (hard bit 0x04 gone, sandbox bit 0x02 kept).
So both entitlements are needed:

| Entitlements | Package files on the mount |
|---|---|
| neither | `0086;…;Provider;` |
| `user-selected.executable` only | `0086;…;Provider;` |
| `(allow qtn-user)` only | `0082;…;Provider;` |
| both | none |

**Closed 2026-11-04 06:15:** release build `f876e222` (both
entitlements, notarized) live on `debugexercise`; after Evict Downloaded
Files and a re-read, `Gap113b.nib/{classes,info,keyedobjects}.nib` show
only `com.apple.provenance`, no quarantine; `stream reset: no`.

**Outcome (2026-11-04):** ship both entitlements, no code. Branch
`118-qtn-user`: the two entitlements (debug + release), a `PLATFORM-SPECIAL`
comment in `Provider.entitlements` and `materialize.go`, README
"Platform-specific: the quarantine exception" (macOS Developer ID only;
iOS and a store build need their own handling), design.md Q5. Acceptance:
"no Provider quarantine" met live; "a stored quarantine with another agent
still comes back" is **not achievable** inside a package (sandbox refuses
the write) and is recorded as a limit instead. Deployed and
re-checked live (see "Closed" above).

## Going-forward proposal (2026-11-03)

- **Step 1: instrument, don't fix yet** (one throwaway build, kept off main).
  - `gokopiafp/materialize.go` `Repo.Materialize`: right after
    `restore.Entry`, log `Lgetxattr(com.apple.quarantine)` raw (value or
    errno) for `destDir` and for the first few files under it. The 115 strip
    may have been blind rather than early: a sandboxed process may be unable
    to read the tag, or the agent match may have missed. The raw log tells
    these apart.
  - Same build: in `gokopiafp/prefetch/cache.go` (the `os.OpenFile` that
    creates the sparse file) log `Lgetxattr` on the new cache file, and in
    `DomainSession.cloneForCompletionHandler` (Swift) log the clone's
    `com.apple.quarantine` via `getxattr` before returning. This answers
    whether the Provider's own files in the App Group container
    (`<StateDir>/<store>/prefetch/`) are tagged, and whether the clone
    carries or drops a tag.
  - Throwaway prototype in the same build: restore the package into a
    directory under the App Group state dir (next to `prefetch/`), log its
    quarantine, then `clonefile`/`copyItem` the tree into the scratch
    directory and log again. This tests option 2a directly.
- **Live run with the user** (I don't touch the mount myself): on
  `debugexercise`, or a scratch domain, evict a package with
  `FileManager.evictUbiquitousItem` (or Evict Downloaded Files) and re-read
  it. Also evict and re-read a plain file. The user runs `xattr -l` on the
  mount's copy (test subtree only, no `find`), and we compare with the
  logged values above. Check `ps aux` and the deployment skill before
  rebuilding.
- **Decide from the evidence:**
  - Tag absent under the App Group dir and absent after the clone: adopt 2a.
    `Materialize` takes a staging dir under `StateDir` (new arg from
    `opPackageMaterialize` in `session/package.go`), restores there, removes
    the package mark, then `unix.Clonefile` (or Swift `copyItem`) into
    `destPath`, and deletes the staging tree in a `defer`. Clonefile copies
    xattrs, flags and times, so 113's results should carry over; verify.
    Package bytes still bypass the 64-file prefetch cache (113 note).
  - Tag present on everything the Provider creates, wherever it is: try 2b
    only if the cache file itself is untagged (cache-file clones would then
    be the only clean source; directories remain the question). Otherwise
    take 2c: record the limit and the logged evidence in design.md Q5, and
    close.
  - Tag added only after fileproviderd moves the tree in: also 2c; nothing
    the Provider does before the completion handler can help.
- **Tests (Go, no live mount):** for 2a, extend
  `TestPackageMaterializeMergesSnapshotAndLocalEdits` /
  `TestPackageXattrsAndMarkSurviveSnapshotAndRemount` /
  `TestPackageFlagsAndBirthTimeSurviveSnapshotAndRemount` so they pass
  through the staging-and-clone path, and add a check that the staging dir
  is gone afterwards. A stored `…;Safari;…` quarantine must survive the
  clone. The sandbox tag itself can't be reproduced in a Go test; that is
  the live check.
- **Acceptance live check (with the user):** evict and re-read a `.nib` on
  `debugexercise` (e.g. `Gap113b.nib`): no `…;Provider;` quarantine, and
  `hidden` / birth time from 113 still come back. Then on the supragenius
  clone: `org.example.task9` still on `Task9Copy.nib/classes.nib`, and a
  file given a `…;Safari;…` quarantine before import keeps it.
- **Docs either way:** fix design.md Q5's "prompts/115 strips it" line to
  point at 118's outcome.

## Goal

A package that comes back through `package.materialize` (fetchContents for
a package, prompts/074 and prompts/113) must not gain a
`com.apple.quarantine` the user's files never had. A plain file fetched
through the prefetch cache doesn't gain one, so build package files the
same way.

## Context

Found in prompts/115 (Problem 3), on domain `making`, clone
`_drafts/supragenius-hybrid-74d`.
- Every file `package.materialize` writes comes back with
  `com.apple.quarantine = 0086;<time>;Provider;`. The agent is the
  extension's executable. Seen 2026-10-30, and again 2026-10-31 11:38 on
  `MainMenu.nib/classes.nib` after an EvictHierarchy and a re-read
  (`fetchContents done item=i82 bytes=0`).
- Harmless for a `.nib`. A materialized `.app` would be treated by
  Gatekeeper as downloaded.
- **Removing the tag from inside the Provider does not work.** 115 tried
  it (ccc45cc8, then 3d95b6e5) and both were reverted:
  - 11:16, release 356cceb5: `Lremovexattr` on the restore's root
    directory failed with EPERM, which failed every package fetch
    (`fetchContents failed item=i73…i76 … operation not permitted`).
  - 11:38, release 3d95b6e5 (EPERM tolerated and logged): the files still
    had the tag, and no `[materialize] … sandbox kept` line was logged.
    So the strip found no Provider quarantine to remove at the time it
    ran. The tag is probably added after the strip, maybe when
    fileproviderd takes the directory over. Not established.
  - Conclusion: the sandbox does not let the Provider remove the quarantine
    it adds, and the tag may not exist yet when the Provider could try.
- Restore writes an item's stored xattrs (prompts/112). A quarantine the
  item really had is stored with its own agent (e.g. Safari) and must
  keep coming back.

The plain-file path (`app/KopiaExtension/Extension.swift`
`fetchContents`; `DomainSession.cloneForCompletionHandler`) does not show
the tag: `content.ensure` fills a sparse cache file, and the completion
handler gets an APFS clone of it in `NSFileProviderManager`'s temporary
directory. The package path (`DomainSession.materializePackage`) has kopia
restore create a new directory tree in that same temporary directory.

## Task

1. **Find exactly where the tag comes from.** Before writing code:
   - On a scratch domain, fetch a plain file and a package. Record
     `xattr -l` on the mount's copy, on the prefetch cache file and on the
     scratch clone (log the clone path), and on the restore's
     destination tree right after `restore.Entry` (log `Lgetxattr` from Go
     at that point).
   - Does the tag appear on files the Provider creates (sandbox) or only
     after fileproviderd moves the tree into place?
   - Why does the cache-clone path avoid it? Candidates: the cache file is
     created somewhere the sandbox doesn't tag (App Group container), or a
     clone keeps the source's (absent) xattrs.
2. **Build packages the way that avoids it.** Likely options, depending on
   step 1:
   - a. Restore the package into a directory under the prefetch cache
     root (or another untagged location), then clone the tree
     (`clonefile` / `copyItem`) into the temporary directory for the
     completion handler.
   - b. Restore each file's content through `content.ensure` into the
     cache, and assemble the package from clones (directories created
     where they don't get the tag).
   - c. If every file the Provider creates is tagged regardless of
     location, record it in design.md Q5 "Limits" and close.
3. Keep a stored quarantine (another agent) coming back, and keep 112's
   removal of the package mark.
4. Go test where possible; live check on a scratch domain, then on the
   supragenius clone: re-read a `.nib`, `xattr -l` shows no `…;Provider;`
   quarantine, and `org.example.task9` still comes back on
   `Task9Copy.nib/classes.nib`.

## Acceptance criteria

- A materialized package's files have no quarantine naming the Provider.
- A stored quarantine with another agent still comes back.
- Or, if no location avoids the tag, the limit is documented with the
  evidence from step 1.

## Notes

- Related: prompts/115 (Problem 3), prompts/074, prompts/113, prompts/112,
  prompts/018-prefetch-cache.md.
- Never `find` on the mounted domain; limit listings to the test subtree.
