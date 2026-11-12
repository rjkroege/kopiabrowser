---
id: 081
title: "Make Spotlight indexing of KopiaBrowser domains performant — including reverse-engineering how iCloud Drive's own FileProvider extension handles it"
status: done
priority: medium
type: research
created: 2026-09-04
updated: 2026-11-12
tags: [spotlight, fileproviderd, indexing, performance, icloud-drive, research]
---

## Goal

Make Spotlight's background indexing of KopiaBrowser-mounted domains not
dominate/block `fileproviderd` under large imports — ideally informed by
how Apple's own first-party FileProvider extension
(`com.apple.CloudDocs.iCloudDriveFileProvider`, i.e. iCloud Drive) handles
the same problem, since it runs on the same machine, faces the same
`fileproviderd` API surface, and is presumably tuned by the team that
actually owns the constraints we're guessing at.

## Context

Cross-reference: [[080-measure-fileproviderd-backlog-size-proposal]] (found
the live 2.86M-item `FPSpotlightIndexer` queue this issue exists to fix, and
already corrected the false lead that `SupportsSearch`/`supportsStringSearchRequest`
governs this — it doesn't, see that issue's Context section);
[[049-snapshots-spotlight-mitigation-cheap-tactics]] (`.metadata_never_index`
+ generic content types under `.git` trees — the existing, `done`-but-
partial mitigation this issue's own indexer queue suggests isn't fully
covering current workloads).

**One comparison point already gathered, 2026-09-04**: iCloud Drive's own
domain (`~/Library/Application Support/FileProvider/com.apple.CloudDocs.iCloudDriveFileProvider/Domains.plist`)
reports the *exact same* `SupportsSearch: false` / `SupportsStringSearchRequest:
false` as our own domain. Apple's own reference implementation doesn't rely
on that flag to manage indexing either — further confirmation (beyond the
SDK header text already checked in 080) that whatever iCloud Drive does
differently, it isn't that.

**Second data point, 2026-09-04 08:00:21**: `spotlightknowledged` (PID 61186,
a separate Apple Spotlight system daemon, not `fileproviderd` and not our
extension) was killed by the OS for exceeding its memory high watermark
(`ReportCrash: PID 61186 exceeded the memory high watermark; Invoking
ReportMemoryException with corpse`), while `fileproviderd` (PID 59209)
continued normally through the same window, actively completing real
upload confirmations for domain "a". Live evidence that the 2.86M-item
`FPSpotlightIndexer` queue found in
[[080-measure-fileproviderd-backlog-size-proposal]] is stressing Spotlight's
own subsystem hard enough for macOS to kill it — not fatal
(`spotlightknowledged` restarts), and not itself blocking KopiaBrowser, but
a concrete cost of the current queue size worth weighing in Task 6's
option (c) ("accepting a large-but-non-blocking queue").

**Third data point, 2026-09-04 — Task 5 answered directly, ground-truth
verified against iCloud Drive's actual extension binary (not just docs or
the `Domains.plist` flag).** Located iCloud Drive's real FileProvider
extension:
`/System/Library/PrivateFrameworks/CloudDocs.framework/PlugIns/com.apple.CloudDocs.iCloudDriveFileProvider.appex`,
principal class `ICDFileProviderExtension` (from its `Info.plist`). Dumped
its Objective-C class metadata (`otool -ov` on the appex's Mach-O
executable — a real on-disk universal binary, x86_64/arm64e, not a shared-
cache stub) and extracted its full protocol-conformance list:

`NSFileProviderThumbnailing`, `_NSFileProviderVersionThumbnailing`,
`_SWFileProviderCollaborationProviding`, `_SWCollaborationActionHandler`,
`NSFileProviderReplicatedExtension`, `NSFileProviderServicing`,
`NSFileProviderIncrementalContentFetching`, `_NSFileProviderVersionListing`,
`NSFileProviderExtension_Private`, `BRICDExtensionInfoDelegate`,
`NSFileProviderUserInteractionSuppressing`,
`NSFileProviderKnownFolderSupporting`.

