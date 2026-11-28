---
id: 181
title: "A running VM's disk image in a r/w mount is re-read whole at every debounce snapshot"
status: done
priority: medium
type: enhancement
created: 2026-11-15
updated: 2026-11-28
tags: [snapshot, debounce, upload, vm, writer]
related: [180, 179, 072, 182, 074]
---

## Restart notes (2026-11-27)

**Answered 2026-11-27, see the Update at the bottom.** A member write arrives
as a plain file modify (not a package modify), and each one `io.Copy`s the
whole file into the delta area. Next: clone instead of copy, then debounce.

**State.** Nothing started on 181. main is at the 182 merge (bfed5863)
plus the 182 host note (b64ba2d7), not pushed. Branch `investigate-187`
(8338647f) holds 187's repro and README note, not merged. Host runs
Release 530631de (build 3704), code-identical to main for 182. Guest runs
9e93d0c0 (fix-182), fixture fresh, `/Applications/T182Type.app`
registered.

**182 changes this issue, check it first.** Since 182 a `.utm` is
reported as a package: one item, its members invisible to fileproviderd
(`Record.PackageType`, `store/packagetype.go`). What the 2026-11-15 log
below shows (per-file `modifyItem` for the `.qcow2` and `efi_vars.fd`)
was the folder-reported case. For a package, a change inside the bundle
should arrive as one `modifyItem` of the package with a *directory*
contents URL, and `replacePackageContents` (`session/package.go`)
deletes every child and re-imports the bundle: `importTree` →
`createEntry` → `Store.CreateFile`, which `io.Copy`s each file into the
delta area (`store/store.go`, `writeContent`). So a running VM may now
cost a **full copy of the bundle per modify** (56 GB for `macOS 2.utm`),
on top of the rehash at each snapshot. Unverified: whether fileproviderd
sends a package modify for every write burst, and how often. This could
be a regression from 182 for the user's real workflow (running Debian
from the r/w "software" mount), so it comes before the debounce options
below.

**First step (guest, no code change):** a `.t182vm` package in KopiaTest
(`KIND=vm PKGSRC=cli tools/vm/package-thumbnail-check.sh prep`, 1 GB
`Data/disk.img`; guest needs ≥ 4 GB free, `make vm-fixture` resets).
Materialize it, then rewrite a few MB of `Data/disk.img` in place every
10 s for 2–3 minutes (a `dd conv=notrunc` loop through the mount). Watch:
- fileproviderd: `modifyItem` for the package root, how often, which
  fields (`contents=true`?);
- our log: `item.modify` on the package, and its duration;
- the guest's delta area size (App Group `domains/<id>/store/…`) and
  disk free during the loop;
- snapshots (`make vm-kopia ARGS='snapshot list --all'`).

Then the same with a plain 1 GB file (`tools/vm/partial-evict-check.sh
prep` makes `t187/big.bin`) as the baseline.

**Depending on the answer:**
- If a package modify copies the whole bundle: the fix is in the package
  modify path first. Options: clone instead of copy (`clonefile` when the
  contents URL and the delta area are on the same volume), or compare
  per member (size, mtime, then content) and replace only the changed
  members. Then the original 181 options.
- If not: the original 181 options below, with "large file" meaning a
  large member of a package as well.

