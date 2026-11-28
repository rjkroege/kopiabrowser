---
id: 187
title: "A file sampled with fetchPartialContents, then evicted, stays unreadable: every read fails with ETIMEDOUT and fileproviderd never calls fetchContents"
status: open
priority: low
type: bug
created: 2026-11-26
updated: 2026-11-28
tags: [fileprovider, partial-content, evict, download, materialize]
related: [182, 179, 180]
---

## Seen (guest, build a30196c8, 2026-11-25 04:20–04:40)

Found during 182, not part of it. Domain KopiaTest, item i15,
`t182cli/ThumbCLI.rtfd/big.bin` (1 GB random), in a package snapshotted by
the kopia CLI, so reported as a folder at the time.

1. Right after the CLI package appeared, something sampled `big.bin`
   through `fetchPartialContents`: 64 KB reads at 32 MB strides, jobs
   `why:materialization|itemChangedRemotely`. The reader isn't known
   (probably Spotlight or QuickLook).
2. Then `evictUbiquitousItem` on its folder.
3. From then on, every read of `big.bin` failed at once with ETIMEDOUT.
   fileproviderd logged `update-item ... cannotMaterialize`
   (libfssync.VFSFileError 33) on an item in state `content:partial`,
   and never called fetchContents.
4. Re-evicting and `startDownloadingUbiquitousItem` didn't clear it.

It is not ENOSPC: the guest disk did fill up later on 2026-11-26 and gave
`itemMaterializationFailed ... ENOSPC`, but the log for 04:20–04:40 on
2026-11-25 has no ENOSPC.

## Questions

1. Does it reproduce without a package: a large plain file, sampled with
   partial reads, then evicted (the file itself, or its folder)?
2. Is it the eviction of a `content:partial` item that leaves
   fileproviderd's state broken, or something in what we report after
   a partial fetch (contentVersion, size, `contentPolicy`)?
3. What clears it short of removing the domain: `fileproviderctl
   evaluate`/`materialize`, a signal from us, a remount?

## Reproduce (guest)

Write a 1 GB random file into KopiaTest via the kopia CLI snapshot path
(`tools/vm/package-thumbnail-check.sh` `PKGSRC=cli prep` builds one inside
a package), wait for the partial reads, or force them with a reader that
uses `pread` at strides, then `evictUbiquitousItem` on its folder and read
the file. Watch fileproviderd for `cannotMaterialize` on `content:partial`.
Guest needs ≥ 4 GB free; `make vm-fixture` resets.

## Update 2026-11-26 (guest): reproduced, only for a member of a package we report as a folder

Branch `investigate-187`, guest build 9e93d0c0 (main plus the 182 fix),
new script `tools/vm/partial-evict-check.sh` (`prep`, then
`run folder|file|race|none`; `SAMPLE=0`, `KILL=1`, `REL=`/`EVDIR=` to test
a file already in the mount). `run` samples the file as on 2026-11-25
(64 KB at 32 MB strides, from dataless), evicts with
`evictUbiquitousItem`, then reads it whole and compares the checksum.

**Getting the 2026-11-25 setup on the current build.** Since 182 a CLI
package of a known type is reported as a package, so its members are no
longer items. To get a folder-reported package again: `lsregister -u
/Applications/T182Type.app` (`.t182vm` resolves to `dyn.`), then
`KIND=vm PKGSRC=cli NAME=X.t182vm tools/vm/package-thumbnail-check.sh
prep` (recorded as a folder), then `... stubtype` (the type is a package
again; the kind we recorded is kept). That is also the remaining
exposure after 182: a bundle enumerated before an app declaring its type
was installed.

| File | Evicted | Result |
|---|---|---|
| plain `t187/big.bin` | its folder | PASS |
| plain | the file | PASS |
| plain | its folder, during the sampling | PASS |
| plain | its folder, Provider killed before the read | PASS |
| `ThumbCLI.t182vm/Data/disk.img`, first download | parent `t182cli` | **FAIL** |
| `Fresh2.t182vm/Data/disk.img`, first download | parent `t182cli` | **FAIL** |
| `Part.t182vm/Data/disk.img`, first download | the bundle dir | PASS |
| `Fresh3.t182vm/Data/disk.img`, first download | the bundle dir | PASS |
| `Part.t182vm/Data/disk.img`, downloaded before, resampled | parent `t182cli` | PASS |
| `Full.t182vm/Data/disk.img`, read whole (`SAMPLE=0`) | the bundle dir | PASS |

