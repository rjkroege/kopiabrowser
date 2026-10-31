---
id: 119
title: "fileproviderd loops modifyItem on the synthetic .metadata_never_index every 200 ms: its mtime is year 0001"
status: in-progress
priority: high
type: bug
created: 2026-10-31
updated: 2026-10-31
tags: [fileprovider, reconciliation, loop, git, never-index, mtime]
---

## Goal

The synthetic `.metadata_never_index` file that every live `.git`
directory carries (prompts/053, prompts/085) must not set off a
reconciliation loop.

## Context

Seen live on domain `making`, 2026-10-31, after downloading the clone
`_drafts/supragenius-hybrid-74d`:
- 11:29:50–11:31:14: 414 `modifyItem start item=i67/.metadata_never_index
  fields=128` (128 = contentModificationDate), about every 200 ms, each
  answered in 2 ms. It stopped on its own.
- 11:49:56 onward: the same for `i50/.metadata_never_index`, 352 calls by
  11:51:07 and still going. fileproviderd at about 22% CPU.
- fileproviderd's side: `update-item(... requested:<... mt:-62135769600.0>
  diffs:mtime|evictionUrgency) why:itemChangedRemotely`, then a
  `reconciliation update` with the FP item at
  `sver:.metadata_never_index|0|-62135769600.0|0| cver:neverindex`.

**Cause.** `neverIndexSentinelItemFor` (`session/snapshots.go`) left
`ModTime` zero. Go encodes it as `0001-01-01T00:00:00Z`, so the item's
`contentModificationDate` is year 0001 (-62135769600). fileproviderd
apparently cannot give the file on disk that date, sees the disk and the
item still differ, and sends another `modifyItem`. Our modify on the
sentinel is a no-op that echoes the same item back (prompts/085), so it
never converges.

## Change

- `neverIndexSentinelItemFor` sets `ModTime` to a fixed
  `neverIndexSentinelModTime` (1970-01-01 UTC), and its `Version` becomes
  `neverindex-1970` so fileproviderd takes the new date for sentinels it
  already knows.
- `TestNeverIndexSentinelModifyAndDeleteSucceed` checks the echoed item's
  `ModTime`.

## Acceptance criteria

- [x] Go tests pass.
- [ ] Live: download a clone with a `.git` directory; no repeated
  `modifyItem … .metadata_never_index` lines (`/usr/bin/log show --info`),
  and fileproviderd's CPU settles.

## Notes

- If the loop persists with a 1970 date, try the parent `.git`
  directory's mtime, or check fileproviderd's log for which field still
  differs.