**Host facts.** "software" is domain
`4425C6EB-9E80-49DD-82AE-ED4E4446715D`, `virtual-machines` i5, Debian
i17 (dataless after the 182 checks), `macOS 2.utm` i19 (dataless, 56 GB:
don't trigger a read). Don't run a VM on the host from the mount for
this until the guest answers the question above.

## Seen live (host, 2026-11-15)

The user ran `virtual-machines/Debian 11 (Xfce).utm` from the r/w "software" domain (a slice of `rjkroege@adaskin:/a`). fileproviderd sent `modifyItem … contents=true` for the `.qcow2` and `efi_vars.fd` (07:14:49), and debounce snapshots followed at 07:13:41, 07:18:53 and 07:23:03.

## Problem

- While a VM runs, QEMU or Virtualization.framework writes to its disk image continuously. Each write that fileproviderd hands over as a modify marks the file dirty and re-arms the debouncer (`session/debounce.go`: 30 s quiet, **5 min max latency**).
- So a busy VM gets snapshotted at least every 5 minutes. Each snapshot hashes the whole changed file, because kopia's uploader re-reads a modified file end to end. For the 56 GB `macOS 2.utm` image that's 56 GB of local reads and hashing per snapshot, even though only the changed chunks upload. With [[180-downloads-lose-sparseness]] the holes are hashed as zeros too.
- A snapshot of a disk image taken mid-run is at best crash-consistent, so the intermediate snapshots are of little use anyway. What matters is the image after the VM has stopped.
- Each intermediate snapshot also churns the source's retention (see 072: one source, one lineage, shared with every other slice of `/a`).

## Options (to decide)

1. **Hold commits for files that are open for writing** (by any process) and snapshot once they're closed and quiet. fileproviderd doesn't tell us who has a file open; the Provider would need `proc_listpidspath` or similar, or a heuristic (below).
2. **Per-file quiet period that scales with size:** a dirty file over N GB must be quiet for M minutes (no further modify) before it's included; the rest of the batch commits as usual. The 5-minute max latency doesn't apply to it.
3. **Recognize VM bundles** (`.utm`, `.vmwarevm`, `.pvm`, `.vbox` …) and treat their contents as in (2).
4. **Fork change:** let the uploader rehash only changed ranges. That needs to know which ranges changed. FileProvider hands over a whole new file, so this would mean diffing against the previous clone (APFS doesn't expose that), which is probably not cheap.

(2) and (3) need no kopia change. (1) is the most accurate. Recommendation: (2), with (3) as the default list of bundle types it applies to.

## Verify

- Go test on the debouncer: a large dirty file keeps being held while modifies keep arriving, and commits once it has been quiet for the threshold; small files in the same batch commit on the normal schedule.
- Guest: a ~4 GB image in KopiaTest, rewritten every 30 s for 10 minutes. One snapshot after the writes stop, not one every 5 minutes.
- actionaudit over the window, and the full runbook §10 list before merging.

## Update 2026-11-27: guest check (build 9e93d0c0)

Ran the first step from the restart notes. `KIND=vm PKGSRC=cli` prep
(`t182cli/ThumbCLI.t182vm`, 1 GB `Data/disk.img`), materialized it with
`cat`, then `dd bs=4m count=1 conv=notrunc` at a random offset every 10 s
through the mount.

**The package path doesn't run. A member write is a plain file modify.**
fileproviderd sent one `modifyItem item=i13 name=disk.img fields=129
contents=true` per write (18 in a 3-minute loop, 42 in a 7-minute loop),
never a modify of the package root. So `replacePackageContents` isn't
involved, and 182 is no regression here. The plain-file baseline
(`t187/big.bin`) would take the same path, so I skipped it.

**Each modify copies the whole file.** `item.modify` took 0.9–1.5 s for
1 GB, each time. `Store.UpdateContent` → `writeContent` (`store/store.go`)
`io.Copy`s the new contents into the delta area and `fsync`s it, then
drops the previous generation. The delta area went from 1 MB to 1025 MB on
the first modify, stayed at 1025 MB while the writes went on (one
generation at a time), and was cleared by the commit. So disk use is
bounded at one copy, but the I/O is a **full read + write + fsync of the
file per write burst**. For `macOS 2.utm` (56 GB) that's 56 GB copied per
modify, which at the guest's ~1 GB/s is close to a minute each, possibly
more often than one per minute. This is a bigger cost than the rehash at
snapshot time.

**The debounce behaves as the issue says.**
- 3-minute loop (18:35:26–18:38:18): one snapshot at 18:38:48, 30 s after
  the last write. `files_hashed:1`, 2.3 s.
- 7-minute loop (18:41:33–~18:48:30): a snapshot at 18:46:38 *while the
  writes went on* (5 min max latency), then one at 18:48:58 (30 s quiet).
  Each one hashed `disk.img` whole (`files_hashed:1`, 2.2–2.5 s for 1 GB).

**What this changes in the plan.**
1. Fix the per-modify copy first: clone the contents URL into the delta
   area (`unix.Clonefile`, as `prefetch/cache.go` does) when both are on
   one volume, and fall back to the copy otherwise. That makes a modify
   O(1) whatever the file size. It applies to every file, not just VM
   images. (The package re-import in `importTree` → `CreateFile` copies
   the same way and should get the same change, even though this test
   didn't reach it.)
2. Then the original 181 options (2)+(3) for the snapshot-time rehash and
   the mid-run snapshots.

Fixture state after the check: `t182cli/ThumbCLI.t182vm` is in KopiaTest
with three extra snapshots. `make vm-fixture` resets it.

## Update 2026-11-27: part 1 done (branch fix-181-clone, 7105acfe)

`Store.writeContent` now `fclonefileat`s an `*os.File` source into the
delta area and falls back to the copy when it can't clone (not a regular
file, not at offset 0, another volume). The clone gets mode 0600 and loses
the source's xattrs except `com.apple.provenance` (the kernel puts that on
every new file, so a copy has it too). That covers `UpdateContent`,
`CreateFile` and the package import. Tests: `store/clone_test.go` uses
sparse sources, since a copy fills the holes and a clone doesn't (checked
by disabling the clone: both tests fail with "copied, not cloned").
`go test -race ./...` passes (after `tools/rmrepo.sh && tools/mkrepo.sh`:
the host fixture was half-built, with no `config`).

