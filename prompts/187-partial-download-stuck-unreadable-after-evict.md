---
id: 187
title: "A file sampled with fetchPartialContents, then evicted, stays unreadable: every read fails with ETIMEDOUT and fileproviderd never calls fetchContents"
status: closed
priority: high
type: bug
created: 2026-11-26
updated: 2026-11-28
tags: [fileprovider, partial-content, evict, download, materialize]
related: [182, 179, 180]
---

## Seen (guest, build 6f44ace0, 2026-11-25 04:20–04:40)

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

Branch `investigate-187`, guest build 80aa757e (main plus the 182 fix),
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

Branch `fix-187`, guest build b517b5d5 (main 9d4af792 plus this branch's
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

4. ~~Why does an exact or 4 MiB-rounded reply fail on a fresh file?~~
   Answered below: fileproviderd needs a partial reply of at least 32 MiB.
5. Is a span that grows in both directions enough in every case, or does
   fileproviderd also reject a reply that starts below its own range but
   covers it? The superset runs say it accepts that. Recheck with the
   real implementation.

## Update 2026-11-28, later: a partial reply must be at least 32 MiB (open question 4)

Same guest and build, prototype modes `pad:N` (reply from the aligned
request start to N MiB past its end) and `low:N` (from N MiB below the
request start to its end), added to `build/187-prototype-superset.patch`.
`partial-evict-check.sh` gained `READSZ`, `NOCACHE=1` (F_NOCACHE on the
reader) and `NOFULL=1` (judge by the sample reads only). Every row is the
first read of a fresh 1 GB file at 700 MiB, so no earlier range exists:

| Reply | Length | Result |
|---|---|---|
| region (today: the 64 MiB cache window) | 64 MiB | ok |
| exact (64 KiB request), 2 runs | 64 KiB | FAIL |
| exact, 4 KiB read (reply rounded to 16 KiB) | 16 KiB | FAIL |
| exact, F_NOCACHE, 64 KiB and 4 KiB reads | 64 / 16 KiB | FAIL |
| pad:8, pad:16, pad:24, pad:30, pad:31 | 8–31 MiB + 64 KiB | FAIL |
| pad:32, 2 runs | 32 MiB + 64 KiB | ok |
| low:16, low:31 | 16 / 31 MiB + 64 KiB | FAIL |
| low:32 | 32 MiB + 64 KiB | ok |

Every FAIL is the usual `cannotMaterialize`, after which the file is stuck.

**What this shows:**
- **It isn't kernel read-ahead.** fileproviderd's request and the file
  coordinator's range were exactly the reader's read (`range: <734003200,
  65536>`, or `4096` with the small read). F_NOCACHE changed nothing.
  `low:32` ends at the request's end and passes, so covering past the
  read isn't needed.
- **It's the length, not the position.** A reply of 32 MiB or more is
  accepted on either side of the request, and anything up to 31 MiB +
  64 KiB is rejected. Today's head reply, `[0, 32 MiB)` (exactly 2^25),
  is accepted, so the bar is 32 MiB, give or take that last MiB.
- **It's fileproviderd's limit, not ours.** The Go cache has no 32 MiB
  constant. Its window is 64 MiB centred on the request
  (`prefetch.DefaultWindow`), so a reply is never under 32 MiB, even at
  offset 0. That window is the only reason partial fetching works at all.
- Not tested: a reply under 32 MiB that ends at EOF but doesn't start at 0.
  Whole-file replies of small files (`[0, EOF]`) are fine.

The header says nothing about this ("any properly aligned range that
covers the requested range"; "either the requested range … or <0, file
size>"). Literally following its "requested range" advice breaks every
read.

**Effect on the proposal:**
- **A:** every partial reply must be at least 32 MiB or the whole file.
  This includes the first reply and any reply that grows the span.
  Today's window gives that only by accident, so the fix should enforce
  it explicitly. Check that nothing shrinks the window below 64 MiB: the
  byte cap of prompts/132, or a configured `Window`.
- The two rules are separate. The order rule stands: in 512 → 0 the
  rejected second reply was `[0, 32 MiB)`, which is accepted as a first
  reply.
- Worth reporting to Apple (Feedback Assistant). The undocumented
  minimum, and the permanent stuck state after one rejected reply, both
  look like fileproviderd bugs.

## Update 2026-11-28, chunks: the order rule, exactly

The user's idea: track which 32 MiB-aligned chunks have been fetched, and
reply with whole chunks. Prototype modes (in `build/187-prototype-superset.patch`):
`chunk` replies with only the 32 MiB-aligned chunks the request touches.
`chunkup` replies from those chunks up to the end of the highest chunk
reported so far. Each row is a fresh file, judged by the sample reads
(`NOFULL=1`):

| Mode | Reads (MiB) | Replies (MiB) | Result |
|---|---|---|---|
| chunk | 700 | [672, 704) | ok |
| chunk | 0, 512 | [0, 32), [512, 544) | ok |
| chunk, 2 runs | 0, 512, 256 | …, then [256, 288) | **FAIL** at 256 |
| chunkup, 2 runs | 0, 512, 256 | …, then [256, 544) | ok |
| chunkup | 512, 0 | [512, 544), then [0, 544) | ok |
| chunk, 1000 MiB file | 995 | [992, 1000), 8 MiB, ends at EOF | ok |
| chunk, 1000 MiB file | 990 | [960, 992) | ok |

**Order rule, stated to fit every run so far.** A partial reply R is
rejected for good if fileproviderd already holds a range H with H.start >
R.start and H.end > R.end. In words: a reply may start below a held
range only if it reaches past that range's end. A reply above everything
held is always fine, and holes below the top are fine until something
fills them. The earlier failures all fit: 512 → 0 `[0, 32)`, 0/512 then
`[0, 96)`, and the stride reads from 0 after an evict.

**Size rule, refined.** A reply must be at least 32 MiB, or end at EOF:
the 8 MiB last chunk `[992, 1000)` was accepted (1 run). Whole-file
replies remain fine.

**For the chunk design:** forward reads fetch and report only the chunks
they touch. A backward read, or a read into a hole, reports from its
chunk to the end of the highest chunk held, fetching every missing chunk
in between first (288 MiB for the 256 MiB read above). The reboot
question (does fileproviderd forget its ranges?) wasn't tested:
`make vm-restart` rebuilds the fixture, so the item doesn't survive.

## Update 2026-11-28, chunks again: 32 MiB chunk replies fail when they touch held data

Before implementing the chunk design, two more prototype modes were run
(fresh 1 GB file each, samples only). `chunkrun` extends a chunk reply
down over adjacent held ranges to the start of their run, and up to cover
every held range that isn't strictly below it with a gap.

| Mode | Reads (MiB) | Replies (MiB) | Result |
|---|---|---|---|
| chunk | 0, 64 | [0, 32), [64, 96) | ok |
| chunk, 3 runs | 0, 32 | [0, 32), then [32, 64) | **FAIL** at 32 |
| chunkrun, 2 runs | 0, 32 | [0, 32), then [0, 64) | **FAIL** at 32 |
| chunkrun | 0, 32, 64, evict, read 32 | (stuck at 32 already) | FAIL |
| chunkrun | 512, 0 | [512, 544), then [0, 544) | ok |
| chunkrun | 0, 512, 544 | …, [512, 544), then [512, 576) | **FAIL** at 544 |
| region (today), whole-file read, evict, read at 300 | — | post-evict [268, 332) | FAIL |

The table counts the chunk-mode `at:0,32,64` runs from the
inside-a-held-range check, which failed at 32 before their evict, as
adjacency evidence.

**The chunk design doesn't work as stated.** A forward read that needs
the next adjacent chunk fails, whether the reply is just that chunk or
also covers the held chunk below. The passing region-mode runs grow their
reply from the same start by about **64 MiB** each time (`[0, 32)`, then
`[0, 96)`, `[0, 160)`, …; head and stride runs). Growth by **32 MiB**
(`[0, 32)` → `[0, 64)`, `[512, 544)` → `[512, 576)`) fails.

**What every observed run fits, so far:**
1. A first reply needs at least 32 MiB, or to end at EOF.
2. A reply disjoint from and **above** everything held is accepted at
   32 MiB (`[0, 32)` then `[64, 96)`; `[0, 32)` then `[512, 544)`).
3. A reply **below** a held range is rejected unless it covers it
   (`[0, 32)` after `[512, 544)` fails; `[0, 544)` passes).
4. A reply that **touches or overlaps** held data fails when it adds
   only 32 MiB, and passes when it adds about 64 MiB or more. Where the
   threshold lies between 32 and 64 MiB is untested. Nor is it known
   whether it's the new bytes or the reply's length past the held end
   that counts.
5. A reply **inside** a held range (after an evict) fails, at least when
   it doesn't cover the whole held run (`[268, 332)` after the whole file
   was held).

**Consequences:**
- The superset prototype (proposal A) is the shape most consistent with
  this. Its replies always cover every held range and grow by today's
  window. It had 0 `cannotMaterialize` in 4 failing shapes, but it was
  only ever tested with today's 64 MiB growth.
- Any design that must re-report held ranges needs their bytes in our
  cache. That fails for a file larger than the cache's byte cap (2 GiB,
  or 10% of free space). Today's code likely has the same exposure:
  after the oversized entry is dropped, a fresh window lands inside or
  next to fileproviderd's held range. Packages don't hit it, because they
  are fetched whole (`materializePackage`), so big plain files only.

