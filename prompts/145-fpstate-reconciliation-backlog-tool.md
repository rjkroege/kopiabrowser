---
id: 145
title: "Build fpstate: measure a domain's reconciliation backlog and four-way consistency from a fileproviderd database clone; switch backlogserver to it"
status: open
priority: high
type: tooling
created: 2026-11-09
updated: 2026-11-09
tags: [fileproviderd, reconciliation, monitoring, tooling, backlogserver]
related: [080, 081, 122, 143, 144]
---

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
