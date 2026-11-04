# store.bbolt — what it tracks

- confirm the database contains a record for every file in the mounted volume

Per-domain "mutable top" over one kopia snapshot (the *base*): one record per
item fileproviderd has seen, which holds the item's base DirEntry plus any local
edits not yet uploaded. Opened by `store.Open` (gokopiafp/store/store.go:386) at
`<group>/domains/<domain-id>/store/store.bbolt`, next to `delta/` (dirty file
content). Writes go to in-memory pending maps first. `drainLoop`
(store.go:653) then writes them to bbolt in one batched `Update` (store.go:672-748).
So the KV may lag memory but is never ahead of it. Each row below names the
in-memory call that queues the write.

## Buckets (store.go:54-58)

| Bucket | Key | Value | Tracks |
|---|---|---|---|
| `items` | item ID (`root`, `i<N>`) | JSON `Record` (store.go:64-144) | One item: current placement (`parent`,`name`), base DirEntry (`base`) + base placement (`baseParent`), `dirty`/`contentFile`/`gen`, `tombstone`/`tombstoneManifest`, local metadata (`mode`,`xattrs`,`metaModified`,`metaGen`,`bsdFlags`,`btime`), `symlinkTarget`, `packageType`, `enumeratedAt` (dir-listing cache), `firstCommitSkipAt` |
| `children` | `parentID\0name` (store.go:502) | child item ID | Index of the current placement (the live tree); covers only registered/created children |
| `modified` | item ID | `0x01` | Items for which `Record.Modified()` (store.go:175) is true: not yet captured by a snapshot. Loaded at open so the `items` bucket is never scanned (store.go:444) |
| `tombstones` | `parentID\0name` (base placement) | tombstone item ID | Deletes that are not purged at commit. `rebaseDir` uses them to check lineage (prompts/047) |
| `meta` | string key | string | `seq` (ID counter, store.go:997), `baseManifest` + `baseManifestTime`, `subpath` (session.go:772), `manifestSet` (snapshots.go:163), `changeGen` (snapshots.go:349), `lastGracefulCloseAt` (session.go:993) |

## Writes