## Update 2026-11-28, growth threshold, and the chosen fix

Prototype mode `grow:N` (built on `chunkrun`): when the reply touches held
data, it reaches N MiB past the end of the held run. `POSTFAULTS` switches
the mode before the post-evict read. Fresh 1 GB file each:

| Mode | Reads (MiB) | 2nd reply (MiB) | Past held end / past request | Result |
|---|---|---|---|---|
| grow:32 | 0, 32 | [0, 64) | 32 / 32 | FAIL |
| grow:40 | 0, 32 | [0, 72) | 40 / 40 | FAIL |
| grow:48 | 0, 32 | [0, 80) | 48 / 48 | FAIL |
| grow:56 | 0, 32 | [0, 88) | 56 / 56 | FAIL |
| grow:64 | 0, 32 | [0, 96) | 64 / 64 | ok |
| grow:64, 2 runs | 0, 40 | [0, 96) | 64 / 56 | ok |
| grow:80 | 0, 40 | [0, 112) | 80 / 72 | ok |
| grow:64, then evict, read 32 as grow:0 | 0, 32, evict, 32 | 3rd: [0, 96) (exactly the held run) | 0 new | ok |
| grow:64, then evict, read 32 | 0, 32, evict, 32 | 3rd: [0, 160) | 64 new | ok |

