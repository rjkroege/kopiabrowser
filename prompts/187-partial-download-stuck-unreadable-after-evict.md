---
id: 187
title: "A file sampled with fetchPartialContents, then evicted, stays unreadable: every read fails with ETIMEDOUT and fileproviderd never calls fetchContents"
status: open
priority: low
type: bug
created: 2026-11-26
updated: 2026-11-26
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