**`NSFileProviderSearching` is not in this list.** iCloud Drive's own
extension does not implement it — confirms, at the binary level rather
than just the `SupportsStringSearchRequest: false` domain flag already
found, that Apple's own reference implementation doesn't use this protocol
either. Combined with the protocol's actual documented shape (read in
full this session, `NSFileProviderSearch.h`): `NSFileProviderSearching`'s
single method, `searchEnumeratorForStringSearchRequest:`, takes an
`NSFileProviderStringSearchRequest` whose only real content is `.query` —
*"a plaintext string, representing the query the user entered into the
system search UI"* — i.e. this protocol exists purely to answer
interactive, user-typed search queries (Spotlight's search UI or Finder
search calling into the extension live), not to receive any kind of
background-indexing hint or control signal. There is no
"index eagerly/lazily" flag, no content-exclusion parameter, nothing
indexing-shaped anywhere in this protocol's surface. **Answers this
issue's original question ("does implementing this let us control whether
Spotlight attempts to index") directly: no — implementing
`NSFileProviderSearching` would only add support for interactive search-as-
you-type against our extension; it has no bearing on the separate
`FPSpotlightIndexer` background-crawler queue this issue and
[[080-measure-fileproviderd-backlog-size-proposal]] are about.**

This doesn't rule out Task 5's "entirely private API" possibility for
*actual* indexing control — `NSFileProviderExtension_Private` is in
iCloud Drive's conformance list and its methods weren't inspected this
session (a private, undocumented protocol could plausibly carry
indexing-related hooks under a name that gives no hint from the protocol
name alone) — but the specific, named hypothesis this issue set out to
test (`NSFileProviderSearching`) is now conclusively ruled out, not just
suspected.

**Fourth data point, same session, immediately following: inspected
`NSFileProviderExtension_Private` too — also negative, and exhausts
iCloud Drive's entire protocol surface.** Re-dumped the appex's
Objective-C metadata restricted to the x86_64 slice (`otool -arch x86_64
-ov`) — the arm64e slice's selector-name strings didn't resolve under
`otool -ov`, likely a pointer-authentication artifact; x86_64 resolved
cleanly. `NSFileProviderExtension_Private`'s full method list (all
`optionalInstanceMethods`, count 20):

```
startProvidingItemAtURL:readingOptions:completionHandler:
movingItemAtURL:requiresProvidingWithDestinationURL:completionHandler:
_propertiesForItemAtURL:error:
_defaultApplicationContainerForBundleIdentifier:completionHandler:
_removeTrashedItemsOlderThanDate:completionHandler:
_dumpInternalStateToTermDumper:completionHandler:
_additionalDumpInfoWithCompletionHandler:
fetchThumbnailsForItemIdentifiers:requestedSize:perThumbnailCompletionHandlerWithType:completionHandler:
reparentItemWithIdentifier:toParentItemWithIdentifier:completionHandler:
fetchPublishingURLForItemIdentifier:completionHandler:
evictItemWithIdentifier:completionHandler:
changeItem:baseVersion:changedFields:contents:options:completionHandler:
disconnectWithOptions:completionHandler:
handleEventsForBackgroundURLSession:completionHandler:
attemptRecoveryFromError:optionIndex:completionHandler:
preflightTrashItemWithIdentifier:completionHandler:
preflightReparentItemWithIdentifier:toParentItemWithIdentifier:completionHandler:
customPushTopics
fetchTrashIdentifiersWithCompletionHandler:
waitForStabilizationWithCompletionHandler:
```

Reading these: trash lifecycle (`_removeTrashedItemsOlderThanDate:`,
`preflightTrashItemWithIdentifier:`, `fetchTrashIdentifiersWithCompletionHandler:`),
reparenting, thumbnails, publishing URLs, eviction, background URL
sessions, error recovery, disconnect, push topics, stabilization waiting,
and two that are almost certainly what backs `fileproviderctl dump`
itself (`_dumpInternalStateToTermDumper:completionHandler:`,
`_additionalDumpInfoWithCompletionHandler:`). **None are Spotlight- or
indexing-related.** Between this and the third data point above, every
protocol iCloud Drive's real extension conforms to — its full 12-protocol
list, public and private — has now been checked by name and (for the two
most plausible candidates) by actual method signature, with no indexing
lever found anywhere. Whatever iCloud Drive does differently (if it does
anything) is not exposed through any part of the `NSFileProviderReplicatedExtension`-
family protocol surface at all — it would have to be something structural
(e.g. how CloudDocs.framework's daemon-side code itself talks to
`fileproviderd`/Spotlight, invisible to any extension, including ours) or
it doesn't do anything different and Task 2's "incremental workload, never
hits this shape" confound is the real explanation. This substantially
narrows Task 6 toward option (c) (accept the queue, focus on
non-blocking) unless Task 1-2's live `fileproviderctl dump` comparison
still turns up something.