(The first grow run was invalid: a missing clamp sent the cache's whole
region every time. Only its post-evict rows, whose logged replies are
what was sent, are counted.)

**Rule 4, measured:** a reply that touches held data must reach at least
**64 MiB past the end of the held range it touches** (56 fails, 64
passes). It's the held end that counts, not the request: a read at 40
with reply `[0, 96)` passes. After an evict, a reply that covers the held
run exactly passes too, so the 64 MiB applies only while fileproviderd
still has the bytes. The fix always adds the 64 MiB, which satisfies both
cases.

### Chosen fix

fileproviderd accepts a partial reply R (as far as every run shows) when:
1. R is at least 32 MiB long, or ends at EOF. The whole file is always fine.
2. Every range H it holds is either strictly below R with a gap, or
   covered by R.
3. If R touches or covers held data, R reaches at least 64 MiB past the
   end of the highest held range it covers, or ends at EOF.

One rejected reply leaves the file unreadable until a remount, so every
reply is computed by one function from what fileproviderd holds:

```
C = 32 MiB, G = 64 MiB
replyRange(held, size, [s, e)):            // [s, e) aligned request
  if size <= C: return [0, size)
  R = [alignDown(s, C), min(alignUp(e, C), size))
  repeat until no change:
    for H in held with H.end >= R.start and H not inside R:
      R = [min(R.start, H.start), max(R.end, H.end)]
  if any H in held has H.end >= R.start:   // R touches or covers held data
    R.end = min(size, max(R.end, top + G)) // top: highest held end in R
  return R
```

