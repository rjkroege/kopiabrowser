---
id: 171
title: "Rerun fp120 on the host against the fixed build"
status: done
priority: medium
type: test
created: 2026-11-12
updated: 2026-11-23
tags: [fp120, host, verify, 164]
related: [120, 151, 164]
---

## Goal

One fp120 run on the host with the current Release, to confirm the guest
result (0 MISMATCH) holds on the real machine.

## Context

The only host run was 164's Z run on `debugexercise` (2026-11-10), before
the 164 fixes; it found the MISMATCHes fixed since (158, 159, decision 22).
Every later fp120 run was on the guest. Host Release c28b6ef0 (deployed
2026-11-11) has all fixes.

## Task

1. With the user's go-ahead, run `tools/fp120-scenario.sh` in a r/w host
   domain (as Z did: a scratch folder under `debugexercise`), then fpaudit.
2. Record agree / known-limit / MISMATCH and pending counts here; file any
   MISMATCH.
3. Note the scenario folder and snapshots it leaves, for cleanup (see 174).

## Update 2026-11-16: deferred until the next host redeploy

User decision: run this after the making import drains and the host is redeployed with current main (the host still runs Release 887b5a25, without 154/167/168/170). Then remount a scratch r/w domain (e.g. debugexercise) and run Task 1 there. Not now: making had about 135k items queued, and every mounted domain is a slice of the shared `/a` source, so the scenario's snapshots would land in that lineage.

## Host run 2026-11-23

Host Release 314a4b83 (build 3681). The scenario ran in debugexercise, a
r/w slice of `/a`; it was the only mounted domain.

```sh
MOUNT=~/Library/CloudStorage/KopiaBrowser-debugexercise \
APP=$PWD/dist/export/KopiaBrowser.app KOPIA=/usr/local/bin/kopia \
SOURCE=rjkroege@adaskin:/a PREFIX=debugexercise FPAUDIT=$PWD/build/fpaudit \
tools/fp120-scenario.sh -t fp120-20261122T223632Z --go-ahead all
```

The host's `/usr/local/bin/kopia` uses its own config
(`~/Library/Application Support/kopia/repository.config`), which is already
connected to the production repository, so collect needed no Keychain work.

**Result: 326 agree, 4 known-limit, 0 MISMATCH.** The guest result holds on
the host.

- The known limits are the expected four: `btime.txt` (113), `chgrp.txt`
  (117), `hl-link.txt` (116) and `noxattr.txt` (112).
- fpstate over the whole domain: everything is 0 except one `dir-version`
  (info, the root after a commit, 145). Nothing is pending anywhere in the domain.
- `fileproviderctl dump`: stream reset no, errors 0.
- FPCK failed to complete with FPCKDomain 65, as on the guest. Its findings
  are only the known kinds: `different_creation_date` ×5 and a symlink
  `different_document_size`.
- As on the guest, `evict.txt` wasn't dataless right after
  `evictUbiquitousItem` (eviction is asynchronous). A read then
  re-downloaded it.

### Left for cleanup (the user's task, as in 174)

- Folder `debugexercise/fp120-20261122T223632Z` in `/a`.
- Snapshots of `rjkroege@adaskin:/a`: `76e455ff23f0c51532dee2ac3387aea6`
  (06:36:48), `e6713d3e0929d36b9fe5abcacb98dd56` (06:37:46) and
  `2729a2291882b112efe3d13650429819` (06:39:45, latest). Later snapshots
  will contain the folder until it is deleted.

## Closed 2026-11-23

The user closed 171 after the host run above (0 MISMATCH).
