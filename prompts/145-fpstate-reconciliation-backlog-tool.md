---
id: 145
title: "Build fpstate: measure a domain's reconciliation backlog and four-way consistency from a fileproviderd database clone; switch backlogserver to it"
status: done
priority: high
type: tooling
created: 2026-11-09
updated: 2026-11-09
tags: [fileproviderd, reconciliation, monitoring, tooling, backlogserver]
related: [080, 081, 122, 143, 144]
---

## Results (2026-11-09)

Built on branch `145-fpstate`. Everything in "Work" is done; see
"Verified" for what ran where.

**What exists:**
- `gokopiafp/fpdb`: `Locate` / `LocateIn` (xattr, exactly one match, else
  `ErrNotConnected` or an error naming the candidates), `Clone` (`cp -c`
  of `db-wal` then `db` into a temp dir, `quick_check`, 5 tries; `Close`
  deletes it), `Open` (an existing copy, e.g. a capture), `Query`
  (`/usr/bin/sqlite3 -readonly -json`), `CheckRevision` (refuses anything
  but 202608311200 unless forced), `Backlog` (the W7.1 headline),
  `LoadTables` (FP/FS/reconciliation identities and the root census),
  `Mounted` / `Resolve` (domains by the xattr on their CloudStorage
  folders). Fixtures in `fpdb/testdata` (README there): `e14a-2`, `e14e`,
  `e11-b` from the 080 captures, and `backlog.db` (e1-c edited to put one
  row in every bucket).
- `gokopiafp/fswalk`: the walk, moved out of `cmd/fswalk` so `fpstate`
  shares it; `Walk` refuses to run before `DatalessOff`. `cmd/fswalk`'s
  output is unchanged.
- `gokopiafp/cmd/fpstate <domain-id|display-name>`: headline, four-way
  report, census; `-headline`, `-json`, `-capture <080 capture dir>`,
  `-no-walk`, `-no-store`, `-force`. Exit 4 when a check (not an info
  one) or the census finds a difference.
- `session.ItemFromRecord`: exported so `fpstate` compares
  `FP_snapshot` with exactly what the extension would report.
- backlogserver: every sample clones each mounted domain's database
  (located by xattr) and charts the buckets summed; `-domain` picks one;
  an explicit `-reconciliation-db` is cloned too and keeps the ⚠ banner.
  The newest-WAL discovery is gone.
- `tools/vm/fpstate-probe.sh install` also copies `fpstate`.
- Docs: `skills-reconciliation-monitoring.md` (new first section),
  `runbook.md` (backlogserver section rewritten, `fpstate` after kvdump),
  `restart.md` (`is_pending` notes marked superseded).

**Decisions not spelled out in W7:**
- Bucket precedence, so they can't overlap: at rest, then parked, then
  local → extension (requires `fs_id`), then extension → disk, else
  "unclassified". An FP-only row that isn't parked (a new remote item
  under an enumerated directory) counts as extension → disk. Within
  local → extension: deleting, then waiting on parent, then scheduled,
  else "other" (`is_pending` 12 lands there).
- Directories' versions are an info check (`dir-version`), not a
  failure: after every commit (and after an external poll) `FP_snapshot`
  keeps the root's and changed directories' old object ID, size and
  mtime. Seen in every 080 capture after E6 and live on the guest. The
  files' versions are compared strictly.
- The structural version is compared field by field (`name|size|mtime|
  mode|xattrsDigest`, the digest recomputed as in Item.swift), mtime
  within 1.1 ms: fileproviderd stores it with 3 decimals.
- Mode: owner bits only (112). Xattrs on disk aren't read; the xattrs
  that sync are covered by the structural digest (store vs FP).
