---
id: 182
title: "Investigate: QuickLook's thumbnailer reads an evicted package (.utm) and fileproviderd re-downloads all of it, disk images included"
status: closed
priority: medium
type: investigation
created: 2026-11-15
updated: 2026-11-26
tags: [fileprovider, packages, evict, download, vm, quicklook, thumbnail]
related: [074, 076, 179, 180, 181, 187]
---

## Status (2026-11-26, closed)

**Fixed and confirmed on the host.** A directory whose extension resolves
to a type conforming to `com.apple.package` is reported as a package, and
evicting it makes the package root dataless. ThumbnailsAgent leaves a
dataless root alone. See "Fix" and "Update 2026-11-26 (host)" at the end.
Branch `fix-182`, Release 530631de (build 3704) on the host.

Left over:
- Item 4 of the revised plan below: **answered 2026-11-26, it passes.**
  Evicting the parent folder now evicts each `.utm` whole and makes its
  root dataless (see the last update).
- The stuck partial-download bug (guest i15, 2026-11-25) is filed as 187.
- `tools/check-182-host.sh` was removed (stale domain prefix, broken
  Swift lookups). Its checks are written up under "Update 2026-11-26:
  host check results".

## Restart notes (2026-11-26, historical)

**State.** Branch `investigate-182` (off main f492db57), nothing
committed, no app code changed. Uncommitted: `tools/vm/package-thumbnail-check.sh`
(`stubtype`, `prep`, `run icon|list|live|ql|coord|none`; `KIND=vm`,
`PKGSRC=cli`, `NAME=`, `EVICT=hierarchy`), `tools/check-182-host.sh` (since
removed), and this file. The guest is
fresh from `make vm-fixture` and has `/Applications/T182Type.app` installed.

**Where it stands.** Read the two 2026-11-26 updates at the end. A
coordinated read of an evicted package downloads it in full, whether we
report a folder ("demoted package", recursive) or a package (one
`package.materialize`). Reproduced on the guest with `run coord`. So
reporting `.utm` as a package alone won't stop it. What's left is
stopping the read itself, and that only reproduces on the host (UTM's
type).