**The failure** is the 2026-11-25 signature: after the evict, the read
gets one fetch, then fileproviderd's `update-item(... diffs:dataless)`
fails with `POSIX 22 / libfssync.VFSFileError 33 cannotMaterialize`,
`itemMaterializationFailed`, `requestMaterialization ... failed`,
`NSFileCoordinator: failed providing item`. After that every read fails
at once (`head`: "Error reading"; `cat`: ETIMEDOUT) and the file stays
dataless (0x40000060). Neither `pkill -KILL Provider` nor `killall
fileproviderd` clears it; `make vm-fixture` does.

**What's known about the trigger:**
- It takes a member of a package reported as a folder. A plain file
  never failed.
- In the 2/2 failures it was the member's first download, and the evict
  was on the package's parent. With the bundle dir evicted instead, 2/2
  passed. Too few runs to call that the rule.
- Reads of a member of a folder-reported package go through
  `NSFileCoordinator requested ... to provide item` (options
  `--------m`, 0x4000…), about one per partial read. Not checked
  whether a plain file's reads do the same.
- Ruled out: the bundle dir does not go dataless with the parent evict
  (both stayed 0x0), and fileproviderd logged no "demoted package" or
  recursive download. On 2026-11-25 the Provider was cold-started at the
  failing read, but `KILL=1` doesn't make a plain file fail.

**Priority: low** (user, 2026-11-26). After 182 this needs a package type
registered after its bundle was enumerated, so it should be rare. It is
unrecoverable short of a remount when it happens. The README documents it
under "Bundles download and evict whole".

**Next, if pursued:** more runs of the failing and passing shapes, to
see whether "first download + parent evict" is the rule. Then compare
what we return from the post-evict fetch (our info logs, captured live)
with a passing run, since fileproviderd rejects it with EINVAL. Also
whether an affected domain can be repaired by re-registering the item as
a package (a fix that would also cover the 182 kind-kept case).

## Update 2026-11-28 (guest): not about packages or evict; the trigger is a partial reply below an earlier one

Branch `fix-187`, guest build 88003d7f (main 2dccd8e9 plus this branch's
scripts). Replica test: `make vm-partial-range` (`tools/vm/partial-range-check.sh`).

**The 2026-11-26 rule was wrong.** On this build the plain `t187` file
failed too (2/2 before a guest reboot). Comparing all runs, pass or fail
was decided by one thing: whether the prefetch cache's last
fetchPartialContents reply happened to reach `[0, EOF)`. When it did, we
set `.knownSparseRanges` and fileproviderd marked the file whole
(`itemContentStatusChanged … partiallyMaterialized, watching`), so the
evict was a plain evict. When the cache had a hole, the file was still
partial, and the first read after the evict failed. "Package member",
"first download" and "parent evict" only changed the cache timing.

**No evict is needed.** Two 64 KB reads on a fresh 1 GB plain file are
enough. Each run used a new file:

| Reads (MB, in order) | Evict | Result |
|---|---|---|
| 0 only | the file | PASS (2/2) |
| 992 only | the file | **FAIL** (2/2) |
| 992 only | none | **FAIL** |
| 512, 0 | none | **FAIL**: the read at 0 |
| 700, 300 | none | **FAIL**: the read at 300 |
| 300, 700, then whole | none | **FAIL** at the read from 0 |
| 0, 512, then whole | none | **FAIL** at 32 MB (reply `[0, 96 MB)`) |
| whole | the file | PASS |

