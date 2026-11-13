---
id: 131
title: "actionaudit reports every change in a subpath mount as a MISSING/UNEXPLAINED pair"
status: done
priority: medium
type: bug
created: 2026-11-07
updated: 2026-11-13
tags: [actionaudit, subpath, tooling, audit]
related: [091, 109, 050]
---

## What happened

050's VM check (2026-11-07) ran `cmd/actionaudit` on R124-media, a
subdomain mounted at `media/` of its source. Each of the five test files
showed up twice:

```
[MISSING] manifest=8fc1e63f… path="c050-new.bin" … absent from the diff
[UNEXPLAINED] manifest=8fc1e63f… path="media/c050-new.bin" added (f) in the diff …
```

## Cause

The log records paths relative to the subdomain's root (the store's root
is the slice). The snapshot diff is relative to the source root. The audit
compares them unchanged.

## Fix

Give actionaudit the subpath (a `-subpath` flag, or read it from the
store's meta / the domain's DomainConfig) and prefix logged paths with it
before matching. Diff entries outside the subpath belong to other
subdomains of the same source: report them as INFO, not UNEXPLAINED.

The 15 MISMATCH findings in the same run were rebases from the 124
race tests, where four subdomains share one writer log. Check whether
they are the same cause (rebase counts per slice vs. a whole-source diff).

## Acceptance

Rerun on a copy of the R124-media store: no MISSING/UNEXPLAINED pairs for
files committed through the mount. A test in `cmd/actionaudit` with a
sliced fixture.

## Update 2026-11-13

- Fixed (branch fix-131): `actionaudit -subpath <dir>`. Logged paths get the prefix; diff entries outside the slice are one INFO summary; a batch or rebase whose diff has nothing under the subpath is INFO (another slice's, shared log, no session tag); rebase counts compare against the slice's diff entries only.
- The 15 MISMATCH findings: same cause. A slice's rebase counts its own subtree, the audit compared them with the whole-source diff (`TestAuditRebaseSliceCountsOwnSubtree` shows 1 logged vs 2 in the source diff → MISMATCH without `-subpath`, none with it).
- Tests: `cmd/actionaudit/slice_test.go`, a two-slice fixture (media/, docs/): without `-subpath` the 131 pair appears, with it only INFO; a real MISSING/UNEXPLAINED inside the slice is still reported; other-slice batch and rebase are INFO. The R124-media store copy from 2026-11-07 is not kept, so no rerun on it. Runbook §9 documents the flag.
- Subpath is a flag, not read from the store: the store has no subpath record.
- Resolution (2026-11-13, user): merged to main. VM gate not run: the change is only the `actionaudit` tool and docs.