**Fifth data point, 2026-09-04 — a concrete mechanical link this issue
hadn't made explicit.** External research (a user-supplied transcript,
"Investigating Slow Apple Fileproviderd Performance,"
`~/Downloads/Investigating Slow Apple Fileproviderd Performance.md`)
documents that the working-set enumerator **isn't driven by user
browsing at all — the system pushes it in the background specifically to
update Spotlight's database** (citing Apple's own "Defining Your File
Provider's Content" documentation). That's our own
`WorkingSetEnumerator.enumerateChanges` (`Enumerator.swift`) — the exact
method whose missing pagination caused issue 078's crash, fixed this
session. If this framing is accurate, every time Spotlight's indexer
walks its 2.86M-item queue (Task 0 above), it may be doing so *by
repeatedly invoking our own working-set enumerator*, not through some
separate out-of-band mechanism — meaning our own enumerator's
performance and correctness directly gates how fast Spotlight can drain
its backlog, and vice versa: a slow/stuck Spotlight queue could mean
`fileproviderd` keeps re-invoking our enumerator for the same
still-unindexed working set repeatedly. Not yet confirmed against our own
logs (would need to check whether `enumerateChanges` call volume/timing
correlates with `FPSpotlightIndexOneBatchOperation` activity in a fresh
`fileproviderctl dump`), but this reframes Task 6's option (b) ("a
different technique discovered via 3-5") — the technique may not be a
Spotlight-specific API at all, but simply making our own working-set
enumerator faster/more efficient, which 079's category A/B (FFI overhead,
`dir.enumerate` cache) already targets for unrelated reasons.

## Task

All of the following are **read-only, observational** — never modify
iCloud Drive's own state or domain; the point is comparison, not
interference (same discipline as this project's standing rule about the
production kopia repository).

1. **Compare `fileproviderctl dump` for iCloud Drive's domain** against
   ours: does it show an active `FPSpotlightIndexer` at all under normal
   operation? At what scale (`pending-indexable-count`/`total-indexable-count`)
   relative to how much content it's actually syncing? If iCloud Drive
   *never* accumulates a queue anywhere near 2.86M, that's itself a useful
   (if inconclusive) data point — but see the confound below before reading
   too much into it.
2. **Confound to rule out first**: iCloud Drive's normal workload is
   incremental/streaming (files trickle in over time as they change), not
   "import several million files in one afternoon" — this session's
   KopiaBrowser workload (a large source tree, a Chromium checkout, VTK archives,
   a web-platform-tests fixture tree, all at once) may simply be an
   access pattern iCloud Drive rarely if ever hits organically. If so, the
   comparison may say more about *why* we're seeing this queue (bulk import
   is inherently harder on the indexer, regardless of implementation) than
   about a technique we're missing. Worth confirming which is the reality
   before assuming there's a missing lever to find.
3. **Look for `NSFileProviderItem`-level signals we might not be setting.**
   049 already found `.metadata_never_index` (an extended attribute on
   *content*) — check whether iCloud Drive's on-disk materialized files
   carry that attribute (or others, e.g. via `xattr -l` on a materialized
   iCloud Drive file vs. a materialized KopiaBrowser one) as a concrete,
   comparable data point, rather than guessing from documentation alone.
4. **Check `mdimport`/Spotlight importer behavior directly**: `mdls` on a
   materialized file from each domain — does Spotlight have already-indexed
   metadata for iCloud Drive content that it doesn't have (or is slower to
   get) for KopiaBrowser content? This probes the *consequence* of whatever
   iCloud Drive does, even without knowing the mechanism.
5. ~~Search Apple's public documentation and WWDC material for
   `NSFileProviderItem` capabilities or `NSFileProviderDomain` settings
   related to Spotlight/CoreSpotlight specifically~~ — **done, negative,
   ground-truth verified 2026-09-04**: see the Context section above.
   `NSFileProviderSearching` (the only public protocol with "search" in
   its name) is confirmed, by dumping iCloud Drive's actual extension
   binary's Objective-C protocol conformance list, to be both (a) not
   implemented by iCloud Drive itself and (b) scoped entirely to
   interactive user-typed queries per its own header — conclusively
   unrelated to `FPSpotlightIndexer`'s background crawler, not just
   unlikely. No other Spotlight/CoreSpotlight-shaped public API surface
   found in `FileProvider.framework`'s headers. Whatever controls the
   background indexer (if anything does), it's either genuinely
   uncontrollable from the FileProvider side, or lives in a private
   protocol not named after search/indexing (`NSFileProviderExtension_Private`,
   present in iCloud Drive's conformance list, is the one candidate not
   yet inspected — its method names weren't dumped this session).
6. **Only after 1-5**: decide whether the fix is (a) extending 049's
   `.metadata_never_index` coverage to whatever trees aren't covered yet,
   (b) a different technique discovered via 3-5, or (c) accepting that bulk
   imports at this scale will always produce a large indexer queue and
   focusing instead on making sure it doesn't block other things (which
   overlaps with [[080-measure-fileproviderd-backlog-size-proposal]]'s own
   goal — a large-but-non-blocking queue may be an acceptable outcome even
   without eliminating it).

