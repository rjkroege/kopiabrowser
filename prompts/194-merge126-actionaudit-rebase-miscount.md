---
id: 194
title: "vm-merge126 fails: actionaudit finds the two-writer rebase logged as updated=1 added=1 removed=1 when the snapshots differ by 2 entries"
status: open
priority: medium
type: bug
created: 2026-12-15
updated: 2026-12-15
tags: [rebase, actionaudit, vm-gate, merge126, two-writer]
related: [126, 191, 009]
---

# vm-merge126 fails on actionaudit: a rebase logs a removal that isn't there

## What happens

`make vm-merge126` (runbook §10 gate) fails in its two-writer case on
every run since at least 2026-12-15, on main and on branches:

```
== two-writer: their commit from the kopia CLI ==
their snapshot 93f6d977… (was cfdbbbc1…)
our snapshot 41cc7ff2…
changed ./README.txt (size 67 -> 76)
added file ./ours-126.txt (9 bytes)
writer log: the commit rebased onto 93f6d977… itself
[MISMATCH] manifest=93f6d977… path="" rebase from cfdbbbc1… logged
  updated=1 added=1 removed=1 (sum 3) but the diff has 2 entries
MERGE126: FAIL: actionaudit found problems (above)
```

The two-writer behaviour itself is right: our commit rebased onto their
snapshot and kept both changes. What fails is the count: the writer's
rebase stats log a removal that the repository diff doesn't show.

## Evidence

- 2026-12-15, guest build of `fix-191-stall` (14ab16ac): 3 of 3 runs fail
  identically (build/gate-191stall.log, build/merge126-rerun1.log,
  build/merge126-rerun2.log).
- 2026-12-15, guest build of main ee8f2876 (no fix-191-stall): same
  mismatch (build/merge126-main.log). So it is not the 191 stall fix.
- 2026-12-08: the same code (fix-191 rebased onto 190, now main a5c43ef4)
  passed vm-merge126 with actionaudit clean, twice. Something other than
  the session code changed since: the guest fixture, the kopia CLI on the
  guest, timing, or the check script.

## To find out

1. Which entry is the logged "removed": run the check with the writer log
   kept and read the rebase's per-item lines (`stats rebase`, and the
   rebase's item decisions) for the root directory.
2. Whether the miscount is the rebase (a real wrong removal that the
   commit then undoes, which would matter) or only its stats (a counting
   bug, which only misleads actionaudit and the logs).
3. What changed since 2026-12-08: compare `merge126-check.sh` runs then and
   now (fixture contents, the CLI's README edit, the order of the two
   commits).

Until this is fixed, vm-merge126 fails on every branch; the 191 stall fix
was merged past it on 2026-12-15 by the user's decision, with main shown
to fail the same way.