- **held** is what we have reported for the item: the merged union of
  every reply. It is persisted in `prefetch.bbolt` (its own bucket) with
  the item's ObjectID, and reset only when the ObjectID changes.
  It's kept when the cache drops the item's bytes, and on Evict
  (EvictHierarchy). fileproviderd keeps its ranges across an evict, and
  we're never told about one. A whole-file fetchContents sets it to
  `[0, size)`.
- **Bytes.** Go grows the cache to cover R before cloning, so the reply
  holds real bytes. FillHoles still fills the clone's holes in R
  (prompts/180).
- **Byte cap.** A sequential reader's reply re-covers its run from the
  start, so the run's bytes must stay in the cache. An item whose held
  ranges aren't the whole file is exempt from LRU and byte-cap eviction
  (prompts/132) and from the oversized drop. Otherwise a file bigger than
  the cap would re-download its whole run on every step. Its bytes still
  count toward the cap, so other items go first. The cost is disk for a
  big file that is read partly and then left. fileproviderd's copy is an
  APFS clone of ours, so the two mostly share blocks while both exist.
- **Ordering.** Swift's fetch queue is concurrent. Go computes and
  records R under the item's cache lock, and Swift holds a per-item lock
  from the content.ensure call until the completion handler returns. So
  fileproviderd gets an item's replies in the order they were computed.
- **Dirty items.** A partial fetch of a dirty item replies with the whole
  file (`[0, size)`). Today it replies with the exact range, which
  breaks rule 1.
- **Cost.** Forward reads stay sparse: a seek above everything held
  fetches one 32 MiB chunk. A backward read, or a read into a hole,
  downloads from there to 64 MiB past the top of what's held. For random
  access to a disk image, that soon becomes the whole file.

**Tests:** Go table tests from the guest runs above. A property test
checks random request sequences against a model of rules 1–3: every
reply must be accepted, cover the request, and be aligned. Cache tests
cover persistence, the ObjectID reset, survival of Evict and cap
eviction, and the cap exemption. Live: `make vm-partial-range` all PASS,
with no VFSFileError, then the full runbook §10 list.

## Update 2026-11-28, implemented on fix-187 (ff031416, 6913d45f)

**Rule 3, corrected while writing the model test.** Two guest results
contradicted "always 64 MiB past the held end": `[0, 544)` over a held
`[512, 544)`, and `[256, 544)` over `[0, 32)` + `[512, 544)`. Both were
accepted, and both end exactly at the top of the held data. So the 64 MiB
applies only when a reply extends **past** the held data. Ending exactly
at it is fine, and 32–56 MiB past it fails. `ReplyRange` therefore stops
a backward read, or a read into a hole, at the top of what's held (the
tested shape), and adds 64 MiB only to a reply that already reaches past
it. The test `TestReplyModelMatchesGuest` pins the model to every guest
result above.

**What changed:**
- `prefetch/reply.go`: `ReplyRange` (the rule) and `replyAccepted` (a
  model of what fileproviderd accepts, for tests).
- `prefetch/cache.go`:
  - `EnsurePartialInto` decides the reply, grows the cache over it, clones
    it, and records it as held, all under the item's lock.
  - `MarkHeld` records a whole-file fetchContents.
  - Held ranges live in their own `held` bucket and outlive the cache's
    bytes, Evict and a reopen. A new ObjectID resets them.
  - A partly held item is exempt from the file-count and byte caps and
    from the oversized drop (`pinnedLocked`).
- `session/ops.go`: content.ensure with an alignment goes through
  `contentEnsurePartial`. Without one (fetchContents), the whole file is
  marked held. The unused `alignedRegion` trim is gone.