Guest, same 3-minute loop on the deployed 7105acfe:
- `modifyItem` 8–13 ms (was 900–1500 ms). The first took 345 ms,
  including the writer's launch.
- Free space didn't drop 1 GB on the first modify (8396 → 8392 MB; before
  the fix, 8969 → 7944 MB). `du` of the store still reports 1025 MB
  because it counts the clone's shared blocks.
- One debounce snapshot, 30 s after the last write, `files_hashed:1`,
  2.9 s: part 2 (the rehash and the 5-min snapshots) is still open.

Not merged: the §10 gate is still to run, and part 2 goes on the same
branch.

Part 2 (next): options (2)+(3), i.e. a large dirty file (or anything
inside a VM bundle type) is held until it has been quiet for M minutes,
outside the 5-minute max latency, while the rest of the batch commits on
the normal schedule. N and M are still to be picked.

## Update 2026-11-27: open files, mmap, overlapping snapshots, xattrs

**No overlapping snapshots.** The debouncer is the session's single
execution slot (`session/debounce.go`, prompts/047): a debounce fire, a
manual snapshot and a poll/rebase never run at once, and its timer isn't
read while a snapshot runs. Modifies during a snapshot fold into one
follow-up snapshot (`TestDebounceCoalescesWhileSnapshotInFlight`). The
running snapshot uploads a hard-linked freeze of each delta file
(`overlay.freezeContent`), so a modify during the upload doesn't change
what it reads; the item stays dirty for the next one.

**fileproviderd reports a file held open only when it's closed** (guest,
`/tmp/t181mmap.py`, writes of 4 MB every 10 s to `disk.img`):
- mmap `MAP_SHARED`, no `msync`, 2 min of writes, held open 1 min more:
  no `modifyItem` until the close, then one, `fields=1` (contents, no
  mtime change). The snapshot after it matches the file (SHA-256 of the
  mount file = SHA-256 of the snapshot's file), so the mapped writes
  were in the contents handed over.
- `pwrite` on one fd, 2 min plus 1 min held: one `modifyItem` at the
  close, `fields=129`.
- `pwrite` on one fd for 12 min: none during, one at the close, one
  snapshot after.
The earlier `dd` loop got a modify per write only because `dd` closes
the file every time.

So a VM that keeps its disk image open for its whole run (QEMU, VZ)
should cause one modify and one snapshot of the image, at shutdown, not
one every 5 minutes. The host's 2026-11-15 sequence (snapshots at
07:13:41, 07:18:53, 07:23:03, with modifies of the `.qcow2` and
`efi_vars.fd` together at 07:14:49) looks more like a VM stopped or
restarted than writes during a run. The log lines from then are gone
(the writer log was reset on 2026-11-26, and the unified log has rotated
past it). Not tested: a process that closes the fd but keeps writing
through a mapping that is still in place.

**Part 2 threshold:** the user picked 200 MB (not 1 GB) for the 10-minute
quiet hold. But since files held open don't produce modifies, check
whether part 2 is needed first: deploy part 1 to the host, run the Debian
VM from "software", and look at which items each snapshot carried
(`modified going into upload`).

