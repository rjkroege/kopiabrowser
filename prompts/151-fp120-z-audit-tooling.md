---
id: 151
title: "120 sub-prompt Z tooling: fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only"
status: in-progress
priority: high
type: feature
created: 2026-11-09
updated: 2026-11-09
tags: [fileprovider, audit, fpaudit, fpstate, vm, 120]
---

## Goal

Fpaudit on fpdb/fpstate, the scenario script and expected-state table, the Audit Subtree action; dry-run on a guest KopiaTest domain only. A stream split out of 120 on 2026-11-09.

## Context

- [[120-sanity-check-extension-fileproviderd-communication]] sub-prompt Z,
  invariant I9, and its restart notes (fpdb/fpstate already exist).
- [[145-fpstate-reconciliation-backlog-tool]] (`gokopiafp/fpdb`,
  `cmd/fpstate`, `consistency.go`), [[122-kvdump-against-live-store-empirical-check]]
  (`cp -c` clone, `Options.Timeout`).
- prompts/113, 116, 117 (live checklists are the model).
- `design.md` §5 Q5 "Limits"; `runbook.md` §0, §2 ("System FileProvider
  machinery", "Hard links"), §3 (KopiaTest), §4, §9, §10;
  `tools/vm/README.md`; the `kopiabrowser-deployment` skill.
- Code: `gokopiafp/cmd/fpstate`, `gokopiafp/fpdb`, `gokopiafp/fswalk`,
  `cmd/linkaudit`, `app/Provider/Info.plist` (actions), `Extension.swift`
  `performAction`.

## Task

1. `tools/fp120-scenario.sh`: Z step 1. The mount root is a parameter;
   default to a guest KopiaTest mount. Never default to debugexercise.
2. The expected-state table, written into this issue before any run.
3. The "Audit Subtree" action plus a read-only `debug.subtree` FFI op,
   writing `$CONTAINER/logs/audit-<ts>.json` with `makeItem` output and the
   materialized/pending enumerators (Z steps 2, 3a).
4. `gokopiafp/cmd/fpaudit`: built on `fpdb` and fpstate's `consistency.go`
   (no parallel joiner), adding the expected-state and `kopia ls` legs (Z
   step 5).
5. **Dry run on a guest KopiaTest domain only**, under the VM token. Record
   the fpaudit output and explain or list every MISMATCH.
6. **Stop.** The host debugexercise run needs a separate go-ahead from the
   user. Never `--add-test-domain` on the host.

## Acceptance criteria

- The scenario script, expected table, action/op and fpaudit, with Go unit
  tests for fpaudit's joins.
- One guest KopiaTest dry run recorded; MISMATCHes listed.
- `runbook.md` documents Audit Subtree and fpaudit; `design.md` Q5 updated
  if limits change.

## Notes

- Worked by a sub-agent in its own git worktree (coordinated from 120,
  2026-11-09). Don't edit 120 or 121; the coordinator copies Findings there.
- Any `make vm-*` (or any host xcodebuild) needs the VM token from the
  coordinator: one holder at a time. End with `make vm-fixture`.
- Swift tests are checked only via `make vm-test-swift ARGS=--fixture`.
  Never `make test-swift`/`make app`/`make release` on the host (live
  Provider running).
- Never `find`/`ls` under `~/Library/CloudStorage`. Never `kill` the
  Provider. Never open fileproviderd's db directly (`fpdb.Clone`). Never
  write the production repo. Use `/usr/bin/log`.
- The host fixture `/tmp/kopiabrowser-testrepo` is shared across worktrees:
  never run `mkrepo.sh`, `rmrepo.sh`, `make clean`, `make test-cover`.

### What was built (2026-11-09)

- `gokopiafp/fpcheck`: fpstate's `consistency.go` moved out of `cmd/fpstate`
  into a package, with `Index` (fileproviderd rows by ID and inode, the
  reconciliation FS → FP map, store and FP paths) as the one join.
  `Consistency` runs on it; fpstate is unchanged in behaviour (its tests
  pass as they were). Also `ReadStore` (`cp -c` clone, bolt with Timeout),
  `ReadNDJSON`, `Walk`, `SplitIgnored`, `ParseStructural`.
- `debug.subtree` (`gokopiafp/session/subtree.go`): read-only
  `Store.ChildrenOf` walk, each item built as `item.get` builds it
  (`itemFromRecordLive` + `markUploading`); package descendants left out,
  `.git` sentinel included (as `dir.enumerate`), a target inside a
  package lists the package; capped at 100,000 items. `subtree_test.go`.
- "Audit Subtree" action (`app/Provider/Info.plist`, `TRUEPREDICATE`) →
  `Extension.auditSubtree` writes `$CONTAINER/logs/audit-<ts>.json`:
  `makeItem` of every `debug.subtree` item, plus fileproviderd's
  materialized and pending sets from
  `enumeratorForMaterializedItems`/`enumeratorForPendingItems` with our own
  observer. Shell route: the app's `--audit-subtree <path|domain:item>` and
  `--snapshot-now <path|domain:item>` hooks, through the extension's own
  service (`PutBackReceiving` gained `auditSubtree` and `snapshotNow`).
  Swift test `testSubtreeListsItemsAsItemGet`.
- `gokopiafp/cmd/fpaudit`: the eight-leg join (expected, store, audit,
  enum, fp, fs, disk, kopia) by path, per field agree / known-limit /
  MISMATCH, plus fpstate's four-way report and the pending list. Unit tests
  for the joins (`fpaudit_test.go`: agreeing fixture, every MISMATCH kind,
  limits, package descendants, the non-syncing xattr control, the shipped
  table, bplist tags, kopia ls parsing).
- `tools/fp120-scenario.sh` (`run` / `collect` / `all`; default mount the
  guest's KopiaTest, anything else needs `--go-ahead`) and
  `tools/fp120-expected.tsv`.

### Expected final state (written 2026-11-09, before any run)

The same table as `tools/fp120-expected.tsv` (the machine-read copy).
Paths are relative to `T=<mount>/fp120-<date>`. "-" = not compared with
the table (the legs are still compared with each other). Every present row
also expects uploaded = yes, pending = no, no upload/download error.
`owner` is the owner's rwx digit (FileProvider carries only that, Q5).

| path | type | size | owner | mtime | btime | gid | xattrs | tag | symlink | materialized | known limit |
|---|---|---|---|---|---|---|---|---|---|---|---|
| `.` | d | - | 7 | - | - | - | none | none | - | - | |
| `empty.txt` | f | 0 | 6 | - | - | - | none | none | - | yes | |
| `small.txt` | f | 12 | 6 | - | - | - | none | none | - | yes | |
| `big.bin` | f | 20971520 | 6 | - | - | - | none | none | - | yes | |
| `dir` | d | - | 7 | - | - | - | none | none | - | - | |
| `nest`, `nest/a`, `nest/a/b` | d | - | 7 | - | - | - | none | none | - | - | |
| `nest/a/b/leaf.txt` | f | 5 | 6 | - | - | - | none | none | - | yes | |
| `link` | l | - | - | - | - | - | - | - | `small.txt` | - | |
| `Gap151.nib` | pkg | - | - | - | - | - | - | - | - | yes | |
| `tagged.txt` | f | 7 | 6 | - | - | - | none | Red | - | yes | |
| `xattr.txt` | f | 6 | 6 | - | - | - | `com.apple.metadata:kMDItemWhereFroms` | none | - | yes | |
| `exec.sh` (`chmod 755`) | f | 21 | 7 | - | - | - | none | none | - | yes | |
| `mtime.txt` (`touch -m`) | f | 6 | 6 | 2020-01-02T03:04:05Z | - | - | none | none | - | yes | mtime: 143 |
| `btime.txt` (`SetFile -d`) | f | 6 | 6 | - | 2020-01-02T03:04:05Z | - | none | none | - | yes | btime: Q5 (113) |
| `renamed.txt` | f | 8 | 6 | - | - | - | none | none | - | yes | |
| `renamed-old.txt` | absent | | | | | | | | | | |
| `src` | d | - | 7 | - | - | - | none | none | - | - | |
| `src/moved.txt` | absent | | | | | | | | | | |
| `dir/moved.txt` | f | 6 | 6 | - | - | - | none | none | - | yes | |
| `swapA.txt` | f | 3 | 6 | - | - | - | none | none | - | yes | |
| `swapB.txt` | f | 2 | 6 | - | - | - | none | none | - | yes | |
| `swap.tmp` | absent | | | | | | | | | | |
| `doomed.txt` | absent | | | | | | | | | | |
| `doomeddir` and everything under it | absent | | | | | | | | | | |
| `overwrite.txt` | f | 15 | 6 | - | - | - | none | none | - | yes | |
| `append.txt` | f | 8 | 6 | - | - | - | none | none | - | yes | |
| `uploading.bin` (edited during Snapshot Now) | f | 20971525 | 6 | - | - | - | none | none | - | yes | |
| `evict.txt` (evicted, then read) | f | 9 | 6 | - | - | - | none | none | - | yes | |
| `evicted.txt` (evicted) | f | 8 | 6 | - | - | - | none | none | - | no | |
| `hl-src.txt` | f | 10 | 6 | - | - | - | none | none | - | yes | |
| `hl-link.txt` (`ln` to the clean `hl-src.txt`) | f | 10 | 6 | - | - | - | none | none | - | yes | exists: Q5 hard link (116) |
| `chgrp.txt` | f | 6 | 6 | - | - | other group | none | none | - | yes | gid: Q5 chgrp (117) |
| `noxattr.txt` (`org.example.fp120`) | f | 8 | 6 | - | - | - | `org.example.fp120` | none | - | yes | xattrs: Q5 non-syncing (112) |

Not in the table, by design: a package's descendants (fileproviderd knows
the package as one item, 074), and directory versions (fpstate's info-only
`dir-version`, a built-in known limit in fpaudit).

### Findings

_(confirmed: test + commit; refuted: evidence; decision: proposal awaiting the user)_

### New bugs

_(non-trivial bugs outside this stream; the coordinator assigns numbers)_
