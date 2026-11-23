---
id: 182
title: "Investigate: QuickLook's thumbnailer reads an evicted package (.utm) and fileproviderd re-downloads all of it, disk images included"
status: open
priority: medium
type: investigation
created: 2026-11-15
updated: 2026-11-24
tags: [fileprovider, packages, evict, download, vm, quicklook, thumbnail]
related: [074, 076, 179, 180, 181]
---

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

## Restart notes (2026-11-24)

182 is next. No branch yet, and no code changed. main is at e335dd23 (not
pushed). The host runs c1bbbbfa (build 3692); 186's redeploy is pending.
The guest runs a30196c8, fixture restored, healthy.

To resume:
1. `git switch -c investigate-182 main`.
2. Reproduce on the guest (the "Reproduce" section above): an `.rtfd`
   holding a 2 GB file in KopiaTest, snapshot it, materialize it,
   EvictHierarchy, then show its folder in a Finder icon view. Watch
   fileproviderd for `forcing recursive materialize of demoted package`
   and ThumbnailsAgent's coordinated read.
3. Work through questions 2–5. First test: does a list view, or icon
   previews off, avoid the read? Then try item metadata: `contentPolicy`,
   capabilities, a thumbnail.
