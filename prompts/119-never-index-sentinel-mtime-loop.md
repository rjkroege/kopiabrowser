---
id: 119
title: "fileproviderd loops modifyItem on the synthetic .metadata_never_index every 200 ms: its mtime is year 0001"
status: done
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

`neverIndexSentinelItemFor` (`session/snapshots.go`) now sets every field
fileproviderd sees to a fixed, valid value (user's request, 2026-10-31:
"be sure that the synthetic file has valid metadata"):

| Item field | Swift property | value |
|---|---|---|
| `ModTime` | `contentModificationDate` | 2020-01-01 00:00:00 UTC (fixed, never "now", so the item never changes) |
| `Mode` | `fileSystemFlags` | `0644` (user read+write) |
| `Size` | `documentSize` | 0 |
| `Type` | `contentType` | `"f"`, plain file |
| `UnderGit` | `contentType` | true (generic type, like the rest of `.git`) |
| `Version` | `itemVersion` | `neverindex-2`, changed so fileproviderd takes the new metadata for sentinels it already knows |
| `Xattrs`, `PackageType`, `SymlinkTarget`, `Dirty`, `Uploading` | | empty / false |

No item reports a creation date (`Item.swift` has no `creationDate`), so
fileproviderd keeps its own `ct`, as for every other item.

Tests: `checkNeverIndexSentinelMetadata` (`session/never_index_test.go`)
checks every field above, and that the JSON Swift decodes has no
`0001-01-01` time. It runs on all three paths that return the sentinel:
`dir.enumerate`, `item.get` and `item.modify`.

## Acceptance criteria

- [x] Go tests pass.
- [x] Live, 2026-10-31 12:13–12:15 (domain `making`, build of
  `deploy-115-119`): download, Remove Download and re-download of
  `supragenius-hybrid-74d`. No `modifyItem … .metadata_never_index` in
  10 minutes. fileproviderd updated the sentinel six times, only for
  `dataless`/`evictionUrgency`, each with `mt:1577836800.0`. The file on disk
  shows `Jan  1 09:00:00 2020` (JST), size 0. fileproviderd at 0% CPU.
  Merged to main 2026-10-31.

## Notes

- If the loop persists with a 1970 date, try the parent `.git`
  directory's mtime, or check fileproviderd's log for which field still
  differs.
