---
id: 174
title: "Leftover test data: 164 decision 26 cleanup in /a and ~/Deploy/versionprobe on the guest"
status: done
priority: low
type: chore
created: 2026-11-12
updated: 2026-11-16
tags: [cleanup, host, guest, 164]
related: [164, 171]
---

## Goal

Remove test leftovers, once the user confirms.

## Context

- Production `/a` (164 decision 26, the user's own task, "I'll do it
  later"; not known to be done as of 2026-11-12): folders
  `debugexercise/fp120-20261110-170810` and
  `debugexercise/fp120-20261110-170923`; snapshots
  `faacc5af36b63e17a67064de029bb093`, `1d5f723bc7eb8627f12f9ecd1ac3114d`,
  `bb6a50d72bf85c3f7cce007030cb1edb`, `af746d6b842920f856fa5f460a06733c`,
  `1dbf85afdba117d1247ded07e2624348`. Deleting the second folder also
  clears the swapA/swapB pending items (158).
- Guest: `~/Deploy/versionprobe`, a probe binary from 164 group J.

## Task

1. Ask the user whether `/a` is done; if not, they do it (or approve it).
2. Delete `~/Deploy/versionprobe` on the guest.
3. Add any leftovers from 171.

## Done 2026-11-16

- `/a`: the latest snapshot (kcb64009…, 2026-11-16 06:31) has no `debugexercise/fp120-20261110-*` folders. None of the five listed manifests is in `kopia snapshot list rjkroege@adaskin:/a --all --manifest-id`.
- Guest: `~/Deploy/versionprobe` deleted.
- `/a/debugexercise` still holds older live-test items: `Gap113.nib`, `Gap113b.nib`, `hl116/` (89 MB), `r117`, `c050-live-060959.bin` (50 MB), `piddle`, `pupu` and `RawDraw-cc-Technical-Progress-Reviewed.pdf`. The user chose to keep them: debugexercise is the scratch area for live tests, and 171 will use it again.
- 171's leftovers (task 3) will be recorded in 171 when it runs.