- `.DS_Store` is left out of the walk comparison and the census: on the
  host's moviez, at rest, it was the only file without an `FS_snapshot`
  row (fileproviderd doesn't reconcile it).

**Verified:**
- Unit tests: `fpdb` (locate with fake xattrs, WAL-only clone, garbage
  refused, revision, every bucket, the three captures), `fpstate`
  (E14(a) from the capture, E11 parked, owner mode, dataless, headline
  only, skipped checks, structural parsing, the digest), backlogserver
  (domains by xattr in a fake `$HOME`, a stranger's database ignored, no
  `-shm` written next to the source, explicit path, errors).
- Every 080 capture replays with `-capture`; census matches in all of
  them; e6-a's `notCommitted` 1 = store dirty 1.
- Guest (44c072e4, Debug, KopiaTest): each sample cloned the database once
  and ran both `fpstate -headline -json` and a raw histogram; a separate
  classifier written from the W7 text agreed with `fpstate` in every
  sample (E6 129, E10 91, E13 199, E14(d) 47; 0 mismatches).
  - E6: local → extension (scheduled 1, other 1) under 1 s, 1 uncommitted
    for ~30 s, then extension → disk 2 after our commit.
  - E10: deleting 32 for ~3 s, never "retrying" (delete holds are
    retry 0); afterwards 32 FP-side tombstones.
  - E13: peaks other (`is_pending` 12) 6,809, scheduled 3,782, waiting on
    parent 2,500; then 10,000 uncommitted; then extension → disk 9,763,
    drained in ~15 s. Full report on 10,033 rows: 0.6 s, census exact
    (10,001 materialized).
  - E14(d) (`fetchError` on README): `cat` ETIMEDOUT; retrying 1,
    `fp i1 job 26, retry 2, NSFileProviderErrorDomain -1004 (per item)`.
  - E14(a) (`staleVersion` README, external change, `--poll-now`):
    headline 0, `content-version` 1 (`fault-stale`), `disk-size` 1
    (`README.txt: disk 67, store 99`), exit 4.
  - `faults.json` removed, fixture rebuilt.
- Host, read-only (clones in the scratchpad, nothing signalled): bins
  357, debugexercise 10, moviez 45 rows, all at rest, 0 in every bucket,
  no throttles, no tombstones (as 080 W8). Four-way and census clean on
  all three (after the `.DS_Store` rule). Live database directories had
  no new files after the runs. backlogserver on the host found the three
  domains by xattr and charted zeros. Not done: a host run during a real
  backlog (the issue's "ideally"; run `fpstate` the next time one occurs).
- Full runbook §10 gate on 44c072e4: `make test`, `vm-test-swift
  ARGS=--fixture` (172 + 91, 0 failures), `vm-ui-smoke`,
  `vm-package-roundtrip`, `vm-e2e`, `vm-fixture`: all pass.

## Restart notes (2026-11-09)

Superseded by "Results" above; kept for the record.

**State:** not started. 080 is merged to main (the decoding, the guest
probe scripts, `fswalk`, and the Debug-only fault injection in the
extension). Nothing of `fpdb`/`fpstate` exists yet.

**Read first, in order:**
1. 080's "Results" section: W1 (locating), "Decoded" (what every
   `is_pending`, scheduling, condition, job and throttle value means),
   W7 (the design this issue builds), W8 (host numbers to compare with).
2. `tools/vm/fpstate-probe.sh`: the clone loop (wal first, then db,
   `quick_check`, 5 retries) and `ROWS_SQL` (the join of
   `reconciliation_table` with both snapshots). Port these, don't
   re-derive them.
3. `gokopiafp/cmd/backlogserver/reconcile.go`: `discoverReconciliationDB`
   (~line 151, newest-WAL guess, to be replaced), `queryReconciliation`
   (~line 217, opens the live file with `sqlite3 -readonly`: that writes
   `-shm` into fileproviderd's directory; switch to a clone), and the
   "is_pending buckets" chart in `dashboard.html` (~line 164).
4. `gokopiafp/cmd/kvdump/main.go` (bbolt read-only with `Timeout`, line
   36) and `gokopiafp/cmd/fswalk/main.go` (cgo; the dataless policy and
   `-summary`).

**What's known:**
- Domain → database: xattr `com.apple.file-provider-domain-id` on
  `~/Library/Application Support/FileProvider/<uuid>/` equals the mount's
  own xattr (`org.liqui.kopiabrowser.provider/<DomainConfig.id>`).
  Exactly one match on the guest and for all 3 host domains.
- On the host the `db` file is 4 KB and all data sits in `db-wal`: a
  clone without the WAL is empty.
- The store path is
  `~/Library/Group Containers/L3UL39T9CD.org.liqui.kopiabrowser/domains/<DomainConfig.id>/store/store.bbolt`;
  read it via `cp -c` (122).
- Join regular files to the walk by `FS_snapshot.vfs_fileid` (their
  `FS_snapshot.id` is negative and stable); directories by id.
- Only owner mode bits and SYNC-preserved xattrs sync (112): compare only
  those, or E8's `chmod`/`user.*` differences show up as false alarms.
- Local captures from every 080 experiment are in `build/fpstate/<label>`
  (gitignored, 105 MB). `e1-c` (528 KB, small, at rest) and `e13-b`
  (83 MB, 10k-file backlog mid-drain) are the useful fixture sources;
  `e14a-2` holds the stale-version case, `e14d` a retrying throttle row,
  `e14e` the anchor-expiry signature. Copy a trimmed `db`+`db-wal` into
  `gokopiafp/fpdb/testdata` rather than committing the big ones.
- The guest build carries `Faults` (Debug only): write
  `<App Group>/faults.json` to reproduce E14 (format in the doc comment
  above `enum Faults` in `app/KopiaExtension/Extension.swift`). Remove it
  and `make vm-fixture` after.

**Rules:** guest for anything that writes or signals (runbook §10); host
runs are read-only on clones in the scratchpad. No `find`/`ls` on a mount.
Never `--add-test-domain` on the host. Full §10 gate before merging.

**First steps:**
1. Branch `145-fpstate` from main.
2. `gokopiafp/fpdb`: `Locate`, `Clone`, `Query` (sqlite3 CLI, `-json`
   output), revision check; tests on the testdata clone.
3. `cmd/fpstate`: the W7.1 headline first (it's what backlogserver
   needs), then the census, then the four-way report.
4. backlogserver on `fpdb`; chart the buckets.
5. Guest verification, host read-only run, docs, gate.

## Why

080 decoded fileproviderd's database on macOS 27.2 and designed the tool
(080 "Results", section W7), but nothing usable exists yet. Today the
backlog can only be measured by hand: `tools/vm/fpstate-probe.sh` and
`fpstate-sample.sh` (guest only), or ad-hoc SQL on a clone on the host.
`backlogserver` still charts raw `is_pending` values (which 080 showed are
misleading), opens fileproviderd's live database file instead of a clone,
and picks the database by "newest WAL", which picked a stale instance on
26.6.2.

## Read first

- `prompts/080-measure-fileproviderd-backlog-size-proposal.md`: "Results"
  (W1 locating, W3 walk, "Decoded", W7 design, W8 host) and the database
  reference after it. Results wins where they differ.
- `prompts/080-fileproviderd-schema-notes.md` (triggers, partial indexes).
- `tools/vm/fpstate-probe.sh` (the clone recipe and `ROWS_SQL`),
  `gokopiafp/cmd/fswalk`, `gokopiafp/cmd/kvdump`.

## Work

1. **`fpdb` package** (`gokopiafp/fpdb`): `Locate(domainID)` finds the
   instance directory by the xattr `com.apple.file-provider-domain-id` =
   `org.liqui.kopiabrowser.provider/<DomainConfig.id>` (exactly one match,
   else an error naming the candidates). `Clone(dir)` does `cp -c` of
   `db-wal` then `db` into a temp dir, `PRAGMA quick_check`, retries up to
   5 times. Never open fileproviderd's own files (a WAL reader writes
   `-shm`). Queries through `/usr/bin/sqlite3 -readonly` on the clone.
   Refuse unless `history.db_revision` is 202608311200 (`-force` warns).
2. **`gokopiafp/cmd/fpstate <domain-id|display-name>`**, read-only, per
   080 W7:
   - backlog headline in the non-overlapping buckets (local → extension
     with its three sub-buckets, ours not yet committed, extension → disk,
     retrying, and shown-not-counted), with `-json`;
   - the four-way consistency report (store / `FP_snapshot` +
     `reconciliation_table` / `FS_snapshot` by `vfs_fileid` / the fswalk),
     comparing only properties that sync; counts plus up to 10 example
     paths each. This is the only detector for a stale content version
     (080 E14(a));
   - the materialization census from the root `FS_snapshot` row, checked
     against `fswalk -summary`;
   - the anchor-expiry signature (`FP_item_jobs` type 5, condition bit 21;
     see 144) and the FP tombstone count (080 hole 11).
   The store is read via a `cp -c` clone (122), bbolt opened with a
   Timeout. The walk uses the materialization-off I/O policy and never
   runs `find`/`ls` on the mount.
3. **backlogserver**: use `fpdb.Locate` + `Clone`, and chart the W7
   buckets instead of `is_pending`.
4. **Docs**: update `prompts/skills-reconciliation-monitoring.md` and
   `prompts/restart.md`'s `is_pending` notes to point at `fpstate`.

## Verify

- Unit tests on a committed fixture database (from a guest capture).
- Guest (runbook §10): rerun 080 E6/E10/E13 (write, delete, 10k files)
  and E14(a)/(d) with `faults.json`; `fpstate` buckets match the
  `fpstate-sample.sh` readings and the stale version shows in the
  four-way report. Remove `faults.json`, `make vm-fixture` after.
- Host: read-only run against the live domains (nothing written, nothing
  signalled), compared with 080 W8. Ideally once more while a real
  backlog is present, to check the buckets explain it.
- The full runbook §10 list before merging.

## Not here

- The Spotlight indexer lead from 080: 081.
- 143, 144.
