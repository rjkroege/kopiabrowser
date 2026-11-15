---
id: 182
title: "Investigate: a coordinated read of an evicted package (.utm) re-downloads the whole package, disk images included"
status: open
priority: medium
type: investigation
created: 2026-11-15
updated: 2026-11-15
tags: [fileprovider, packages, evict, download, vm]
related: [074, 076, 179, 180, 181]
---

## Seen live (host, Release 887b5a25, 2026-11-15)

Domain "software" (C67C81C8), folder `virtual-machines`, holding two UTM bundles: `Debian 11 (Xfce).utm` (~2 GB) and `macOS 2.utm` (56.3 GB disk image).

| Time | What happened |
|---|---|
| 07:45:26 | User runs EvictHierarchy on `virtual-machines` (i5): `evicted=18 … failed=0`. |
| 07:45:31.864 | fileproviderd: `NSFileCoordinator requested <private> to provide item at <private> (consumer: <private>, readerID: …, options: w-------- (0x1), range: <full>)` twice, one per `.utm`, within 1 ms. Then `forcing recursive materialize of demoted package` → `FPFSDownloader: starting recursive download` for both bundles. |
| 07:45:31.87 | fetchContents for all eight files at once (i184–i193), including the 56 GB `BAC34BDC….img` (i187). Jobs say `why:materialization|userRequest`. |

So one coordinated read of the bundle, probably for `config.plist` or the screenshot, brought back 58 GB, 5 s after the user freed it.

**Who read it is not known.** The log redacts the consumer. UTM (pid 5672) was running with both VMs in its library, but had no file in the mount open. The likely mechanism is UTM's file presenter re-reading a bundle that changed on disk; both bundles were read in the same millisecond. The Finder package thumbnailer (`PackageThumbnailExtension`) is the other candidate.

## Constraint

VM bundles have to stay bundles (packages) in Finder, and UTM opens them as packages. Reporting them as plain folders isn't an answer, unless the investigation shows that Finder and apps still treat them as packages by extension and that only fileproviderd's recursive materialization changes.

## Questions

1. **Who** made the read? Turn on private log data on the guest (`sudo log config --mode "private_data:on"`), reproduce, and read the consumer name. Then try with UTM quit, with Finder closed on the folder, and with Spotlight off for the volume.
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