The signature is always the one from 2026-11-25: our reply succeeds,
fileproviderd's `update-item(… diffs:dataless)` fails with `POSIX 22 /
VFSFileError 33 cannotMaterialize`, and from then on every read of that
file fails at once with ETIMEDOUT. A guest reboot or `make vm-fixture`
clears it; killing the Provider doesn't.

**Rule, as far as the runs show:** fileproviderd rejects, for good, a
partial reply whose range starts below a range it already holds for the
file. A disjoint range above is accepted. The stride sampling passes only
while the cache keeps answering one growing region with a fixed start. An
evict doesn't reset fileproviderd's record of the ranges: the stride
failures were a read from 0 after evicting a file whose ranges began at
738 MB or 939 MB.

**This is broader than 187 as filed.** Any reader that touches a big file
out of order can hit it. That covers zip readers (end of the file first),
video files with the index at the end, and random access to disk images.
The cache region is about 64 MB, so only files well above that are
exposed. Not checked yet: whether the host's UTM disk images are exposed
(181 ran with images that were probably fully downloaded).

### Throwaway prototypes (not kept; patch in `build/187-prototype-superset.patch`)

`faults.json` `"partialReply"` picked the reply shape, Debug only:

- **exact** (report the aligned requested range, as the header's
  "either the requested range … or <0, file size>" suggests): fails on
  the first read of a fresh file. **round:1** and **round:4** (the
  request rounded out to 1 or 4 MiB) fail the same way. Only the cache's
  own region (a 64 MB window around the request) is accepted as a first
  reply. Not understood. One guess is that the reply must cover the
  kernel's page-in cluster, not just `minimalRange`. Open question 4.
- **superset** (the first reply is the cache region; after that, the
  region `content.ensure` returns over the union of everything reported
  so far and the request): **0 `cannotMaterialize`** in all four
  failing shapes. 700→300 and the tail read with a file evict PASS. 512→0
  and stride+folder evict read every sample fine, but the full read then
  crawled in 16 KB steps past 992 MiB until the harness's 120 s alarm.
  That's a prototype artifact: it asked `content.ensure` for `[0, just
  past the span)`.

### Proposal (for review; nothing implemented)

**A (recommended): one contiguous span per item, grown to cover each
request.** In the clean path of fetchPartialContents, a request outside
the item's materialized span extends the span to cover it, filling the
gap. The reply is then always one range holding everything reported
before, so it never starts below what fileproviderd has. Where:

1. Go, `content.ensure` / the prefetch cache (`session/partialrange.go`,
   the region records in `prefetch.bbolt`). For partial fetches, an item
   has at most one region. A request disjoint from it grows the region
   over the gap, the same way it grows forward today. The region
   persists, so the span survives a Provider restart. That matters
   because fileproviderd keeps its ranges across restarts and evicts.
2. Keep the span as metadata even if the cache drops the bytes (disk
   pressure, a new content version clears it). Otherwise a later request
   below the old span would start a second region, and we'd be back to
   the bug. A new contentVersion resets it, since fileproviderd then
   starts a fresh file.
3. Swift is unchanged apart from comments: it already reports the region
   Go returns, and `.knownSparseRanges` once that region is `[0, EOF)`.

Cost: reads at both ends of a big file download everything between. For
random access to a disk image the span soon becomes the whole file. That
is still much better than a file that can never be read again. The 180
sparseness goal then holds only for forward or clustered readers.

**B (simpler fallback): a request below the span gets the whole file**
(reply `[0, EOF)` with `.knownSparseRanges`). Every passing run in which
a reply reached `[0, EOF)` after earlier partial ranges supports it. It
costs more than A, because the first backward read downloads everything.

**C (last resort): drop `NSFileProviderPartialContentFetching`.** Every
read then downloads the whole file. Only if A and B turn out to hit
another rejected shape.

Not part of the fix, but worth checking once it's in: whether an item
already stuck can be repaired without a remount, e.g. by bumping its
contentVersion (`faults.json` `staleVersion` already does that).

**Verify:** `make vm-partial-range` all PASS (down, down-mid, tail-evict,
stride, control) on the fix branch's build, with no `VFSFileError` lines.
Plus Go unit tests for the single-region rule (disjoint request below and
above the region; a restart reloads the span; a version change resets
it), then the full runbook §10 list.

**Also:** the README paragraph this branch added (under "Bundles download
and evict whole") blames bundles. Rewrite or drop it with the fix.
Proposed priority: **high**. It can make any large file permanently
unreadable until a remount, and reading out of order is common.

### Open questions

4. Why does an exact or 4 MiB-rounded reply fail on a fresh file, while
   the cache's 64 MB window around the request works? It matters for
   how small A's first reply can be.
5. Is a span that grows in both directions enough in every case, or does
   fileproviderd also reject a reply that starts below its own range but
   covers it? The superset runs say it accepts that. Recheck with the
   real implementation.