## Acceptance criteria

This is a research issue: closing it means a clear answer exists for
"does iCloud Drive actually avoid this problem, and if so how" (even if
the answer is "it doesn't hit this workload shape, so there's nothing to
learn from comparison") — not that indexing has necessarily been changed.
If a concrete, reproducible technique is found, split it into its own
implementation issue rather than doing it here.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- iCloud Drive is closed-source; everything here is external
  observation/comparison, not code reading. Manage expectations
  accordingly — this may conclude "no lever found, iCloud Drive just
  doesn't face this workload" rather than a fix.

## Update 2026-11-12

- Baseline (`fileproviderctl dump -l`, 06:33): production "a" is not mounted, so the 2.86M queue no longer exists. Mounted: `debugexercise` (indexer enabled, pending 0, total 8) and `making` (pending 0, total 58); both `indexing: no`, `stream reset: no`.
- iCloud Drive's FileProvider indexer on this Mac: `enabled: no`, pending 23293 (10242 updates, 13051 deletions), donation progress failing (CSSearchQueryErrorDomain -2001). So iCloud Drive is not a model of a draining FP Spotlight queue here (Task 1, partly).
- Next (user): bulk-materialize many small files in a mounted domain, then re-dump at intervals and record pending/total-indexable and drain rate.
- Bulk Download Now test (user, 2026-11-12 06:35 on `making`; samples every ~2 min, build/idx081-run1.log):
  - Items known to fileproviderd: 1,925 → 101,901 by 07:16 (registration of the selection, ~35 min). Spotlight `pending-indexable` rose with it, peak 68,295 at 07:16, then drained to 20,299 by 08:07 (~85/s in the last stretch; `indexing: no` briefly at 07:58–08:00).
  - fileproviderd 100–180% CPU throughout. No stream reset, no item errors; the only 🛑 is fileproviderd's own `fetchContentJobs 8/8` (download slots full). Downloads continued the whole time: the queue does not block other work, it shares one busy daemon.
  - Reading so far: a large queue builds and drains on its own (supports option (c)); final drain time to be added.
- Second run (08:10–09:40, build/idx081-run2.log): wave 1 drained to ~0 by 08:12. From 08:36 a second wave re-queued every item (pending 101,330, all `updates`) by 09:11, presumably content re-donation as files finished downloading. Then fileproviderd fell to ~35% CPU, the limited dump shows no ⧗ entries (downloads done), and pending stayed flat at 101,330 for 30 min while `mds_stores` (~110%) and `corespotlightd` (~95%) were busy. `batch-indexed (since last startup)` 5,823; indexer `errors: 0`. The bottleneck has moved to Spotlight's own importer, not fileproviderd or the extension.
- Open: the donation-progress query fails (`CSSearchQueryErrorDomain -2001`) on our domain and on iCloud Drive, whose pending 23,293 hasn't moved all day. Unknown whether `pending-indexable` can fall while that query fails. A slow sampler (every 10 min, up to 4 h) is watching.
- `.info` extension lines for this window were purged within ~1 h (same as 162), so the per-minute download timeline is lost.
- Drained (2026-11-12, slow sampler every 10 min, build/idx081-run3-slow.log): flat 101,330 until 09:41, then 98,530 (09:51) → 86,530 (10:41), then 0 at 10:51 and still 0 at 11:12. Dump at 11:12: `enabled: yes`, `indexing: no`, `needs-indexing: no`, `errors: 0`, pending 0, total 101,899, `batch-indexed` 6,332. fileproviderd ~35–45% CPU throughout the tail. So ~100k small files took ~4 h 15 min from Download Now (06:35) to an empty queue, with no intervention, no errors and no stream reset.
- The -2001 question is answered: `CSDonationProgressFailedIndexes` names only `~/Pictures/Photos Library.photoslibrary/database/search/Spotlight`, i.e. the system-wide donation-progress query fails on the Photos index, not on our domain. It did not stop our pending count from draining. (iCloud Drive's stuck 23,293 is its own `enabled: no` indexer.)
- Reading: option (c) holds for this workload. The queue is large but self-draining and non-blocking; the slow tail is Spotlight's importer (`mds_stores`/`corespotlightd`), not fileproviderd or the extension. Not measured: the production-scale (millions of items) case and repo-content cost while "a" is mounted.
- Resolution (2026-11-12, user): closed as option (c) — the queue is large but drains on its own and blocks nothing. The speculative "replace fileproviderd" idea is 175.