| Writes | Code path | When |
|---|---|---|
| root record; meta `baseManifest`/`baseManifestTime` | `Store.Hydrate` store.go:1021, called from `opRepoOpen` session/session.go:837 | Domain opens with no root record yet (first mount), session.go:800 |
| record (`base`=`baseParent`) + `children` | `Store.Register` store.go:1145, called from `registerBaseChildren` session/ops.go:795 (and `rebaseDir` rebase.go:256,355; `resolveOrFaultChild` session/putback.go:330) | `dir.enumerate` (`opDirEnumerate` ops.go:682) lazily faults in base children; rebase sees new upstream names; put-back path walk |
| `enumeratedAt` | `Store.MarkEnumerated` store.go:1963, from ops.go:805 and rebase.go:158,314 | After a directory listing is fully materialized |
| new record (no base, dirty) + `children` + `modified` | `CreateFile`/`CreateDir`/`CreateSymlink` store.go:1236/1316/1288, from `createEntry` ops.go:1114 | FP `createItem` (`opItemCreate` ops.go:969); put-back `tipDirForPath` putback.go:271 |
| `packageType`, xattrs, `bsdFlags`/`btime` | `MarkPackage` store.go:1347, `SetMetadata` store.go:1451, `SetDiskAttributes` store.go:1502, from session/package.go:110-127,236 | FP create/modify of a package (bundle): its files are imported |
| record with base and no `baseParent` + `children` | `Store.Graft` store.go:1201, from `opPutBackAccept` putback.go:188 | Put Back of an item from another snapshot or source |
| `contentFile`, `gen`, `dirty`, `size`, `modTime` | `Store.UpdateContent` store.go:1397, from `opItemModify` ops.go:1255 | FP `modifyItem` with new contents |
| `mode`/`xattrs`/`metaModified`/`metaGen` | `Store.SetMetadata` store.go:1451, from ops.go:1287 (modify), ops.go:1092 (create) | FP `modifyItem`/`createItem` that sets permissions or xattrs |
| new placement + `children`; a tombstone record at the old base placement | `Store.Rename` store.go:1554, from ops.go:1210 | FP `modifyItem` that moves or renames the item |
| `tombstone=true` at the base placement + `tombstones` index | `Store.Delete` store.go:1601 (via `putRecordLocked` store.go:599), from `opItemDelete` ops.go:1387, package.go:54,83 | FP `deleteItem` of a base-backed item; replacing a package's contents |
| new `base`, `baseParent`=`parent`; clears `dirty`/`contentFile`/metadata overrides/`firstCommitSkipAt`; sets `tombstoneManifest`; meta `baseManifest`/`baseManifestTime` | `Store.CommitSnapshot` store.go:2012, from `commitSnapshotToStore` createsnapshot.go:444 | A kopia snapshot finished uploading (debounced `doSnapshot` debounce.go:312, or explicit `opSnapshotCreate` ops.go:575) |
| `firstCommitSkipAt` | `Store.MarkCommitSkipped` store.go:1903, from `logCommitSkip` createsnapshot.go:252 | At commit, a dirty item is missing from the uploaded tree |
| new `base` on clean records; meta `baseManifest`/`baseManifestTime` | `Store.AdvanceBase` store.go:1940 (rebase.go:149,307,318); `SetMeta` rebase.go:163-164 | Rebase onto a newer external snapshot: `rebaseToLatest` snapshots.go:191, from `workingSetChanges` snapshots.go:384 (FP working-set `enumerateChanges`) |
| `dirty`/`contentFile` re-marked | `Store.reconcile` store.go:901 | `Open`: a delta file exists that the KV never recorded (crash before drain) |
| meta `manifestSet` / `changeGen` / `lastGracefulCloseAt` | `poll` snapshots.go:163 / `bumpChangeAnchor` snapshots.go:345 / `close` session.go:993 | Repo poll (`opRepoPoll` ops.go:942) / working-set feed has changes / graceful session close |

## Removals

| Removes | Code path | When |
|---|---|---|
| `items` + `modified` row of a local-only or not-yet-committed grafted item; its `children` entry | `Store.Delete` store.go:1601 → `deleteRecordLocked` store.go:607 (store.go:1635) | FP `deleteItem` of an item with no real base placement |
| `children` entry at the old placement | `removeChildLocked` store.go:620, from `Rename` store.go:1583 and `Delete` store.go:1627 | FP move/rename/delete |
| all registered descendants (record + `children`); their delta files | `purgeChildrenLocked` store.go:1657 | Recursive FP delete; the parent's single tombstone hides the base subtree |
| `modified` row (record kept) | drain store.go:701 when `Modified()` becomes false | After `CommitSnapshot`. A tombstone leaves `modified` once `tombstoneManifest` is set |
| delta content files (not bbolt) | `CommitSnapshot` store.go:2108; `UpdateContent` store.go:1439; `reconcile` store.go:929,948 | After commit; superseded generation; crash leftovers at open |
| record + `children` entry of a clean item that disappeared upstream | `Store.Forget` store.go:1982, from `forgetSubtree` rebase.go:386 | Rebase: the item is gone from the newer snapshot |
| tombstone record + `tombstones` entry | `Store.ClearTombstone` store.go:1841, from `rebaseDir` rebase.go:350 | Rebase: the deleted name reappears upstream in a manifest that descends from the one that captured the delete. This is the only tombstone GC. A non-descendant manifest makes a conflict instead (rebase.go:346) |
| meta `lastGracefulCloseAt` (set to "") | `logColdStart` session.go:1012 | Every open: cleared right after it is read |
| whole store dir (store.bbolt, delta, prefetch, stats) | `Shared.removeStateDir` app/Shared/SharedConstants.swift:84, from `DomainModel.removeDomain` app/KopiaBrowser/DomainModel.swift:720 (also :538, KopiaBrowserApp.swift:81) | Domain removal, after `NSFileProviderManager.remove` succeeds |

`meta` keys are never deleted; drain only calls `Put` on them (store.go:735).
