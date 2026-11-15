---
id: 181
title: "A running VM's disk image in a r/w mount is re-read whole at every debounce snapshot"
status: open
priority: medium
type: enhancement
created: 2026-11-15
updated: 2026-11-15
tags: [snapshot, debounce, upload, vm, writer]
related: [180, 179, 072]
---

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