**Xattr test.** `session/large_xattr_test.go`: a 256 MB sparse file
keeps its xattrs (Finder tag, FinderInfo, an app xattr) through
item.create, a contents-only modify, a contents+xattrs modify, and the
snapshot after each. A package member keeps them through a package
create and a package modify (`importTree` reads them from the bundle on
disk). Each step also checks that the delta file is a clone, so the test
covers the clone path. Checked by mutation: skipping the xattr store in
item.create or in `importTree` fails both tests.

## Update 2026-11-27: §10 gate PASS on d78fe2be

Guest build d78fe2be: `make test` PASS; `vm-test-swift ARGS=--fixture`
(ext 224 tests, 1 skipped, 0 failures; app 104 tests, 0 failures);
`vm-ui-smoke`, `vm-package-roundtrip`, `vm-e2e` (accept, write-accept)
PASS; `vm-fixture` restored.

actionaudit (§9) over a fresh write run on the guest (mkdir `a181`,
small + 300 MB files, mkdir, then an in-place 4 MB modify of the big
file, a rename into `sub/`, a delete, an append to README.txt): 2
debounce uploads, **0 UNEXPLAINED, 0 MISMATCH**, 6 MISSING. All six are
diff limitations: the first upload's 4 are the children of the new
`a181` (SnapshotDiff doesn't recurse into an added subtree, as in 164),
and the second's 2 are the directories `a181` and `a181/sub`, whose
children changed. `kopia ls -r` on both manifests shows the expected
trees; README.txt has the edit; the snapshot's `big.bin` SHA-1 matches
the mount's (e76f8c4f1ff4).

## Update 2026-11-27: merged and deployed to the host

Merged into main as 1d18df45 (not pushed). Host Release 1d18df45
(build 3714) deployed with nothing mounted: notarization Accepted, and
the DMG step failed on the known ambiguous Developer ID (harmless).
ArchiveIntermediates records unregistered (count 0), and pluginkit
points at `dist/export`. KopiaWriter was stopped by `quit-app` and will
start from the new build. The user remounts.

**Next (host):** remount "software", run the Debian VM from it, and use
the writer log's `modified going into upload` lines to see which items
each snapshot carried. If the disk image only shows up in the snapshot
after shutdown, part 2 (200 MB / 10-min hold) isn't needed. Still
avoid starting `macOS 2.utm` (56 GB, dataless) from the mount: the first
read materializes all of it.

## Update 2026-11-27: regression on the host, fixed (ef45b9b6)

The host's first Debian run on 1d18df45 failed every package modify of
`Debian 11 (Xfce).utm`: the sandboxed writer got EPERM removing
`com.apple.quarantine` from a member's clone, and part 1 failed the whole
write over it. `replacePackageContents` had already cleared the package,
and a debounce snapshot (4b6e8cd6) recorded the bundle with no files.
Filed as 189 (a package replace isn't atomic). The local bundle was
cloned to `~/kopiabrowser-181-backup/` first; the user said the run's
changes needn't be kept.

Fix (2e5233a2, merged ef45b9b6): the strip is best-effort, since
snapshots and the op layer take xattrs from the record, not from the
delta file. Tests fake the EPERM in the store and through a package
modify. §10 gate PASS on 2e5233a2. actionaudit skipped: the only change
is that an xattr removal failure no longer fails the write, and nothing
on the guest's audit path removes xattrs that way. Host Release ef45b9b6 (build
3718) deployed with nothing mounted (notarization Accepted, ArchiveIntermediates
count 0, pluginkit → dist/export).

Lesson: the guest checks never had a quarantined bundle member, and the
guest's writer may remove xattrs the host's can't. A guest check that
writes through the mount a package whose members a sandboxed app
quarantined would have caught this.

Next: remount "software", replace the empty package with the backup,
check the snapshot, then the Debian run again.

## Update 2026-11-27: Debian run on the host (build 3718)

The bundle was first restored: the user deleted the empty package and
copied the backup back in (`createItem` of the ~2 GB package in 56 ms,
quarantined members included). Snapshot b5962ef7 has it with 5 files,
2 dirs, 2,052,790,993 bytes, the exact sum of its members.

Then a ~3.5-minute Debian run from the mount (QEMU pid held the `.qcow2`
and `efi_vars.fd` open from 17:15:37 to 17:18:10):

    17:14:48  package modify (VM start)       → snapshot 78b359ef 17:15:35
    17:15:52  package modify (image open)     → snapshot e47556ab 17:16:50
    17:16:52  package modify                  → snapshot 328f37d1 17:17:49
    17:17:51  package modify
    17:18:10  package modify (QEMU closed it) → snapshot 68e72020 17:19:06

**A package is reported about once a minute while a member changes, even
with the member held open.** That's unlike the guest's held-open plain
file, which got nothing until close (Update above): the "part 2 may be
unneeded" note there is wrong for packages. Since the debouncer's 30 s
quiet period is shorter than that 60 s cadence, every modify got its own
snapshot: 4 snapshots, 3 of them mid-run, each hashing the whole 2 GB
bundle (17–28 s) and adding a manifest to `/a`. For `macOS 2.utm`
(56 GB), hashing alone would outlast the minute between modifies.

Every package modify succeeded (no EPERM, no Finder badge): the
quarantine fix holds.

**Part 2 is needed, at the package level.** Hold a dirty package whose
content is over 200 MB (or a dirty file over 200 MB) until it has had no
modify for 10 minutes; it is exempt from the 5-minute max latency, and
everything else in the batch commits on the normal schedule. For this
run that would have been one snapshot, about 10 minutes after the
shutdown.

## Update 2026-11-28: part 2 done, merged, deployed with 189

Branch fix-181-hold (936200f7), merged into main as ffec32b4. Design as
in the Update above: a debounce snapshot holds a file of 200 MB or more,
or a package whose files total that, while it was written less than
10 minutes ago (`session/hold.go`). The overlay leaves a held item out
of its parent's store listing without masking its name (the base listing
supplies its committed entry, or nothing). The commit leaves held records
modified and doesn't mark tombstones under them captured
(`CommitSnapshotKeeping`). A debounce run with only held changes makes no
snapshot, and a timer reschedules the debouncer when the earliest hold
expires. Snapshot Now and the shutdown flush hold nothing; close
reschedules the debouncer when a hold is pending, so the flush runs.