- `Extension.swift`:
  - `ItemLocks` serializes an item's fetches from content.ensure through
    the completion handler.
  - A dirty item's partial fetch replies with the whole file.
- `README.md`: the bundle paragraph is replaced by "Large files download
  in pieces of 32 MiB or more".

**Verified:**
- `make test`, and `go test -race ./prefetch`, pass.
- `make vm-partial-range` on guest build ff031416: all 7 cases PASS
  (down, down-mid, tail-evict, forward, hole, stride, control), with 0
  VFSFileError lines. Before the fix, down, down-mid, tail-evict and
  stride failed every time, and forward and hole failed with 32 MiB chunk
  replies (prototype).
- Runbook §10 gate on guest build ff031416 (later commits change only
  tests and docs): `make vm-test-swift ARGS=--fixture` (ext 225, 1 skipped;
  app 104; 0 failures), `vm-ui-smoke`, `vm-package-roundtrip` and
  `vm-e2e` (accept, write-accept) all PASS. One Swift test
  (`…EditedMidFetch`) expected the old exact dirty range, and was updated
  to the whole-file reply. actionaudit: not run, because nothing in the
  write, snapshot or rebase path changed. content.ensure is read-only.
- A full 1 GB read after the samples took 11–23 s, against 9 s for the
  control. A reply that has to cover earlier samples downloads up to them
  in one go.

**Known costs, accepted for now:**
- **A partly read big file keeps its cached pieces** until it is
  downloaded in full, its content changes, the EvictHierarchy action
  drops it, or the domain is removed. Finder's Remove Download doesn't
  tell us. That is disk, uncapped, per partly read file. Follow-up if it
  matters in practice: unpin after a long idle period, accepting a
  re-download of the run on the next read.
- **Reads far apart in a big file download what lies between** (README).
- **Untested:** whether fileproviderd forgets its ranges after a reboot.
  If it does, the fix is only more conservative than needed.

## Update 2026-11-28: merged and deployed to the host

Merged into main as 680d200d (not pushed). Host Release 680d200d (build
3742) deployed with nothing mounted. Notarization was Accepted and
stapled. The DMG step failed on the known ambiguous Developer ID
(harmless). ArchiveIntermediates records were unregistered (count 0),
pluginkit points at `dist/export`, and the Go archive's vcs.revision is
680d200d. The user remounts.

**Still to watch on the host:** fileproviderd log lines with
`cannotMaterialize` / `VFSFileError 33` on the KopiaBrowser domains.
There should be none for files read after this deploy.

## Update 2026-11-28: host check on build 3742, clean

The user remounted (bins, debugexercise, vmimages). Read-only tests on
`vmimages`:

- **basilisk.zip (152 MiB):** 64 KiB reads at the end, then 80 MiB,
  then 0 (the zip pattern). Replies: `[128, EOF)` (a short last chunk),
  `[64, EOF)`, then `[0, EOF)`, so the file was marked whole (`0x40`).
  `unzip -t`: no errors.
- **chopin.tar.bz2 (5.6 GiB, stays partial):** reads at 5000, then 4900
  MiB. Replies: `[4992, 5024)`, then `[4896, 5024)` (backward, ending at
  the top of the held data). A read at 4950 needed no fetch. After
  `evictUbiquitousItem` on the file, the read at 4950 got `[4896, 5024)`,
  exactly the held run, from the cache in 28 ms. 4900 and 5000 were then
  covered. Every block had the same SHA-1 before and after the evict.
  About 128 MiB was downloaded.
- fileproviderd: 0 `cannotMaterialize` / `VFSFileError` lines since the
  deploy.

## Closed 2026-11-28

Closed by the user after the clean host check on build 3742. Fix: main
680d200d (`prefetch.ReplyRange`, held ranges in `prefetch.bbolt`, Swift
per-item fetch lock, whole-file dirty replies). Replica test: `make
vm-partial-range`. Follow-up, only if it matters in practice: the pinned
pieces of a partly read big file use uncapped disk until the file is read
whole, its content changes, or the source is unmounted.
