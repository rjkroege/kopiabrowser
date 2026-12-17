---
id: 183
title: "A commit by a sibling slice of the same kTLD is reported as a CONFLICT (external snapshot) on the next slice's commit"
status: done
priority: low
type: bug
created: 2026-11-16
updated: 2026-11-23
tags: [subpath, conflict, commit, logging, 091, 124, 126]
related: [091, 124, 126, 162]
---

## Seen live (host, Release 3e1d7c6b, 2026-11-16)

At 06:14:35 the lifestages Provider (pid 5477) logged:

```
CONFLICT: an external snapshot advanced the source while local edits were pending; kept both (last-writer-wins)
```

The user had connected no other client. All five mounted domains (moviez,
making, pim, lifestages, software) are subpath slices of one kTLD,
`rjkroege@adaskin:/a` (091: one source, one shared lineage).

Snapshot list for `rjkroege@adaskin:/a` (`kopia snapshot list --all`), with
the top-level entry each one changed (`kopia ls -l` diffed between
neighbours):

| time (EST) | root object | changed |
|---|---|---|
| 2026-11-15 13:45:56 | kb24ee83… | (earlier) |
| 2026-11-16 05:50:36 | k1b4b5c2… | moviez/ |
| 05:56:03 | k4557a14… | moviez/ |
| 05:58:07 | k0af06af… | moviez/ |
| 05:58:59 | k1daee4d… | moviez/ |
| 06:01:50 | k73fc39a… | moviez/ |
| 06:14:34 | k242aa62… | lifestages/ only; every sibling entry unchanged |

The moviez commits match Provider 1357's working-set replies at 05:50:51,
05:56:09, 05:58:15, 05:59:05 and 06:01:51.

The logs are saved in `build/conflict-lifestages-2026-11-16/`:
`kopiabrowser.{ndjson,txt}` holds every KopiaBrowser line from 05:00, and
`fileproviderd-lifestages.txt` holds fileproviderd's lines for this domain
(`4{34}2`), 06:00–06:30. Release writes no Go log, so the Go side of the
commit isn't recorded.

## Cause

`detectConflict` (`gokopiafp/session/debounce.go`) compares the source's
latest manifest with this session's `baseManifest`:

```go
return latest.ID != base
```

A slice's `baseManifest` moves only when that slice commits or rebases. So
any commit by a sibling slice makes the next commit of every other slice
report a conflict. The commit itself is right. The subpath splice (124)
reads the kTLD's current latest and replaces only this slice's entry, and
the 06:14:34 snapshot shows that every sibling survived. Only the event
and its CONFLICT log line are wrong. With five slices mounted, this fires
on almost every commit after another slice's, so the line is noise that
would hide a real conflict from another machine.

## Proposal

For a subpath session, report a conflict only when **this slice's**
subtree moved:
- resolve `s.subpath` in the latest manifest (`DescendVia`, as
  `rebaseToLatest` does) and compare its object ID with the slice root the
  base came from (the base manifest's subpath entry, or a stored
  `baseSliceObject`);
- a full-source session (no subpath) keeps today's check.

Better still, fold this into 126 (rebase onto the latest before
committing). There a moved slice is a real rebase, not a log line.

## Verify

- Go test: two sessions on different subpaths of one source. Commit A,
  then commit B: no `conflict.detected`. A third session on A's subpath
  with an edit, after A commits: `conflict.detected`.
- `TestConcurrentWriterConflict` still passes (full source).
- `make test`, then the full runbook §10 list.

## Fix (2026-11-23)

`detectConflict` keeps the manifest-ID check for a full-source session.
For a subpath session, once the IDs differ it calls `sliceMoved`, which
descends `s.subpath` in the base manifest and in latest and reports a
conflict only if the slice's object ID changed. If the base manifest is
gone (retention) or the slice is missing from either manifest, it reports
a conflict, the old answer. 126 (rebase before commit) is still the larger
fix and stays in the backlog.

Test: `TestSubpathSiblingCommitIsNotConflict` (session/subpath_test.go).
Slices A (media), B (docs) and C (media) are opened on one source. B
commits, then A's check is false. A commits, then C's check is true. On
the old code the test fails at A's check. `TestConcurrentWriterConflict`
and the other subpath tests pass.

## Merge gate (2026-11-23)

Runbook §10 on guest build 7fafdffa: make test PASS; vm-test-swift
--fixture PASS (ext 224, 1 skipped; app 104); vm-ui-smoke PASS;
vm-package-roundtrip PASS (the first run refused with "KopiaWriter isn't
running" right after vm-deploy, before anything had connected; it passed
on the re-run); vm-e2e PASS (accept, write-accept); vm-fixture restored.
I didn't run actionaudit: the change only affects whether the
conflict.detected event fires, not what a commit writes. Merged to main.
Host not redeployed. The live check: with several slices of /a mounted,
no CONFLICT line after a sibling's commit.

## Restart notes (2026-11-23 evening)

Deployed to host as Release 2db2b9f9 (build 3692). The live check was
started but not finished: the session stopped when the user switched
networks. To finish it: mount two or more slices of /a, commit in one, and
then in another. Watch with `/usr/bin/log stream --level info --style compact
--predicate 'subsystem == "org.liqui.kopiabrowser"'` and grep for
`CONFLICT|conflict\.detected|snapshot\.completed`. Pass: no CONFLICT line.
Before blaming the code for a failure after the network change, check for
B2 dial/DNS errors.
