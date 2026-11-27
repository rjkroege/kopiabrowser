---
id: 181
title: "A running VM's disk image in a r/w mount is re-read whole at every debounce snapshot"
status: open
priority: medium
type: enhancement
created: 2026-11-15
updated: 2026-11-27
tags: [snapshot, debounce, upload, vm, writer]
related: [180, 179, 072, 182, 074]
---

## Restart notes (2026-11-27)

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