**User's answer (2026-11-26): yes**, `virtual-machines` was shown in icon
view after the 2026-11-23 remount, and `macOS 2.utm` stayed dataless. So
ThumbnailsAgent does not read a package whose *root* is dataless
(NotDownloaded), even one we report as a folder. On 11-15 it read because
the evicts (EvictHierarchy, and Finder's Remove Download on the parent)
evicted the *members* and left the `.utm` root local (Current). Debian's
full re-download after the remount was the user's own, for comparison.

**Revised plan: make the package root dataless on evict. Reporting it as a
package is no longer needed** (it only changes the shape of the download,
guest update item 2; and fileproviderd creates third-party packages as
folders anyway, item 4):
1. Host test, no code change (risk: Debian's 2 GB): no Finder window on
   `virtual-machines`; Remove Download on `Debian 11 (Xfce).utm` *itself*
   (or `FileManager.evictUbiquitousItem` on the directory). Check that
   `stat -f %Xf` on the root shows 0x40000000 and that the resource value
   is NotDownloaded, without looking inside. Then open `virtual-machines` in
   icon view, wait a minute, and recheck: still dataless = confirmed.
   (`macOS 2.utm` in the same window is safe: it was shown before and not read.)
2. Guest check of the mechanics (the guest thumbnailer never reads, so
   only this part): `evictUbiquitousItem` on the folder-reported `.t182vm`
   directory makes its root dataless, including when its members were
   materialized and when it has been enumerated.
3. Fix: EvictHierarchy treats a directory whose extension resolves (Swift,
   UTType conforming to `com.apple.package`) as one unit. It evicts the
   directory itself, never its members one by one, and skips the package
   if the root can't be evicted. Find where `hierarchy.evictable` (Go)
   decides what to evict and how the Swift action calls it. README: to free
   a bundle, Remove Download on the bundle, not its parent folder.
4. Check whether Finder's Remove Download on a *parent* folder also leaves
   package roots local (11-15 afternoon says yes). If so, that path stays
   exposed and needs a note, or the cost guard of question 5.

Host now: "software" is domain
`4425C6EB-9E80-49DD-82AE-ED4E4446715D`, `virtual-machines` i5, Debian i17
(fully local, re-downloaded by the user for comparison), `macOS 2.utm` i19
(dataless, never enumerated: don't trigger a read of it, 56 GB).

**Guest repro commands** (guest needs ≥ 4 GB free; `make vm-fixture` resets):
`tools/vm/package-thumbnail-check.sh stubtype` (already installed), then
`KIND=vm PKGSRC=cli tools/vm/package-thumbnail-check.sh prep` and
`KIND=vm PKGSRC=cli EVICT=hierarchy tools/vm/package-thumbnail-check.sh run coord`
(FAIL = re-downloaded, the reproduced bug). Package-item control:
`NAME=X.rtfd ... prep`, then `NAME=X.rtfd ... run coord`.

**Superseded by the revised plan above** (kept for the record):
1. Host question first: has `virtual-machines` been shown in Finder icon
   view since the 2026-11-23 remount? If so, `macOS 2.utm` (dataless root,
   NotDownloaded) wasn't read, while Debian's (local root) was. That is
   evidence for the "looks local" idea at no cost. If not, don't open it
   to test: a read of `macOS 2.utm` would pull 56 GB. Instead, test with
   Debian alone. Remove Download on the `.utm` itself
   (`evictUbiquitousItem` on the directory, which should make the root
   dataless; check with stat), with `macOS 2.utm` moved out of view or the
   window in list view. If a dataless root isn't read, the fix is to
   report it as a package and evict it whole, so its root goes dataless.
2. If the read happens anyway: implement NSFileProviderThumbnailing
   (`fetchThumbnails`, serve `screenshot.png` or a generic icon) and see
   whether QuickLook asks us instead of reading. Or question 5's cost
   guard.
3. Whatever the fix, item 4 of the guest update applies: fileproviderd
   creates third-party packages as folders, so an extension-based package
   rule has to cover items fileproviderd created as folders too.
4. File the stuck partial-download bug (i15, 2026-11-25) as its own
   issue. Not ENOSPC.

## Summary (2026-11-24)

**The reader is known.** QuickLook's thumbnailer
(`com.apple.quicklook.ThumbnailsAgent`) takes a coordinated read of each
package root to draw its Finder icon. fileproviderd answers that read by
materializing the whole package, disk images included. UTM isn't involved:
it reproduces with UTM quit (see "Update 2026-11-15 (afternoon)" below).
So evicting any large package that a Finder window shows brings it straight
back. Question 1 is answered. The open work is questions 2–5: how to stop
the thumbnail read, or keep it from forcing a recursive materialize.

## Seen live (host, Release 887b5a25, 2026-11-15)

Domain "software" (C67C81C8), folder `virtual-machines`, holding two UTM bundles: `Debian 11 (Xfce).utm` (~2 GB) and `macOS 2.utm` (56.3 GB disk image).

| Time | What happened |
|---|---|
| 07:45:26 | User runs EvictHierarchy on `virtual-machines` (i5): `evicted=18 … failed=0`. |
| 07:45:31.864 | fileproviderd: `NSFileCoordinator requested <private> to provide item at <private> (consumer: <private>, readerID: …, options: w-------- (0x1), range: <full>)` twice, one per `.utm`, within 1 ms. Then `forcing recursive materialize of demoted package` → `FPFSDownloader: starting recursive download` for both bundles. |
| 07:45:31.87 | fetchContents for all eight files at once (i184–i193), including the 56 GB `BAC34BDC….img` (i187). Jobs say `why:materialization|userRequest`. |

So one coordinated read of the bundle, probably for `config.plist` or the screenshot, brought back 58 GB, 5 s after the user freed it.

~~Who read it is not known.~~ The log redacted the consumer. At first UTM's file presenter looked likely (UTM, pid 5672, was running), with Finder's thumbnailer the other candidate. The afternoon check below settled it: it's QuickLook ThumbnailsAgent, and UTM doesn't need to be running.

## Constraint

VM bundles have to stay bundles (packages) in Finder, and UTM opens them as packages. Reporting them as plain folders isn't an answer, unless the investigation shows that Finder and apps still treat them as packages by extension and that only fileproviderd's recursive materialization changes.

## Questions

1. ~~**Who** made the read?~~ **Answered 2026-11-15:** QuickLook ThumbnailsAgent drawing the Finder icon, with UTM quit (see the update below). Still open: whether Finder's view mode matters (icon view vs list view, icon previews off), and whether Spotlight reads the package too.
2. **What makes a package "demoted"**, and when does fileproviderd force a recursive materialize? Is it on any coordinated read of the package root, a read of a member, or only one without `.withoutChanges`/`.immediatelyAvailableMetadataOnly`? Is it the same for a package whose members were never downloaded, or only after an eviction?
3. **Does our item metadata change it?** Things to try, all keeping the package's content type:
   - `contentPolicy` (macOS 15+: `.downloadLazily` on the package and its members);
   - which `capabilities` the package root reports;
   - whether we report the package with `typeAndCreator`/`contentType` from the snapshot (074) or from UTType lookup.
4. **Evicting a package:** should EvictHierarchy evict a package whole (it is downloaded whole anyway), or refuse to evict members one by one? Is there a way to evict only the large members and keep the small ones (`config.plist`, `screenshot.png`) so a metadata read doesn't fetch the disk image? Or does fileproviderd's recursive materialize undo that regardless?
5. **Cost guard:** if fileproviderd always pulls the whole package back, should we warn (or ask) before a package over N GB is evicted while the app that owns it (UTM, …) is running?

## Reproduce (guest)

KopiaTest r/w on the guest: put a small `.utm` (or any package type registered on the guest, e.g. `.rtfd`) holding a 2 GB file (zeros are fine) into KopiaTest; wait for the snapshot; materialize it; EvictHierarchy on its folder; then open the package with `NSFileCoordinator` (or open it in an app) and watch fileproviderd for `forcing recursive materialize of demoted package`. Compare with reading one member with plain `open(2)`.

## Out of scope

Holes on download (180), re-reading a running VM's image at every snapshot (181), and Evict deleting a download in flight (179, which also hit this folder earlier the same morning).

## Update 2026-11-15 (afternoon): the reader is QuickLook, not UTM

Answers question 1 on the host, without private log data. With UTM quit, the user evicted `virtual-machines` in Finder at 12:16:44:
- 12:16:44: FS snapshot `evict` mutations for all nine package members, for both bundles.
- 12:16:48.885: `com.apple.quicklook.ThumbnailsAgent` (pid 1267) took two coordinated read claims, CBBE4D60… and 3B800DFB…, one per `.utm` package. filecoordinationd logged both as "waiting for provider org.liqui.kopiabrowser.provider to provide".
- 12:16:48.886: fileproviderd logged `NSFileCoordinator requested … to provide item` for those two readerIDs (options 0x1, range full). It then persisted `fetch-content` jobs FP1–FP9 for i184–i193 with `why:materialization|itemChangedRemotely`. That includes i187, the 56 GB `.img`.

So Finder's thumbnailer reads the package root to draw its icon, and fileproviderd answers that read by materializing the whole package. UTM isn't needed for this. It explains the 07:45:31 re-download as well, and it means any evict of a large package shown in a Finder window comes straight back.

Next for question 2/3: does the thumbnailer still read if the package's members are reported with a thumbnail or `contentPolicy`? Or does a QuickLook thumbnail extension for `.utm`, or Finder in list view without icon previews, avoid the read? (Try icon view vs list view, and `qlmanage -r cache`.)

## Update 2026-11-25: on the guest, only a package reported as a folder can be "demoted"

Branch investigate-182, new script `tools/vm/package-thumbnail-check.sh`
(`prep`, then `run icon|list|live|ql|none`; `PKGSRC=cli`, `EVICT=hierarchy`).
Guest build a30196c8, a `.rtfd` holding a 1 GB random `big.bin`.

**A package written through the mount** (the writer records it with the
`org.liqui.kopiabrowser.packageType` xattr, so we report it as one package
item, 074): evicted, then shown in Finder icon view, or evicted while an
icon-view window shows it (`live`). Both stay dataless, and ThumbnailsAgent
takes no coordinated read. Only an explicit `qlmanage -t` brings it back
("Kernel asking provider ... to provide").

**A package snapshotted by the kopia CLI** (written on a real disk, as UTM
writes its `.utm` bundles on the host): no packageType xattr, so
`store.packageType()` returns "" and Item reports a `.folder`. fileproviderd
then knows each member as its own item (fetch-content(i14) for `TXT.rtf`).
That matches the host log exactly: nine member evict mutations, and
per-member fetch-content for i184–i193. So the host's `.utm` bundles are
reported as folders, and "demoted package" means a directory that
LaunchServices calls a package but the provider reports as a folder.
Still to confirm on the host: the `virtual-machines` `.utm` records have no
PackageType.

On the guest, with EvictHierarchy on the folder and an icon-view window
open, the CLI `.rtfd` still wasn't re-read. The `.rtfd` thumbnailer
(TextThumbnailExtension) doesn't take the coordinated read that the host's
`.utm` thumbnailer did, so the trigger is probably type specific (UTM's
QuickLook extension reads `config.plist`/the screenshot).

**Proposed fix:** report a directory whose extension LaunchServices
resolves to a type conforming to `com.apple.package` as a package, even
when the snapshot lacks the xattr. Then fileproviderd handles it as one
item, evicted and fetched whole through `package.materialize`, not a
demoted folder. This needs the same answer in Go (`packageRootOf`,
`SubtreeDirty`, `hierarchy.evictable`, `materializePackage` all key off
`Record.PackageType`), and a plan for existing domains, where fileproviderd
already holds these as folders with registered children.

**Separate finding (not 182):** right after the CLI package appeared,
something sampled `big.bin` through fetchPartialContents (64 KB at 32 MB
strides, `why:materialization|itemChangedRemotely`). Then
`evictUbiquitousItem` on its folder left it permanently unreadable: every
read fails at once with ETIMEDOUT, fileproviderd logs `update-item ...
cannotMaterialize` (libfssync.VFSFileError 33) on a `content:partial` item
and never calls fetchContents, and re-evicting or startDownloading doesn't
clear it. Guest item i15, t182cli/ThumbCLI.rtfd/big.bin, 2026-11-25 04:29–04:33.

## Update 2026-11-26: host check results, the folder case is confirmed

The user's four runs of `tools/check-182-host.sh` left empty output
directories. The script hard-codes the domain prefix `C67C81C8`, and the
redeploy remounted "software" as `4425C6EB-9E80-49DD-82AE-ED4E4446715D`, so
it exited at the lookup. The checks were then run by hand (read-only, store
clone). Two more script bugs: `rv.swift` lacks `import
UniformTypeIdentifiers`, and `swift -e` UTType lookups return `dyn.` types
even for `.rtfd` (compile with swiftc instead).

1. **Store:** `virtual-machines` is still i5. `Debian 11 (Xfce).utm` (i17)
   and `macOS 2.utm` (i19) are `type d` with **no packageType**. i17 has its
   members registered as separate records (Data i26, config.plist i27,
   screenshot.png i28, snapshots.plist i29, the qcow2 i30, efi_vars.fd i31).
   i19 has none: it has not been enumerated since the remount.
2. **fs:** Debian's root and all its members are materialized (flags 0x40,
   UF_TRACKED only): the whole 2 GB came back after the remount, cause not
   found (the unified log only reaches 2026-11-25 19:04). `macOS 2.utm` is
   dataless (0x40000020) and stayed that way through the check.
3. **Resource values:** both bundles report contentType `com.utmapp.utm`,
   isPackage=true. Debian reports downloadingStatus Current, macOS 2
   NotDownloaded. So Finder and apps already treat them as packages, by
   extension, while we report folders. The Constraint holds either way;
   reporting a package changes only fileproviderd's handling.
4. **QuickLook:** UTM.app ships no QuickLook extension (no PlugIns
   directory), and no generator claims `.utm`. So the host read comes from
   QuickLook's generic package path, not from a UTM extension. That is why
   the guest `.rtfd` didn't reproduce: TextThumbnailExtension handles
   `.rtfd` without a coordinated read of the root.

Next: a guest repro with a package type that has no QuickLook extension. A
stub app on the guest that only exports a UTI conforming to
`com.apple.package` (e.g. `.t182pkg`), with a CLI-snapshotted package of
that type. Installing UTM would also do it (it only has to register the type,
not run a VM), but the user turned UTM on the guest down earlier. Then the
fix from the restart notes.

## Update 2026-11-26 (guest): the re-download is reproduced; reporting a package doesn't prevent it

`tools/vm/package-thumbnail-check.sh` gained `stubtype`, `KIND=vm` and
`run coord`:
- `stubtype` installs `/Applications/T182Type.app`, a stub app that only
  exports `org.liqui.t182.vm` (`.t182vm`, conforming to `com.apple.package`,
  declared like UTM's `com.utmapp.utm`). It has no QuickLook extension.
- `KIND=vm` makes the package look like a UTM bundle: `config.plist`,
  `screenshot.png`, `Data/disk.img` (1 GB random).
- `run coord` is an `NSFileCoordinator` read of the package root with no
  options, what ThumbnailsAgent did on the host (0x1, range full). It
  doesn't depend on what makes the thumbnailer read.
- `prep` now refuses with under 4 GB free (see 5).

Guest a30196c8, runs of 2026-11-26 (the guest clock reads 11-25 ~20:40–21:00).

1. **The mechanism is reproduced.** A `.t182vm` snapshotted by the kopia CLI
   (no packageType, reported as a folder), all members downloaded, then
   EvictHierarchy on its folder, then `coord`. fileproviderd logs `forcing
   recursive materialize of demoted package` and `FPFSDownloader: starting
   recursive download`, then fetchContents for every member (i10, i12,
   i13), the 1 GB `disk.img` included. That is the host log of 2026-11-15
   line for line.
2. **A real package item downloads in full as well.** A mount-written
   `.rtfd` (packageType recorded, reported as one package item), evicted
   with Remove Download, then `coord`: one fetchContents for the package
   (i30, `package.materialize`), and the whole 1 GB comes back. So the fix
   proposed on 2026-11-25 (report `.utm` as a package) changes the shape
   of the download (one fetch instead of a recursive one), not the amount.
   It can only help if the thumbnailer skips a package root that is
   dataless and NotDownloaded, as the host's `macOS 2.utm` is. That is not
   shown anywhere yet: the `.rtfd` result of 2026-11-25 doesn't count,
   because the `.rtfd` thumbnailer never reads the package root.
3. **The thumbnailer trigger did not reproduce on the guest.** With the
   folder-reported `.t182vm`, ThumbnailsAgent took no coordinated read in
   `icon`, `live` (also after `qlmanage -r cache`) or `ql` mode. `qlmanage
   -t` hung until its 120 s alarm without reading. So the host's `.utm`
   read depends on something the guest lacks: UTM.app itself, the type's
   `UTTypeIcons` (UTM declares an icon text), or how UTM wrote the bundle.
   Not known.
4. **fileproviderd creates third-party package types as folders.** A
   `.t182vm` ditto'd into the mount arrives as a folder (`createItem ...
   type=d hasContent=false`, then each member created on its own, no
   packageType), even with the stub app in `/Applications` and after
   `killall fileproviderd`. A `.rtfd` written the same way arrives whole
   (`hasContent=true`). But a coordinated read of that same `.t182vm`
   calls it a "demoted package". So the 074 writer path records a package
   only for types fileproviderd treats as packages at create time. A
   `.utm` copied into a mount would probably become a folder too
   (untested on the host).
5. **Guest disk.** Each `prep` costs about 3 GB (staging copy, repository,
   mount copy). The guest filled up (345 MB free). After that,
   EvictHierarchy on the mount-written `t182` timed out, and a read of
   `disk.img` failed with ETIMEDOUT while fileproviderd logged
   `itemMaterializationFailed ... ENOSPC`. `make vm-fixture` freed it
   (13 GB free). The 2026-11-25 i15 episode had no ENOSPC in the log
   (04:20–04:40), so it is still a separate bug.

The host's Debian bundle is downloaded again (the user, for comparison):
root and members are local, downloadingStatus Current. `macOS 2.utm` is
dataless and NotDownloaded.

## Update 2026-11-26 (evening): an evict leaves a folder's root local, so the package report is needed

**Host, 13:55:16.** Before the test of the revised plan's item 1, the
user ran Finder's Remove Download on `Debian 11 (Xfce).utm` itself, with
the folder shown in Finder. fileproviderd evicted only the five member
files (`dls:user` mutations on config.plist, screenshot.png,
snapshots.plist, the qcow2, efi_vars.fd). The `.utm` root wasn't touched.
110 ms later, `com.apple.quicklook.ThumbnailsAgent` took a coordinated read
(claim 13166648…, options 1), and fileproviderd fetched i27–i31. All 2 GB
were back by 13:55:17.66, in 0.75 s, because the local kopia cache (137)
served them, not the repository. With a cold cache this is a real download.
Afterwards the root's flags are 0 and every member's are 0x40 (local).

**Guest (a30196c8), `evictUbiquitousItem` on the package directory (the
script's default evict, `run none`), after every member was read:**

| Package | Reported as | Root after evict | Members |
|---|---|---|---|
| CLI `t182cli/ThumbCLI.t182vm` | folder | `0x0` (local) | all dataless |
| mount-written `t182/Thumb182.rtfd` | package | `0x40000060` (dataless) | hidden in the root |

So evicting a folder evicts what's inside it, and the directory itself
never goes dataless, whether through Finder or the API. The script's PASS
for the CLI case only means `disk.img` is dataless: `dataless()` checks
the big member for a folder-reported package, not the root.

**Consequence for the plan.** Revised plan item 1 (the host test) can't be
done: no evict makes a folder-reported `.utm` root dataless. Item 2 is
answered: no. That brings back the 2026-11-25 fix, and the plan needs both
parts:
1. Report a directory whose extension resolves to a type conforming to
   `com.apple.package` as a package. That covers existing domains, where
   fileproviderd already holds these as folders with registered children,
   and items fileproviderd created as folders (guest update item 4).
2. Then evict the package whole, which makes its root dataless.
   ThumbnailsAgent doesn't read a dataless root (`macOS 2.utm`, user's
   answer 2026-11-26). An explicit coordinated read still downloads the
   whole package (guest update item 2), and that's accepted.

The one host data point that ThumbnailsAgent skips a dataless root is
still `macOS 2.utm`, which was never enumerated rather than evicted. That
gap closes when the fix is tested on the host.

Side note: in the CLI `.t182vm` before the evict, `config.plist` and
`screenshot.png` still showed 0x40000060 (dataless) after `find … -exec
cat`, while `disk.img` showed 0x40. Not followed up.

## Fix (branch fix-182, 2026-11-26)

A directory with no package mark whose extension resolves to a type
conforming to `com.apple.package` is now reported as a package.
- **Go.** `store.SetPackageTypeResolver` (store/packagetype.go), cached per
  extension. `dirEntryHead.packageType()` falls back to it when the
  snapshot entry has no `PackageTypeXattr`, so `Register` and `Graft` set
  `Record.PackageType`. Everything downstream (enumerate lists nothing,
  `hierarchy.evictable` offers the root as one candidate, materialize,
  versions) already keys off that field. The kind is decided at
  registration and kept, so a later type registration never flips an item
  fileproviderd already holds as a folder. The writer only adds the mark
  on a local create or modify, so an unchanged package's snapshot entry
  stays as it was.
- **C ABI.** `kfp_set_package_type_callback` (ffi/ffi.go). Swift returns
  a malloc'd identifier or NULL.
- **Swift.** `KopiaFFI.installPackageTypeLookup()`: `UTType(filenameExtension:
  conformingTo: .directory)`, not dynamic, conforming to `.package`. It's
  installed in all three processes that host the Go archive: Provider.appex,
  KopiaWriter (which serves the appex's calls over XPC) and the app.
- **README:** "Bundles download and evict whole".

Tests: `store.TestPackageTypeByExtension`,
`session.TestPackageByExtensionAfterRemount` (a folder-written `.utm`
reported as a package after a remount: lists nothing, one evictable
candidate, materializes whole). `go test ./...` passes.

Guest (build f492db57-dirty, fresh fixture), CLI-snapshotted `.t182vm`:
- It now arrives as a package: root 0x40, members untracked.
- `EVICT=hierarchy run none`: the root goes **dataless** (0x40000060).
- `run coord`: one package fetch, with no "demoted package" or recursive
  download in the log. The checksums of config.plist, screenshot.png and
  disk.img match the source.
- Gate: vm-test-swift (fresh build) PASS, vm-package-roundtrip PASS,
  vm-e2e accept and write-accept PASS. Not run: vm-ui-smoke (guest screen
  locked) and actionaudit (no write-path file changed).

Still to do: a host check after a Release deploy and remount. Remove
Download on `Debian 11 (Xfce).utm` should make its root dataless (stat
0x40000000), and it should stay dataless with `virtual-machines` open in
icon view. A whole-package download on an explicit open is expected.
Behavior change: `.app`, `.xcodeproj`, `.photoslibrary` and the like
already in snapshots are now packages too.

## Update 2026-11-26 (host): the fix holds

Host Release 530631de (build 3704), after a remount of "software". The
user ran Remove Download on `Debian 11 (Xfce).utm` itself. Its root went
dataless, and it stayed dataless with `virtual-machines` open in Finder
icon view: ThumbnailsAgent did not re-download it. This is the first host
evidence for a root we *evicted* (`macOS 2.utm` was only never
enumerated), so the gap noted in the evening update is closed.
An explicit open still downloads the whole package, as accepted.

## Update 2026-11-26 (host): evicting the parent folder works too

Item 4 of the revised plan. Finder's Remove Download is offered only on an
item that is fully materialized, and `virtual-machines` holds the dataless
`macOS 2.utm`, so the parent was evicted with "Evict downloaded files"
(EvictHierarchy), the same path as the 2026-11-15 morning incident.

| Package | Before | After the evict | After browsing into `virtual-machines` |
|---|---|---|---|
| `Debian 11 (Xfce).utm` | `0x40` (local) | `0x40000060` (dataless) | `0x40000060` |
| `macOS 2.utm` | `0x40000060` | `0x40000060` | `0x40000060` |

So EvictHierarchy on a folder offers each package as one unit and the
package root goes dataless. Opening the folder in Finder afterwards
didn't bring Debian back. The 2026-11-15 re-download doesn't happen any
more.