Tests (`session/hold_test.go`, real fixture repo, 1 MB threshold, a test
clock): a new large file held while a small one commits; a committed
large file held at its old object, the hold restarted by another write,
no snapshot while only it is modified; a package held at its old tree
with its deletion's tombstone still pending; Snapshot Now and small files
not held; close commits a held item. Mutation checks: never holding,
marking held tombstones captured, and no reschedule at close each fail a
test (the last two only after tightening the tests: the first close test
called doSnapshot directly, and ignored waitForEvent's result).

Gate PASS on 936200f7 (`go test -race -timeout 30m ./...` 14 min,
`make test`, Swift, ui-smoke, package-roundtrip, e2e, fixture). Live on
the guest: a 300 MB file and a small one written through the mount; the
debounce snapshot a3c2fc67 has `small181.txt` and not `big181.bin`
(`held at their committed version: items=[i9]`, `next try in 9m31s`).

Known limits: a held item renamed while held is absent from snapshots
until its hold ends (its old placement is tombstoned); holds are in
memory, so a writer restart releases them.

Host Release ffec32b4 (build 3726), with 189, deployed with nothing
mounted: notarization Accepted (DMG step failed on the known ambiguous
Developer ID), ArchiveIntermediates count 0, pluginkit → dist/export.

## Closed 2026-11-28: host Debian run on build 3726

Debian run from "software" on host Release ffec32b4 (build 3726), the
VM's QEMU process holding the `.qcow2` and `efi_vars.fd` open from
04:45:25 to 04:58:01:

    04:45:26  package modify (VM start, 51 ms)
    04:58:00  package modify (shutdown, 148 ms)

No snapshot of "software" during the run (on build 3718 the same run
made 4). No package modifies between start and shutdown either: on
3718 they came once a minute, each just after a commit, so the commits
themselves seem to have caused fileproviderd to recheck the bundle. The
qcow2 inode QEMU held matched the path throughout. A `README.md` edit in
"making" (another slice of `/a`) committed normally at 04:54:23
(aa540c1f), so only the held item waited. The release snapshot was due
about 05:08:30; the user closed the issue before it, and the guest
already showed a held 300 MB file committed 10 min 31 s after its write
(da0dc510).

Closed by the user. Follow-ups not filed: a held item renamed while held
is out of snapshots until its hold ends; holds are in memory and a
writer restart releases them.
