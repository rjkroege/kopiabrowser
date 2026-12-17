---
id: 080
title: "Proposal: a reliable way to measure fileproviderd's reconciliation backlog size — found a 2.86M-item Spotlight indexer blocking fileproviderctl dump along the way"
status: done
priority: high
type: research
created: 2026-09-04
updated: 2026-11-09
tags: [fileproviderd, reconciliation, monitoring, fileproviderctl, tooling]
related: [081, 120, 121, 122, 058, 124, 143, 144, 145]
---

## Status (2026-11-09): done, merged to main

W1–W9 carried out (see "Results"). The decision this proposal had to make:
measure from a clone of fileproviderd's own database, not `fileproviderctl
dump`; the tool is built in 145. Gate on a0d41cc3 deployed to the guest:
`tools/e2e.sh --vm` (Go; Swift 172 (1 skipped) + 91; ACCEPT, WRITE-ACCEPT
PASS), vm-ui-smoke PASS, vm-package-roundtrip PASS, vm-fixture, vm-health
healthy. actionaudit not run: no write, snapshot or rebase path changed
(the Swift change is Debug-only fault injection). Follow-ups: the table at
the end.

## Goal

Propose (not yet implement) a way to measure the size of `fileproviderd`'s
own reconciliation backlog for a domain that's reliable **precisely when
it's needed most** — while the daemon is under heavy load — instead of the
current sole method (`fileproviderctl dump`), which this session found
degrades exactly then: intermittent multi-minute timeouts, and at least one
observed case of genuinely garbled/binary output on an otherwise-successful
run.

--

My idea:

- One tool.
- in golang
- invocable from the command line (i.e. runs without a sandbox)
- queries against the fileproviderd database for our domain
- needs to juxtapose this against the bbolt database so will need to access the bbolt database. so blocked on 122
- walks the mounted (sub)domain trees and counts the not-sparse files (without materializing anything)

To make this tool work, must learn what fileproviderd's tables mean.

So: on the vm:

- first resolve how to identify which tables correspond to KopiaProvider
- perform a series of experiments to see what happens in the fileproviderd tables
- create a file / directory / change attributes of a file in the mounted store
- signal the fileproviderd that new files have come into being (drive kopia to write to the repo)
- identify the inodes of dataless files in the fake repo and determine that state of these
- might need to *deliberately* force reconcillation by returning invalid state to expand our knowledge
of the table data.

In particular: there are 4 kinds of state:

1. the filesystem itself
2. the fileproviderd databases
3. the store.bbolt
4. the kopia store

updates flow across these 4 kinds of state.
ultimately (1) and (4) and truth and 2,3 are bookkeeping.
but the bookkeeping needs to be valid.

## Plan (2026-11-09): work items from the additions above

This is a proposal: nothing below is built yet. The order matters; W1–W3
come before any experiment, and the tool (W7) comes after the experiments
have told us what the tables mean. Every experiment runs on the guest
(runbook §10) against the KopiaTest fixture; the host is only ever read,
in W8.

Naming used below: **FS** = state (1), the APFS files under
`~/Library/CloudStorage/KopiaBrowser-<name>`; **FPD** = state (2),
fileproviderd's SQLite database; **store** = state (3), our
`store.bbolt`; **kopia** = state (4), the repository. The FPD tables are
specified in the next section.

**W1. Map a domain to its FPD database, deterministically.** Mostly done
by the 2026-11-09 capture (next section, "Locating the database"): every
`~/Library/Application Support/FileProvider/<instance-uuid>/` directory
carries the xattr `com.apple.file-provider-domain-id =
org.liqui.kopiabrowser.provider/<domain-id>`, the same value the
CloudStorage folder carries, and `<domain-id>` is our `DomainConfig.id`.
Left to do: check it on the host, where several domains and stale
instance directories exist (backlogserver picked a stale `3E339800-…` on
2026-09-14); find out what an instance directory looks like after its
domain is removed (is that what `Purgatory/` holds?); cross-check
`engine_state.db_uuid` against `fileproviderctl dump`'s `database: …
UUID=`. Result: a small Go function `fpdb.Locate(domainID) (path, error)`
specified here, used by W7 and by backlogserver instead of its newest-WAL
guess.

**W2. Read `store.bbolt` while the domain is live: clone it (decided
2026-11-09, 122).** Since 124 the sessions live in KopiaWriter, which
holds the bolt file lock for the domain's lifetime (for r/w, r/o and
pinned domains whenever the writer is reachable). A read-only open with
`Timeout` fails after the timeout, and one without it hangs. 122 measured
this: kvdump exits 1 with `timeout` after 3 s and the domain is
undisturbed.

**Sufficient: clone with `cp -c` (clonefile(2)) and open the clone.**
The four-state tool takes each store probe as `cp -c
…/domains/<id>/store/store.bbolt <scratch>/store-<ts>.bbolt` (or calls
`clonefile(2)` directly) onto the same APFS volume, then opens the clone
read-only with `bolt.Options.Timeout` set. clonefile is atomic ("expected
to be atomic", its man page). So the clone is the file at one instant: at
worst mid-commit, and then bbolt falls back to the previous commit
through the meta checksum. 406 clones taken under write load all passed
`tx.Check` (122). This replaces the earlier options. No writer RPC
(`Tx.WriteTo`) is needed, and quiescing the writer isn't either. Don't
use a plain `cp` (byte copy): it reads the meta pages first, so a copy
spanning two or more commits can pair the old meta with reused data pages
undetectably. Check that the scratch path is on the same volume as the
App Group container (`/tmp` is), or `cp -c` silently falls back to a byte
copy.

**W3. A non-materializing walk of the FS tree.** Your item "walk the
mounted (sub)domain trees and count the not-sparse files (without
materializing anything)". Known: `stat` reports `SF_DATALESS`
(0x40000000) in `st_flags` without fetching (checked on the guest:
`README.txt` 0x40000060, dirs 0x40000020); `ls -lO` shows `dataless`.
Unknown: `readdir` of a dataless *directory* asks fileproviderd to
enumerate it (that is why `find` on the mount is forbidden). Darwin has a
per-thread/process I/O policy, `setiopolicy_np(IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES,
IOPOL_SCOPE_THREAD, IOPOL_MATERIALIZE_DATALESS_FILES_OFF)` (sys/resource.h),
which should make such a `readdir` fail instead of enumerating. Verify on
the guest that (i) it fails rather than blocks, (ii) the domain's
`FS_snapshot` gets no new rows and the extension log shows no
`enumerateItems` for that directory, (iii) a dataless file's `stat` still
works. If it holds, the walk counts: files materialized / dataless,
directories materialized / dataless, bytes on disk. If it doesn't, the
walk is replaced by `FS_snapshot` (`metadata_is_dataless`,
`recursive_dataless_count`) and only spot-checked with `stat`.

**W4. An experiment harness: one snapshot of all four states.** A guest
script (proposed name `tools/vm/fpstate-probe.sh`) that, at one moment,
captures: FS (W3 walk plus inode, size, flags of each path), FPD (a copy
of `db`, `db-wal`, `db-shm` into a scratch dir, then queries on the copy
only), store (via W2), kopia (`vkopia.sh snapshot list` and `ls -l` of the
latest manifest). Each experiment is "probe, act, probe after N seconds
(several N), diff". The diff is a table keyed by our item ID, joining
`FP_snapshot.id` = store record ID, `reconciliation_table.fp_id`/`fs_id`,
`FS_snapshot.vfs_fileid` = `st_ino`, and the kopia path. Copying the
database avoids even a read lock on fileproviderd's live file (the `-shm`
of a WAL database is written by readers too).

**W5. Experiments on the guest.** Each one records the before/after diff
across the four states and adds what it shows to the reference section
below. Ordered from cheap to invasive:

| # | action | what it should decode |
|---|---|---|
| E1 | fresh domain (`attach.sh --reset`), no access | initial rows: root, trash, top level; `history`, `engine_state` |
| E2 | `stat` one top-level file | whether a stat alone changes anything |
| E3 | enumerate one directory (`ls docs`) | `FS_snapshot` rows for children; parent's `metadata_is_dataless`; negative `FS_snapshot.id` (see holes) |
| E4 | read a file (`cat`) | `fs/fp_content_status`, `metadata_is_dataless`, `fs_id` change, `speculative_fulfilled`, `background_downloader` |
| E5 | evict it again (`evictUbiquitousItem`, works per 113) | the reverse of E4; `decoration_content_policy` |
| E6 | create a file and a directory in the mount | `is_pending` 11/12 path, `fp_id IS NULL` window, `jobs`/`*_item_jobs` |
| E7 | modify contents (append) | `fs_updated_fields` bits; FP `content_version` change after our commit |
| E8 | attributes only: `chmod`, `touch -t`, `xattr -w` | the non-content `*_updated_fields` bits; `structural_version` |
| E9 | rename and move | `parent_id`, `filename`, `structural_version` |
| E10 | delete a file and a non-empty directory | `tombstone_table`, `*_deletion_status` bits, `is_pending=2` |
| E11 | external change (vm-e2e's accept: CLI snapshot + `--poll-now`) | FP side first: `content_version`, `enumeration_anchor`, `engine_state.fp_stream_sync_token` |
| E12 | sample every 1 s through one debounced commit (30 s quiet) | the upload window `decoration_is_uploading` never showed at 5-min sampling |
| E13 | a large tree (race124's mutator or a generated fixture, 10⁴–10⁵ items) | the 11→0/7 flow at scale; values 6, 9, 12 |
| E14 | deliberately wrong answers from the extension (below) | throttle/retry rows, stream reset, error columns |

E14 needs fault injection in a Debug build only, switched by a file in
the App Group so nothing changes in Release: (a) a changed file reported
with an unchanged `itemVersion`; (b) `itemNotFound` for an item we did
enumerate (058's and 121's retry cases); (c) an item whose parent was
never enumerated; (d) `fetchContents` failing with a retryable error;
(e) `syncAnchorExpired` from the working set's `enumerateChanges` (the
"anchor expiry forces full resync" hypothesis above); (f) a container
signal for a directory we never return. Expect `FS_throttle`/`FP_throttle`
rows with `retry_count`/`next_retry_date`/`last_error`, which would make
those tables the direct detector for "fileproviderd retries forever".
Only on the guest; restore with `make vm-fixture`.

**W6. Mine the schema for meaning before guessing.** The partial indexes
and the 72 triggers in `prompts/080-fileproviderd-schema-macos27.2.sql`
encode some of the enum semantics (see "Clues from the schema" below).
Read every trigger and partial index, write down what each implies, then
use E1–E14 to confirm or reject.

**W7. The tool (design only here; build it in its own issue).** Go,
`gokopiafp/cmd/fpstate` (name open), run from a terminal (unsandboxed),
read-only against all four states. Inputs: a domain ID or display name.
Outputs:

1. **Backlog headline**, with the definition W5 settles (today's best
   guess: `is_pending` 11 + 12 = not yet registered, 2 = deletion work,
   `tombstone_table` rows, plus non-empty `*_item_jobs`/`jobs`, plus
   `*_throttle` rows = retrying). Labelled with `history.db_revision` and
   the OS build; refuses (or warns loudly) on a database revision it
   wasn't verified against.
2. **Four-way consistency report**: items in store but not in
   `FP_snapshot` (never enumerated, or lost), the reverse (fileproviderd
   knows an item we dropped), `FP_snapshot.content_version` /
   `structural_version` ≠ what the store would report now (stale
   fileproviderd view), `FS_snapshot.metadata_is_dataless` ≠ the walk's
   `SF_DATALESS`, store records whose content isn't in the latest kopia
   manifest and isn't dirty. Each with counts and a few example paths.
3. **Materialization census** from W3: per subtree, files and bytes
   materialized vs dataless.

SQLite access: shell out to `/usr/bin/sqlite3 -readonly` on a copy
(backlogserver's pattern, no new dependency) or use a pure-Go driver
(`modernc.org/sqlite`, a large dependency). Recommendation: the CLI on a
copy for the first version. Share the locate/query code with backlogserver
(`gokopiafp/fpdb`). bbolt per W2. No `find`, no `ls` of the mount; every
FS access under a timeout.

**W8. Verify on the host, read-only.** Schema diff against the committed
27.2 capture, the W1 xattr mapping for every real domain, and the
headline query on the live domain. Nothing written, nothing signalled.

**W9. Fold the old proposal in.** The 2026-11-03 "Going-forward proposal"
below stays valid and maps onto this plan: its macOS 27 re-verification is
W8 (the schema half is done on the guest, see below), its DB-to-domain
fix is W1, its headline metric is W7.1, the skills doc update and the
Spotlight hand-off to 081 still apply unchanged. Persisting
backlogserver's samples stays optional.

## Results (2026-11-09): W1–W9 carried out

Follow-up work is tracked in 145 (build `fpstate`, switch backlogserver),
143 and 144 (bugs found here), and 081 (the Spotlight lead).

Every experiment ran on the guest (macOS 27.2, 26B123), against the
KopiaTest fixture, on the Debug build of `207dd158` plus this branch's
fault injection. The host was only read, in W8. Raw captures:
`build/fpstate/<label>/` (not committed). The labels are the experiment
numbers below.

### W1. Domain → database: by xattr, exactly one match

- Every instance directory `~/Library/Application Support/FileProvider/<uuid>/`
  carries `com.apple.file-provider-domain-id =
  org.liqui.kopiabrowser.provider/<DomainConfig.id>`. The CloudStorage
  folder carries the same value. Checked on the guest and on the host:
  host 3 domains (bins, debugexercise, moviez), 3 instance directories,
  one-to-one; guest 1 and 1.
- Removing a domain deletes its instance directory within 1 s, watched
  at 1 s resolution during `attach.sh --reset`. Re-adding it creates a
  new instance UUID. `Purgatory/` stayed empty throughout and is empty on
  the host. So stale instance directories don't accumulate on 27.2; the
  2026-09-14 stale pick was 26.6.2-era.
- **Spec for `fpdb.Locate(domainID) (dbPath string, err error)`:** glob
  `FileProvider/*/`, read each directory's xattr, keep those equal to
  `org.liqui.kopiabrowser.provider/<domainID>`. 0 matches: error "domain
  not connected"; more than 1: error listing them (never guess). Return
  `<dir>/database/db`. backlogserver uses it in place of its newest-WAL
  guess, and the ⚠ banner stays only for an explicit `-reconciliation-db`.
  Not built here (W7's issue).
- **Copying the database:** on the host each `db` file is 4 KB and all
  of the data is in `db-wal` (2–7.6 MB): fileproviderd rarely
  checkpoints. A copy without the WAL is empty. `fpstate-probe.sh`
  clones `db-wal`, then `db` (`cp -c`), runs `PRAGMA quick_check` on the
  clone and retries on failure. All 30+ captures passed first time.
- Not done: cross-checking `engine_state.db_uuid` against `fileproviderctl
  dump`. The xattr mapping made it unnecessary.

### W2. store.bbolt: done (122)

`cp -c` then `kvdump` on the clone, in every capture. No lock waits.

### W3. A non-materializing walk works

`setiopolicy_np(IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES,
IOPOL_SCOPE_PROCESS, IOPOL_MATERIALIZE_DATALESS_FILES_OFF)` makes:
- (i) `readdir` of a dataless directory **and** `read` of a dataless file
  fail at once with `EDEADLK` (errno 11, "resource deadlock avoided"),
  without blocking;
- (ii) nothing happen elsewhere: no `enumerator(for:)` / fetch in the
  extension log, no new `FS_snapshot` rows, and the item stays dataless;
- (iii) `lstat` still work and report `SF_DATALESS`.

Process scope, not thread scope: Go moves goroutines between threads.
Built as `gokopiafp/cmd/fswalk`. It never descends into a dataless
directory, and prints per item `path ino kind dataless size blocks flags`
plus a census line.

### W4. Harness

- `tools/vm/fpstate-probe.sh install|snap|diff|rows|sql`: one capture of
  all four states (FPD tables as `sqlite3 -line` dumps with bplist blobs
  decoded by `tools/vm/fpstate-bplist.py`, `fswalk`, `kvdump` of a store
  clone, `kopia snapshot list`, the extension log since the last
  capture).
- `tools/vm/fpstate-sample.sh [dur] [interval]`: clones the database
  every 0.15–1 s and prints only what changed: rows not at rest, job,
  throttle and tombstone rows. `AGG=1` prints histograms instead, for
  large trees.

### W5. Experiments

| # | action | result |
|---|---|---|
| E1 | fresh domain | 9 rows, all at rest (`is_pending 0`, `4/4`). In the first 0.5 s the extension answered `item(for: root)` with `-1000 notAuthenticated` (session not open yet): fileproviderd recorded `FP_item_jobs` type 27 on root plus an `FP_throttle` row (`retry_count 2`, `next_retry_date`, `domain_wide_error 1`, the archived NSError). Gone 20 s later; `engine_state.error_generation` 2→3 |
| E2 | `stat` | no change in any of the four states, no extension call |
| E3 | `ls docs` | `docs`: `metadata_is_dataless` 1→0, `fp_content_status` 0→2, `enumeration_anchor` set. 3 new rows: dirs keyed by inode, the file by a **negative** `FS_snapshot.id`. Root `recursive_dataless_count` 6→8, exact |
| E4 | `cat` a file | one `fetchPartialContents`. Inode **and** negative FS id unchanged; `vfs_generationid` 0→2, `fp_content_status` 0→2, `metadata_is_evictable` 0→4; `recursive_dataless_count` −1 and `recursive_evictable_count` +1 at the file, its parent and the root |
| E5 | `evictUbiquitousItem` | the exact reverse of E4, no extension call. `snapshot_version` +1 |
| E6 | create file + dir | at +0.5 s: file `is_pending 12` (`fs_content_status 1`, `fs_updated_fields` all bits, `FS_item_jobs` type 26), dir `is_pending 11` (`2/4`, `jobs` type 1 side 1), parent `is_pending 2` (`jobs` type 3 side 1); `fp_id` NULL on both. At +1 s: at rest. `FP_snapshot.decoration_is_uploaded = 0` for the file until our debounced commit 30 s later. Then `is_pending 6` (`4/2`, `jobs` type 3 side 0) plus `FP_item_jobs` type 27 on root for under 0.5 s |
| E7 | append | `modifyItem fields=129`, FS side under 0.3 s (not caught). `decoration_is_uploaded = 0` for the 30 s dirty window, then the same `is_pending 6` ingest as E6 |
| E8 | chmod / touch -t / xattr on 60 files | `chmod 600` and `xattr -w user.e8` never reached the extension: only owner bits sync, and `user.*` fails `xattr_preserve_for_intent(SYNC)` (112), so FS and store legitimately differ there. `touch -t` → `modifyItem fields=192`, and the old mtime came back on disk (see "Found along the way") |
| E9 | rename 30 files, move a dir | FS side: `is_pending 2`, `2/4`, `jobs` type 3 side 1. Then the FP echo `is_pending 6`. Under 0.3 s for 30 files |
| E10 | delete 30 files + a non-empty dir | `FS_item_jobs` type 5 (files) / 6 (dir), each with an `FS_throttle` row (`retry_count 0`, `domain_wide_error 2`): a short hold, not a failure. Then `is_pending 2`, `0/4` with condition 512, `fs_deletion_status` 131 (files) / 134 / 163 (dir and its child); `jobs` type 4 side 1. Rows removed; 32 tombstones `(NULL, fp_id, anchor, NULL)` |
| E11 | external snapshot + `--poll-now` | FP-side update `is_pending 6`, `4/2`; FP-side delete `is_pending 8`, `fp_deletion_status` 4 (dir) / 8 (file), `jobs` type 4 side 0. **New items under a still-dataless directory stay FP-only for good:** `fs_id` NULL, `is_pending 0`, `4/0`, FP condition 2, `fp_updated_fields` all bits. Parked, not work |
| E12 | 0.15–1 s sampling through every commit (E6–E13) | `decoration_is_uploading` was never 1: our upload is a kopia snapshot, not a FileProvider upload. **`decoration_is_uploaded = 0` is our upload backlog** (dirty items), exactly |
| E13 | 10,000 files in 20 dirs written in 1 s | FS side: `12` (`FS_item_jobs` 26) → `11`, either waiting on the parent (`0/4`, FS condition 2, up to 7,000) or scheduled (`2/4`, `jobs` type 1 side 1, up to 2,600 in flight); ~110 creates/s, 105 s total. `decoration_is_uploaded = 0` climbed to 10,001. The commit at +30 s quiet put all 10,021 rows at `is_pending 6` / `jobs` type 3 side 0, drained at ~700/s. Values 7 and 9 never appeared |
| E14 | fault injection (Debug only, `faults.json`) | below |

**E14, by fault:**

- **(d) `fetchContents` → `serverUnreachable`:** `cat` failed with
  ETIMEDOUT after two calls. `FP_throttle`: kind 0, item, job_type 26,
  state 1→2, `retry_count 2`, `next_retry_date` +5 s,
  `domain_wide_error 4`, the archived `-1004`. The row was still there
  minutes later. **Throttle rows with `retry_count > 0` are the direct
  "failing and retrying" detector.**
- **(e) `syncAnchorExpired` from the working set's `enumerateChanges`:**
  fileproviderd re-enumerates the working set and asks for changes again
  with no backoff: **21,178 calls in 89 s.** Meanwhile our commit's
  FP-side ingest was stuck; it went through right after the fault window
  ended. In the database this shows only as `FP_item_jobs` type 5 on root
  and trash with condition `2097152` (bit 21), reason `32768`, plus a
  flapping `FP_throttle` (root, job 27). Those two job rows stayed after
  the window. Our code never returns `syncAnchorExpired`. This fits the
  2026-09-04 "stream reset pending, FP anchor 179" reading.
- **(a) a stale content version:** `README.txt` materialized, then
  changed externally and polled. `FP_snapshot.structural_version` took
  the new size (86), but the pinned content version kept the old 67
  bytes on disk. No job, no throttle, nothing pending. **Invisible to
  every table; only the four-way comparison (W7.2) finds it.**
- **(b) `item(for:)` → `noSuchItem` for live items:** never triggered.
  fileproviderd calls `item(for:)` for root at startup and for items the
  working set reports deleted (to confirm), not for live items in normal
  use, even across an extension restart.
- **(c), (f):** not done. They need fake store state (an orphan parent, a
  signal for a nonexistent directory). Left for the W7 issue if they're
  still wanted.

The fault code is in `Extension.swift` (`enum Faults`, compiled to a no-op
outside `#if DEBUG`), with hooks in `item(for:)`, `fetchContents`,
`fetchPartialContents`, `Item.itemVersion` and the working set's
`enumerateChanges`. Remove `faults.json` and run `make vm-fixture` after.

### Decoded (27.2, db revision 202608311200)

- **`is_pending`** (a value fileproviderd's code writes; no trigger
  sets it):

  | value | meaning |
  |---|---|
  | 0 | at rest, or parked (FP-only rows under a dataless directory) |
  | 2 | FS change to send: rename, move, delete in progress, a parent whose children changed |
  | 4 | FS-side delete of a directory, before it is scheduled |
  | 6 | FP change to apply to disk: a new version after our commit or rebase |
  | 8 | FP deletion to apply |
  | 11 | new local item, `fp_id` NULL, waiting for its parent or scheduled |
  | 12 | new local file whose content is being imported, before 11 |

  7 and 9 (26.6.2) were not seen on 27.2. **Correction:** 2 is not
  "mostly deletion"; it is any FS-side change.
- **`fs/fp_scheduling_state`:** 4 idle; 2 scheduled (a `jobs` row
  exists); 0 blocked, with the reason in `*_scheduling_state_conditions`:
  2 = waiting for the parent, 512 = held by an `FS_throttle` row (delete
  hold); 1 is rare (26.6.2: 517 rows), probably running. **Correction:**
  the 26.6.2 buckets `(0,4)` = 854,817 and `(2,4)` = 819,219 were FS-side
  work (waiting on the parent, and scheduled), not quiescence.
- **`jobs.side`:** 1 = send an FS change to the extension; 0 = apply an FP
  change to disk. `type`: 1 create, 3 modify, 4 delete.
  `scheduling_state`: 0 queued, 1 running, 2 finishing.
- **`FS_item_jobs.type`:** 26 import a new file, 8 new directory,
  5 delete a file, 6 delete a directory. **`FP_item_jobs.type`:** 27 fetch
  an item (root after a signal), 5 working-set enumeration, 6/7 FP-side
  deletes, 36 and 3605 seen once each.
- **Throttle rows:** `domain_wide_error` 1 = domain-wide error
  (`-1000` at startup), 2 = delete hold (`retry_count 0`, normal),
  4 = per-item error.
- **`fp_content_status`:** 0 = dataless file / unenumerated dir,
  2 = materialized file / enumerated dir. `fs_content_status`: 2 normally,
  1 while a new local file is imported, NULL on FP-only rows.
- **`*_deletion_status`:** FS 131 (file), 134 / 163 (directory and child),
  in step with W6's bits (1 = deleting, 2 = recursive root, 32 = child).
  FP side 4 (dir) / 8 (file).
- **`*_updated_fields`:** all bits for a new item (FS 125344325582319,
  FP 551955055460335). Single-property bits weren't caught: every change
  finished within one 0.15–0.3 s sample.
- **`FS_snapshot.id`:** inode for directories and symlinks, a negative
  counter for regular files. It never changes on materialization, so join
  files by `vfs_fileid`, not `id`.
- **Recursive counts are exact:** guest E3–E5 at every level, and on the
  host the root's `recursive_dataless_count` equals a direct count of
  dataless rows in all 3 domains (347, 7, 30).
  `recursive_evictable_count` tracks materialized files.
  `metadata_is_evictable` is 4, not 1, for a materialized file.
- **Tombstones:** FS-side ones (`last_change` set, no anchor) are
  collected within seconds. FP-side ones (anchor set) stay: 32 after E10,
  65 after E11–E13, still there at the end. They're notices for the
  materialized-set enumerator, which nothing calls on our domain. Not
  backlog, and they grow until the domain is removed (0 on the host's 3
  domains).
- Our item IDs are assigned anew on each attach, so experiments must join
  within one capture.

### W6. Schema notes

Committed as `prompts/080-fileproviderd-schema-notes.md`: all 72
triggers, the 9 partial indexes and the indexes that show a query shape,
each implication tagged, and questions mapped to E1–E14. The ones that
shaped the decoding above:
- Most backlog columns (`is_pending`, scheduling, jobs, throttles) are
  written by code, not triggers.
- `reconciliation_pending_set`, a covering index, defines "pending" by
  scheduling state, updated fields and deletion status, not by
  `is_pending`.
- Tombstones are created by triggers for every unbind or delete.
- The recursive counts are trigger-maintained.

Also: public `NSFileProviderManager.enumeratorForPendingItems()` may give
the extension the same "pending set" through a supported API. Not tried.

### W7. The tool (design; built in 145)

`gokopiafp/cmd/fpstate <domain-id|display-name>`, read-only, unsandboxed.
Inputs per run:
- one database clone (`fpdb.Locate`, clone wal+db, `quick_check`);
- one `store.bbolt` clone;
- one `fswalk` (`-summary` by default);
- optionally `kopia snapshot list` for the source.

SQLite through `/usr/bin/sqlite3 -readonly` on the clone. Refuse unless
`history.db_revision` is 202608311200; `-force` overrides with a warning.

1. **Backlog headline.** A row is "at rest" when `is_pending = 0`,
   scheduling `4/4`, conditions `0/0`, deletion `0/0`, updated fields
   `0/0` and both IDs are present. The headline counts the rest, in
   buckets that don't overlap:
   - **local → extension:** `fp_id IS NULL OR fs_scheduling_state != 4 OR
     fs_deletion_status != 0 OR is_pending IN (2,4,11,12)`. Sub-buckets:
     waiting on the parent (`fs_scheduling_state = 0 AND
     fs_scheduling_state_conditions & 2`), scheduled
     (`fs_scheduling_state IN (1,2)`), deleting (`fs_deletion_status != 0`).
   - **ours, not yet committed:** `FP_snapshot WHERE NOT
     decoration_is_uploaded AND id != 'NSFileProviderTrashContainerItemIdentifier'`;
     cross-check against the store's dirty count.
   - **extension → disk:** `fs_id IS NOT NULL AND (fp_scheduling_state != 4
     OR fp_deletion_status != 0 OR is_pending IN (6,8))`.
   - **retrying:** `FS_throttle`/`FP_throttle` rows with `retry_count > 0`,
     listed with item, job type, error and next retry; plus the
     anchor-expiry signature (`FP_item_jobs` type 5 with condition bit 21).
   - **shown, not counted:** parked FP-only rows (`fs_id IS NULL AND
     fp_scheduling_state = 0 AND fp_scheduling_state_conditions & 2`),
     tombstones, `jobs` rows (already inside the buckets above).
2. **Four-way consistency report.** For each store record, joined by item
   ID to `FP_snapshot`/`reconciliation_table`, and through
   `FS_snapshot.vfs_fileid` to the walk:
   - store has it, `FP_snapshot` doesn't (never enumerated, or lost);
   - `FP_snapshot` has it, the store doesn't;
   - `FP_snapshot.content_version` ≠ what we would report now (the
     store's `contentVersion` if set, else `base.obj`), and the same for
     `structural_version`;
   - a materialized file whose on-disk size ≠ the store's size (the E14(a)
     case);
   - `FS_snapshot.metadata_is_dataless` ≠ the walk's `SF_DATALESS`.

   Compare only properties that sync: the owner's mode bits, and xattrs
   passing `xattr_preserve_for_intent(SYNC)`. Counts plus up to 10 example
   paths each.
3. **Materialization census.** From the root `FS_snapshot` row
   (`recursive_dataless_count`, `recursive_evictable_count +
   recursive_non_evictable_count`), checked against the `fswalk` census.
   Unenumerated directories are counted as one item each, with no
   contents.

backlogserver keeps its chart but plots these buckets instead of raw
`is_pending` values.

### W8. Host, read-only

The host runs 27.2 (26B123) with database revision 202608311200, the same
as the guest. Its `.schema` is identical to the committed capture. W1's
mapping held for all 3 domains. Headline: all three at rest, 0 in every
bucket (bins 357 rows, debugexercise 10, moviez 45), no tombstones, no
throttle rows. Nothing was written or signalled: clones in the scratchpad
only.

### W9. The 2026-11-03 proposal, mapped

- macOS 27 re-verification: done (W8).
- DB → domain: W1 (spec; backlogserver change goes with W7).
- Headline metric: W7.1.
- Still to do from that list:
  - update `prompts/skills-reconciliation-monitoring.md` once `fpstate`
    exists;
  - persisting backlogserver samples (optional);
  - the Spotlight lead stays with 081.

### Found along the way (file separately)

1. **`touch -t` on a mount is reverted** (filed as 143). `modifyItem` gets
   `fields=192` (creation and modification date) without contents, and
   applies `modTime` only together with new contents
   (`Extension.swift`, `args.modTime` inside the `.contents` branch). It
   returns the old date and fileproviderd writes it back to disk.
2. **An anchor-expired working set is a tight loop** (filed as 144) (E14(e), 240
   calls/s). We never return `syncAnchorExpired` today. Keep it that way,
   or add our own backoff if we ever do.

## fileproviderd database reference (as known on 2026-11-09)

Sources: the 2026-09-04 host captures (macOS 26.6.2, domain "a", 2.86M
items), and a 2026-11-09 capture on the guest (macOS 27.2 build 26B123,
KopiaTest, 9 items; full `.schema` committed as
`prompts/080-fileproviderd-schema-macos27.2.sql`). The table set is the
same on both (12 tables); column-level diffing against 26.6.2 isn't
possible because that capture was lost. Private and undocumented: every
statement here is pinned to `history.db_revision` 202608311200
(`fileproviderctl dump`: `database: version=v13.6.r202608311200`).

Confidence tags: **[seen]** observed directly in our data, **[inferred]**
consistent with what we saw but not proven, **[unknown]**.

### Locating the database

- `~/Library/Application Support/FileProvider/<instance-uuid>/database/db`,
  WAL mode (`db-wal`, `db-shm`). Siblings in the instance directory:
  `diagnostics/`, `state/`, `tmp/`, `wharf/{tombstone,wharf}/`,
  `Indexer.plist` (`com.apple.fileproviderd.spotlight-indexer-current-version
  = 7`). [seen]
- The instance directory's xattr `com.apple.file-provider-domain-id` is
  `org.liqui.kopiabrowser.provider/<domain-id>`; the CloudStorage folder
  has the same xattr. The instance UUID (`72C0BA20-…`) is not the domain ID
  (`31EA8229-…`) and not the Spotlight domain ID. [seen, guest only]
- `~/Library/Application Support/FileProvider/org.liqui.kopiabrowser.provider/Domains.plist`:
  per domain ID, `DisplayName`, `Enabled`, `Connected`, `Hidden`,
  `Replicated`, `SpotlightDomain` (= dump's `spDomainID`), `Supports*`
  flags, `UserInfo` (bplist). `Path` is `FPFS_SHOULD_NOT_BE_USED`. It does
  not name the instance directory. `Provider.plist`: the provider's
  archived configuration (bundle URLs, pipeline depths, `_readonly`, …).
  [seen]
- `Purgatory/` next to them: empty on the guest. [unknown: probably
  instance directories of removed domains]

### Identities and how the tables join

- `FP_snapshot.id` (BLOB, text) is **our** `NSFileProviderItemIdentifier`:
  `i<n>` from the store, or `NSFileProviderRootContainerItemIdentifier` /
  `NSFileProviderTrashContainerItemIdentifier`. [seen] So it joins directly
  to store records.
- `FS_snapshot.vfs_fileid` is the file's inode (`stat -f %i`), for files
  and directories alike. [seen]
- `FS_snapshot.id`: for directories and the symlink it equals the inode;
  for the two dataless regular files it was a small negative number
  (`-42557`, `-42558`); root is `0`, `.Trash` is `INT64_MIN`. [seen] Why
  files get negative IDs (a not-yet-imported placeholder ID that becomes
  the inode on materialization?) is [unknown]; E3/E4 decide.
- `reconciliation_table` has one row per item, joining `fs_id` →
  `FS_snapshot.id` and `fp_id` → `FP_snapshot.id`. Either side can be NULL
  (on 26.6.2 all `is_pending=11` rows had `fp_id IS NULL`). [seen]
- `tombstone_table` (`fs_id`, `fp_id`) uses the same two ID spaces.
  [inferred]
- Timestamps (`history.timestamp`, `last_change`, `last_content_change`,
  `scheduling_timestamp`, `*_date` in the throttle tables) are nanoseconds
  since the Unix epoch: `history.timestamp` 1794221574608356096 =
  2026-11-09 10:52:54.608 UTC, the dump's `database history` line. [seen
  for `history` and `last_change`; inferred for the rest]

### `engine_state` (one row per database)

| column | meaning |
|---|---|
| `rowid` | PK |
| `db_uuid` | ASCII of the database UUID = dump's `database: … UUID=` [seen] |
| `db_bugfix_revision` | 202608311200 = the `r…` in the dump's DB version [seen] |
| `fs_stream_uuid`, `fs_stream_event_id` | ASCII of the FSEvents stream UUID and its event ID = dump's `FSEvent: UUID=… StreamID=…` [seen] |
| `fp_stream_sync_token` | bplist `{anchor: …}`: the last sync anchor the extension returned for the working set = dump's `FP anchor` [inferred: 0 on a fresh domain, as ours is] |
| `domain_version` | = dump's `domain version` (0) [seen] |
| `feature_flags` | 5 while dump says `features: evict_packages\|mark_directories_as_locked` [inferred: two flag bits] |
| `scheduling_state` | 0 while dump says `scheduling state: running` [inferred] |
| `error_generation` | = dump's `error generation` (3) [seen]; meaning [unknown] |

### `history` (one row per database creation or migration)

`timestamp` (ns), `os_version` (`26B123`), `db_version` (851974 =
13<<16 \| 6, i.e. v13.6), `db_revision` (202608311200), `fs_version`
(`4838.41.1`, APFS?), `fp_version` (`1.0 (<extension UUID>)`, matches
Provider.plist `_extensionUUID`), `reason` (`domainCreation`). [seen;
`fs_version` meaning inferred]

### `FS_snapshot` (state (1) as fileproviderd last saw it; 41 columns)

- Identity and tree: `id` PK, `parent_id` (0 = root), `filename`,
  `vfs_fileid` (inode), `vfs_generationid` (0 everywhere) [seen];
  `snapshot_version` (2 for root and trash, 0 for others) [unknown].
- Metadata mirrored from the file: `metadata_kind` (0 file, 1 directory,
  2 symlink [seen]), `metadata_is_dataless` (= `SF_DATALESS` [seen]),
  `metadata_is_package`, `metadata_size`, `metadata_posix_permissions`,
  `metadata_creation_date`, `metadata_content_modification_date`,
  `metadata_last_used_date`, `metadata_tag_data`,
  `metadata_favorite_rank`, `metadata_is_hidden`,
  `metadata_extension_hidden`, `metadata_child_item_count`,
  `metadata_extended_attributes`, `metadata_is_locked`,
  `metadata_physical_size`, `metadata_quarantine_blob`,
  `metadata_os_type`, `metadata_link_count` [inferred from names; values
  not checked].
- Eviction and pinning: `metadata_is_evictable`, `metadata_is_pinned`,
  `metadata_is_in_pinned_folder`, `decoration_content_policy`,
  `decoration_inherited_content_policy` (0 everywhere on the guest)
  [unknown values].
- Sync roots and ignore roots: `metadata_is_syncroot`,
  `metadata_closest_syncroot`, `metadata_is_ignoreroot`,
  `metadata_is_detached_root`, `metadata_before_bounce_filename`,
  `metadata_collaboration_identifier` [unknown].
- Aggregates: `recursive_dataless_count` (root: 6 = its six dataless
  children; a dataless item: 1, so it counts itself [seen]),
  `recursive_evictable_count`, `recursive_non_evictable_count`,
  `recursive_dataless_with_clone_count` [unknown]. If these are kept
  current, the root's `recursive_dataless_count` alone answers "how much
  of the domain is not materialized" — to verify in E3/E4.
- `captured_content` BLOB [unknown].

### `FP_snapshot` (state as the extension last reported it; 65 columns)

- Identity: `id` PK and `parent_id` (our identifiers), `filename` (the
  root's is `source`, the name our root item reports) [seen].
- Versions: `content_version` = our `itemVersion.contentVersion` (the
  kopia object ID, `k…` for directories), `structural_version` = our
  `metadataVersion` `name|size|mtime|mode|xattrsDigest`
  (app/KopiaExtension/Item.swift:88) [seen]. Comparing these with what the
  store would report now is the core of W7.2.
- `snapshot_version` [unknown]; the `metadata_*` columns as in
  `FS_snapshot`, but from our item [inferred].
- `decoration_capabilities`: `0x2000006F` for every item, files and
  directories. That is reading, writing, reparenting, renaming, deleting
  (0x2F, what Item.swift returns), **plus** bit 6 (evicting, deprecated
  since macOS 13) and bit 29 (not public). [seen] So the column is not our
  value verbatim; who adds bits 6 and 29 is [unknown].
- Upload state: `decoration_is_uploading` (never seen 1),
  `decoration_is_uploaded` (1 for our items, 0 for trash),
  `decoration_uploading_error`, `decoration_downloading_error` [seen
  values; the uploading window is E12].
- Everything else (`decoration_is_shared*`, `*_owner_name`,
  `*_editor_name`, `decoration_sharing_permissions`,
  `decoration_is_container*`, `decoration_*_container_*`,
  `decoration_display_name`, `decoration_has_unresolved_conflicts`,
  `decoration_conflicting_versions`, `decoration_item_decoration`,
  `decoration_user_info`, `decoration_inherited_user_info`,
  `decoration_is_excluded_from_sync`, `*_namespace_policy`,
  `decoration_content_policy`, `recursive_disallow_*_count`,
  `metadata_*syncroot`, `metadata_is_ignoreroot`,
  `metadata_is_detached_root`, `metadata_collaboration_identifier`,
  `metadata_os_type`, `captured_content`): item properties we don't set
  (sharing, decorations, content policy). [inferred from names; not
  relevant to the backlog unless E14 shows otherwise]

### `reconciliation_table` (the reconciliation state per item; 50 columns)

Row = one item, both sides. Columns come in `fs_*` / `fp_*` pairs.

| column(s) | known |
|---|---|
| `fs_id`, `fp_id` | the two identities (above) [seen] |
| `kind` | = `metadata_kind` (0 file, 1 dir, 2 symlink) [seen] |
| `is_pending` | 26.6.2 decoding: 11 = not yet on the FP side (`fp_id IS NULL`, only shrinks), 12 = transient, folds back into 11, 0 and 7 = settled states fed from 11, 2 = mostly deletion work, 6 and 9 = rare [inferred, from flows]. Guest at rest: 0 for all 9 rows [seen]. Bit meanings [unknown] |
| `fs_scheduling_state`, `fp_scheduling_state` | 4/4 for every row at rest on the guest; 26.6.2 also had 0, 1, 2 [seen]; meanings [unknown]; 4 looks like "idle" |
| `fs/fp_scheduling_state_conditions`, `scheduling_priority`, `scheduling_timestamp` | scheduler inputs [inferred] |
| `fs_content_status`, `fp_content_status` | guest at rest: fs 2 everywhere; fp 0 for dataless files and directories, 2 for root, trash and the symlink [seen]. The eager-download index selects `fp_content_status IN (0, 1, 4)`, the progress index `IN (3, 1, 2)` [seen in schema]. Best guess: 0 = not downloaded, 2 = present; 1, 3, 4 transfer states [inferred] |
| `fs_materialization_status`, `fp_materialization_status` | NULL at rest [seen]; [unknown] |
| `fs_deletion_status`, `fp_deletion_status` | bit field: 26.6.2 values 3, 10, 35 on directories being deleted; index `recursive_deletion_root` is `fs_deletion_status & 34 = 2` (bit 1 set, bit 5 clear = root of a recursive delete) [seen in schema]; other bits [unknown] |
| `fs_updated_fields`, `fp_updated_fields` | bit fields of changed properties; 0 at rest [seen]; bit 3 (`& 8`) selects the "global progress" indexes, so probably content [inferred]; 26.6.2 `fp_updated_fields=65544` (bits 3, 16) on `is_pending=7` rows [seen]. Not the public `NSFileProviderItemFields` numbering [inferred] |
| `fs/fp_structural_*`, `fs_vfs_fileid`, `fs_vfs_generationid`, `fs_content_size`, `fp_content_version`, `fp_structural_version` | copies of the snapshot identities and versions used to detect changes [inferred] |
| `fs/fp_disk_import_status`, `fs/fp_was_dataless_before_disk_import` | disk import (dump: `disk import: no`) [inferred] |
| `fs/fp_captured_content_*` (`file_id`, `test_content`, `location`, `length`, `flags`, `gen_count`) | content captured for upload or versioning [unknown] |
| `speculative_fulfilled` | bit field, not a BOOL: 4 on files, root, trash, symlink; 0 on directories [seen]. The Spotlight index `reconciliation_content_indexable_non_user_evicted` requires `kind = 0 AND & 4 = 0 AND & 2 = 0`, and the dump prints `spec:isNotIndexable` for root, so bit 2 (4) ≈ not indexable [inferred] |
| `donation_status` | 1 on our items, 0 on root and trash; indexed `WHERE donation_status = 1` [seen]. Spotlight donation [inferred]; whether 1 means pending or done is [unknown] |
| `enumeration_anchor`, `last_change`, `last_content_change` | change-tracking cursors maintained by triggers; `enumeration_anchor` set only on root (2), trash (3) and the symlink (1) at rest [seen]; meaning of the values [unknown] |
| `colliding_id`, `item_is_flocked`, `conflicting_versions_in_genstore`, `fs_domain_version` | [unknown] |

### `tombstone_table`

`fs_id`, `fp_id`, `enumeration_anchor`, `last_change`: deleted items whose
deletion hasn't fully propagated; a trigger drops the row once both
`enumeration_anchor` and `last_change` are NULL [seen in schema]. 3,994
rows on 26.6.2 during a large reorganisation, 0 on the guest at rest.
What fills and empties it is E10.

### Work queues: `jobs`, `FS_item_jobs`, `FP_item_jobs`

- `jobs`: `id` PK, `type`, `side` (0/1 = FS/FP? the progress index uses
  `side == 0`), `scheduling_priority`, `scheduling_timestamp`,
  `scheduling_state`, `scheduling_state_conditions`,
  `scheduling_state_continuation`, `reason`, `source_item_id`,
  `source_snapshot_version`, `target_item_id`, `target_filename`,
  `bouncing_context`, `captured_content`, `diffs`, `domain_version`.
- `FS_item_jobs` (`item_id` INT = FS id) and `FP_item_jobs` (`item_id`
  BLOB = our id): `id` PK, `type`, `scheduling_priority`,
  `scheduling_timestamp`, `scheduling_state`, `scheduling_state_conditions`,
  `scheduling_state_continuation`, `reason`, `pending_scheduling_priority`,
  `pending_scheduling_timestamp`, `pending_reason`.
- All empty at rest on the guest [seen]. Whether non-empty means "work
  outstanding" (a backlog term) is the main question for E6–E13; `type`,
  `reason`, `side` and `scheduling_state` values are [unknown].

### Retry tracking: `FS_throttle`, `FP_throttle`

`kind`, `item_id` (INT / BLOB as above), `job_type`, `state`, `priority`,
`retry_count`, `next_retry_date`, `last_error_date`, `last_error` (BLOB),
`domain_wide_error`, `domain_wide_error_category`. Empty at rest [seen].
By the names, this is where an operation fileproviderd keeps retrying
(058's sentinel `update-item`, 121's unknown-item deletes) would show,
with its error. [inferred; E14 confirms]

### `background_downloader`

`id`, `extent_location`, `extent_length` (composite PK: extents of an
item), `scheduling_timestamp`, `state`, `reason`; an index selects
`reason & 64` as the "speculative set" [seen in schema]. Background and
speculative downloads by extent [inferred]. Empty on the guest.

### Clues from the schema still to mine (W6)

- 72 triggers (hierarchical user info, tombstone GC, enumeration-anchor
  maintenance, recursive counts). Each names the columns it keeps in step
  and often the values it tests.
- Partial-index predicates already used above: `fp_updated_fields & 8 AND
  fp_content_status IN (3, 1, 2)`; `fp_content_status IN (0, 1, 4) AND
  fs_disk_import_status IS NULL AND fs_id IS NOT NULL` (eager download);
  `fs_deletion_status & 34 = 2`; `speculative_fulfilled & 4 = 0 AND & 2 =
  0`; `donation_status = 1`; `decoration_is_uploaded == 0 AND
  decoration_uploading_error IS NOT NULL`; `background_downloader.reason &
  64`; `jobs.side == 0`.

### Holes, in the order they block the tool

Updated 2026-11-09 after W1–W9 (see "Results" above; that section
supersedes this reference where they differ, e.g. `is_pending` 2,
`jobs.side`, negative `FS_snapshot.id`).

1. ~~What "backlog" is in table terms~~. Resolved: the W7.1 buckets.
2. ~~Whether the `recursive_*` counts are exact~~. Yes (E3–E5, W8).
3. ~~Negative `FS_snapshot.id`~~. Regular files get a negative counter
   that survives materialization; join by `vfs_fileid`.
4. `is_pending` 7 and 9, and scheduling state 1, not seen on 27.2.
   Decoded otherwise.
5. `*_updated_fields` single-property bits: open (changes finish inside a
   0.15 s sample). The headline doesn't need them.
6. Capability bits 6 and 29 in `decoration_capabilities`: open, no effect
   seen.
7. `donation_status`, `speculative_fulfilled` and 081: open (W6 says
   neither is backlog).
8. ~~`Purgatory/` and stale instance directories~~. Instance
   directories go with their domain; `Purgatory/` is empty on both
   machines.
9. ~~26.6.2 vs 27.2~~. Moot: host and guest are both 27.2, with the same
   schema.
10. ~~`store.bbolt` access while live~~. `cp -c`, see W2.
11. New: FP-side tombstones (with an anchor) are never collected on our
    domains. Harmless so far; watch the count in `fpstate`.

## Summary of existing text (2026-11-03)

- **Problem**: `fileproviderctl dump` (the only backlog measure when filed)
  hangs/times out exactly under heavy load (15+ consecutive 90s timeouts
  on 2026-09-03/04, domain "a") and twice returned garbled output, so its
  readings needed hand corroboration (PID, `ReportCrash`) every time.
- **Option 1 (`dump -l`)**: tried, negative — `-l` only trims the
  per-item listing; dump stalls earlier, inside an `FPSpotlightIndexer`
  section (2.71M pending / 2.86M total) that prints before the
  reconciliation summary.
- **`SupportsSearch`/`supportsStringSearchRequest`** is a red herring
  (Finder search UI only); the open Spotlight question is whether 049's
  `.metadata_never_index` (applied to `.git` trees only) covers the big
  imports (a large source tree, Chromium, VTK, WPT). Never checked here; carried
  by 081 (backlog).
- **Option 3 (direct SQLite read)**: tried, **works** —
  `sqlite3 -readonly "file:$DB?mode=ro"` against
  `~/Library/Application Support/FileProvider/<instance-uuid>/database/db`
  (WAL) returns in seconds while dump hangs, no observed interference.
  Verified on macOS 26.6.2 (25G83) only; private schema, version-pinned.
- **Triangulation**: `COUNT(*) FROM reconciliation_table` = Spotlight
  `total-indexable-count` = dump's `reconciliation (2858389 entries)` —
  three independent sources agree. So the raw row count is "every item
  fileproviderd knows", **not** the backlog.
- **`is_pending` decoded behaviourally** (no public decoder; SDK headers
  checked): `11` = pre-registration (`fp_id IS NULL`, only shrinks);
  `0`/`7` = resolved states fed from 11 (conservation holds across 55
  five-minute ticks); `2` = mostly deletion tracking; `6`/`9` = noise;
  later (`prompts/restart.md`) `12` = transient staging that folds back
  into 11. `is_pending` does not track uploads (`decoration_is_uploading`
  always 0 — wrong sampling granularity anyway). The largest
  scheduling bucket `(4,4)` is dataless/quiescent placeholders.
- **Side threads noted, not pursued**: `stream reset: yes` pending
  ~42 min with tiny `FP anchor: 179` (leading hypothesis: anchor expiry
  forces full resync); links to 077/079/082.
- **Options 2 (WAL-size rate proxy) and 4 (self-degrading Monitor loop
  over dump)** were proposed only.

**Prior work since filing (not yet reflected above):**

- `prompts/restart.md` — the interim workflow: a Claude-driven cron loop
  running the `GROUP BY is_pending` query every ~6 min and republishing a
  hand-maintained `reconciliation_backlog.html` Artifact; also the
  screen-lock flat-line explanation and the `12` finding.
- `gokopiafp/cmd/backlogserver` (commits `2dbd2e86`, `983220ae`,
  `136460c7`, `bb888ddb`, `d47aa31f`, `ca58ace9`, `7aee73fc`,
  `6e387af3`) — standalone Go dashboard that replaced that loop. It polls
  `reconciliation_table` `is_pending` counts via `sqlite3 -readonly`
  (`reconcile.go`), log-scale chart, paired with extension request rate,
  fileproviderd + extension CPU% via libproc (`cpustats.go`), cold-start
  annotations, `/api/reconciliation` JSON. In-memory only. Documented in
  `prompts/runbook.md` §5 ("Live dashboard"). This is option 3 built.
- **Known limit of backlogserver**: DB auto-discovery (newest `-wal`
  mtime under `FileProvider/*/database/db`) cannot prove the DB belongs
  to our domain — on 2026-09-14 it picked a stale DB (`3E339800-…`,
  `is_pending=62`) while the real domain held millions pending. It shows
  a ⚠ banner; pass `-reconciliation-db <path>` explicitly.
- Related closures that used this data: 006 and 087 (fileproviderd's own
  pacing dominates; our lock wait is noise, via 090's attribution
  logging), 086 (moot, Apple-side), 082 (moot), 079 (done), 077
  (superseded). 049 done; 081 (Spotlight) still backlog.
- Not built: WAL-rate proxy (option 2; the WAL is only used for
  discovery freshness), dump fallback loop (option 4), decoding of
  `is_pending` 6/9 or `fs/fp_scheduling_state` values.
- Environment drift: host is now macOS 27 (guest VM now 27.2 too, 2026-11-09); the
  schema and `is_pending` meanings were only ever verified on 26.6.2.

## Going-forward proposal (2026-11-03)

The measurement problem this issue set out to solve is solved in
practice: the direct SQLite read (option 3) works under load and is
already packaged as `backlogserver`. What is left is small and mostly
about trusting its numbers.

**Do:**

- **Re-verify on macOS 27 first.** Run the read-only `.schema` capture
  and the `GROUP BY is_pending` query against the live domain's DB; diff
  the schema against the 26.6.2 capture (the scratchpad copy is gone, so
  commit a trimmed `reconciliation_table`/`tombstone_table` schema
  snippet into this issue or `runbook.md` this time). If columns or
  values moved, update `reconcile.go` and the semantics notes.
- **Fix DB-to-domain identification in backlogserver** — the one real
  correctness gap. Find a deterministic mapping from our domain to its
  `FileProvider/<instance-uuid>/` directory (candidates: a per-domain
  `fileproviderctl dump <domain-uuid>` line naming the DB/instance path;
  a row in `engine_state`; a match between a known item filename in our
  `store.bbolt` and `FS_snapshot.filename`). Replace the
  newest-WAL guess with it, and keep the ⚠ banner only as a fallback.
- **Define the headline "backlog" number** and show it in
  backlogserver: count of `is_pending=11` (+ `12`) as "not yet
  registered", `is_pending=2` as "deletion work", and `tombstone_table`
  rows. Label it "as decoded on macOS N" and keep the raw buckets
  visible. Do not show `COUNT(*)` as the backlog.
- **Optional, cheap:** persist backlogserver's reconciliation samples to
  a small append-only file (e.g. JSONL in the App Group logs dir) so a
  restart or multi-day watch keeps history. Today it starts empty.
- **Update `prompts/skills-reconciliation-monitoring.md`**: make the
  SQLite query / backlogserver the primary method and demote
  `fileproviderctl dump` to a cross-check for `stream reset` and
  itemNotFound expired-vs-🛑 (which the DB does not give us directly).
- **Hand option 0 (Spotlight indexer) to 081** and say so here; it is a
  performance question, not a measurement one, since the SQL path does
  not depend on dump getting past `FPSpotlightIndexer`.

**Drop:**

- Option 2 (WAL-size rate proxy): superseded — a direct row count is
  available and cheap, and backlogserver already charts the trend plus
  fileproviderd CPU as a "how hard is it working" signal.
- Option 4 (self-degrading Monitor loop around dump): superseded by
  backlogserver; the PID/crash corroboration it wanted is covered by
  backlogserver's cold-start annotations and CPU sampling.
- Further `is_pending` decoding (6/9, scheduling-state enums): low value;
  revisit only if a macOS 27 schema change forces it.
- The `stream reset` / `FP anchor` side thread: out of scope; file
  separately only if it recurs.

**Closing this issue** then means: macOS 27 re-verification recorded,
domain identification made deterministic (or explicitly left as a
documented limit), headline metric defined, skills doc updated, and the
Spotlight lead formally handed to 081.

## Context

Cross-reference: `prompts/skills-reconciliation-monitoring.md` (the
existing "Getting a dump" workarounds — background+kill wrapper, WAL-size
liveness proxy — all built around `fileproviderctl dump` as the only
source, with no alternative when dump itself won't respond).

**What this session actually hit, concretely** (2026-09-03/04, domain "a"):
during the heaviest stretches, `fileproviderctl dump` went from reliably
returning within 90s to failing **15 consecutive times over ~1h35m**, and
separately produced a `reconciliation=501`-with-garbled-binary-output
reading on two distinct occasions — once genuinely coinciding with a
process crash, once with no crash at all (same process, unchanged PID,
confirmed via `ReportCrash`) — i.e. the tool's own output cannot currently
be trusted at face value without independent corroboration (process
identity, crash logs) every single time. That corroboration workflow is
exactly what this session did by hand, repeatedly, for hours — worth
turning into something more direct.

**Update, same session: option 1 tried, negative result — but it surfaced
the real answer.** `-l/--limit-dump-size` does **not** help:
side-by-side under the same live load, an unlimited `dump <domain>` and a
`dump <domain> -l` both timed out at the same 90s kill window, returning
almost the same small number of lines (68 vs. 71) — neither got anywhere
near the `reconciliation (N entries)` line. `-l` evidently caps the
*per-item listing* further down in the output, not whatever the dump does
before it even gets there, so it doesn't touch the actual bottleneck.

**What both attempts were stuck on, though, is the real finding**: both
killed runs stopped mid-way through an **`FPSpotlightIndexer`** section —

```
description: <FPSpotlightIndexer:com.apple.FileProvider/org.liqui.kopiabrowser.provider/FD30348C-... [1 ops]>
operation: ( "<FPSpotlightIndexOneBatchOperation: 0x90ed74540, B25C4E44  executing>" )
needs-indexing: yes
pending-indexable-count: 2709882
total-indexable-count: 2858389
```

— an **active Spotlight indexing operation carrying 2.7 million pending
items** (out of 2.86M total), on almost exactly the same scale as the
`reconciliation` counts this whole session was tracking. This section
prints *before* the reconciliation summary in `dump`'s own output order, so
whenever it's slow/locked, the reconciliation numbers are unreachable
regardless of `-l`.

**Correction, same session**: initially framed this as "contradicts
`Domains.plist`'s `SupportsSearch: false`" — that was reasoning from the
wrong property. Checked against the actual SDK header
(`NSFileProviderDomain.h`, `FileProvider.framework`): the real, documented
property is `supportsStringSearchRequest` (*"Whether the system should use
this domain's `NSFileProviderSearching` implementation to support search
experiences. Defaults to NO."*) — that governs whether **Finder's
interactive search UI** queries our extension directly (a feature we don't
implement, so it correctly reports `NO`). It has nothing to do with
Spotlight's own **background indexer** walking domain content into its
system-wide index — that's the separate mechanism
[[049-snapshots-spotlight-mitigation-cheap-tactics]] already targets, via
the `.metadata_never_index` extended attribute (and `metadata_never_index`
files). So there's no contradiction to explain — the real, still-open
question is simply whether `.metadata_never_index` is actually being
applied broadly enough to cover whatever tree produced this 2.86M-item
queue, given 049's own status is `done` (closed as a "lower-road
alternative," not a full fix) yet an indexer at this scale is still
running live. That's the thing worth investigating, not a `SupportsSearch`
flag that was never going to affect this.

**Update, 2026-09-04: option 3 (direct SQLite read) tried — works cleanly.**
Environment this was verified against: macOS 26.6.2 (BuildVersion 25G83,
Darwin 25.6.0, arm64), `sqlite3` CLI 3.51.0. Per the risk notes under item 3
below, treat everything here as **version-pinned to this exact build**, not
a stable interface.

Opened read-only against the live, actively-written (WAL mode) database with
no observed interference with `fileproviderd`:

```
sqlite3 -readonly "file:$DB?mode=ro" ".schema"
```

against
`~/Library/Application Support/FileProvider/<instance-uuid>/database/db`.
12 tables total: `FP_item_jobs`, `FP_snapshot`, `FP_throttle`,
`FS_item_jobs`, `FS_snapshot`, `FS_throttle`, `background_downloader`,
`engine_state`, `history`, `jobs`, `reconciliation_table`,
`tombstone_table`.

The two directly relevant to backlog measurement:

- **`reconciliation_table`** — one row per item under reconciliation, with
  parallel `fs_*`/`fp_*` (on-disk side / provider side) columns:
  `fs_scheduling_state`/`fp_scheduling_state` (TINYINT, each with a
  dedicated index, plus a compound
  `reconciliation_state_scheduling_ordering` index on
  `(fs_scheduling_state, fp_scheduling_state, scheduling_priority DESC,
  scheduling_timestamp)`), `is_pending` (own `reconciliation_is_pending`
  index — the most direct "still outstanding" flag), `fs_deletion_status`/
  `fp_deletion_status`, `fs_content_status`/`fp_content_status`,
  `fs_materialization_status`. Triggers maintain an `enumeration_anchor`
  used for FileProvider's own change-enumeration cursors — confirms this
  table is the live source of truth `enumerateChanges` ultimately derives
  from.
- **`tombstone_table`** — small, focused: deleted items awaiting
  propagation (`fs_id`/`fp_id`, `enumeration_anchor`, `last_change`),
  garbage-collected via trigger once both anchor and last_change go NULL.
  A pending-deletion-specific backlog count.

Full 1,192-line `.schema` output saved to
`/private/tmp/claude-501/-Users-rjkroege-tools-kopiabrowser/a981af43-4233-41a5-8295-9cd8b191ddb2/scratchpad/fpd-schema.txt`
(scratchpad — not repo-tracked; re-capture if needed in a future session).

**Proof-of-concept queries, same session, same live domain "a" (all
read-only, `sqlite3 -readonly "file:$DB?mode=ro"`, each completed in well
under a 30-45s safety window — no hang, no interference)**:

```sql
SELECT is_pending, COUNT(*) FROM reconciliation_table GROUP BY is_pending;
```
```
is_pending  count
0           1049120
2           4955
6           8
7           134931
9           12
11          1669363
```
Total across all rows: **2,858,389** — an exact match to the
`total-indexable-count: 2858389` the `FPSpotlightIndexer` reported in the
Context above. Strong confirmation that the Spotlight indexer's queue is
walking (in effect) every row of this table, not tracking something
separate — ties this measurement path and the 081 Spotlight investigation
together more tightly than assumed when 081 was filed.

```sql
SELECT fs_scheduling_state, fp_scheduling_state, COUNT(*) AS n
FROM reconciliation_table GROUP BY fs_scheduling_state, fp_scheduling_state
ORDER BY n DESC;
```
```
fs_state  fp_state  n
4         4         1183825
0         4         854817
2         4         819219
0         1         279
2         1         238
4         2         8
1         4         3
```

```sql
-- content_status (fs, fp), materialization_status (fs), deletion_status (fs, fp)
```
```
content_status:          fs=2,fp=0 → 2373312   fs=2,fp=2 → 345550   fs=2,fp=1 → 139527
materialization_status:  (blank)   → 2858271    fs=0      → 118
deletion_status:         fs=0,fp=0 → 2854411    fs=35,fp=0 → 3850   fs=3,fp=0 → 70   fs=10,fp=0 → 58
```

`tombstone_table` row count: **3,994**.

Column-value meanings (what `2`, `4`, `35`, etc. mean semantically) are not
yet decoded — these are raw enum/bitmask values from an undocumented
private schema (per the version-pinning caveat above). The
`fs_scheduling_state=4, fp_scheduling_state=4` bucket (1,183,825 rows, the
single largest) is the natural next thing to characterize — e.g. sample a
few `fs_id`/`fp_id` rows from it and cross-reference against `FS_snapshot`/
`FP_snapshot` to see what real items look like in that state, before
treating any of these numbers as a settled "backlog size" metric. Not done
yet.

**Also notable**: this query set was run in the same ~5-minute monitor
window where `fileproviderctl dump` hung/timed out again (the same
established flaky pattern) — direct, same-session, live proof that the
SQLite path sidesteps dump's own reliability problem rather than just a
theoretical possibility.

**Fifth data point, 2026-09-04 10:23 — `fileproviderctl dump` finally
succeeded, and independently confirms the SQL numbers.** After roughly
20+ consecutive timeouts over the preceding ~90 minutes (the ongoing
monitor's own log), one run got past `FPSpotlightIndexer` and reached the
real reconciliation section:

```
+ FP anchor: <page:<nil> anchor:179>
+ domain version: 0
+ scheduling state: running
+ stream reset: yes
  - scheduler: <l:com.apple.fileproviderd.stream-reset ⏳  registration:<from:2026-09-04 09:41:04 +0000 count:2> watchers=org.liqui.kopiabrowser.provider/C{4}5>
+ reconciliation (2858389 entries):
```

`2858389` is an **exact match** to both this issue's own `is_pending`
`GROUP BY` total (Context above) and the `FPSpotlightIndexer` total from
Task 0 — three independent measurements (SQL row count, Spotlight
indexer's own accounting, and `fileproviderctl dump`'s own reconciliation
count) now agree on the same number. Strong triangulated confirmation
that this figure is the real, stable "total items under reconciliation"
for this domain, not a garbled reading or a coincidence.

**New, not-yet-investigated thread this surfaced**: `stream reset: yes`,
with a scheduler entry showing a pending (⏳, not yet resolved)
`com.apple.fileproviderd.stream-reset` registration, `from:2026-09-04
09:41:04 +0000 count:2` — i.e. registered roughly 42 minutes before this
reading, requested twice, still outstanding. `fileproviderd` itself did
**not** restart across this window (same PID, 59209, continuously up
since ~05:40 this session per repeated liveness checks; no crash logged)
— so this isn't a process-level reset. Whether it's an FSEvents-stream
continuity reset (there's a `+ FSEvent: UUID=... StreamID=928721963` line
immediately above it in the same dump) or something else, and whether a
pending-for-40+-minutes stream reset is itself a symptom worth chasing
(possibly tying into [[079-survey-bulk-materialization-performance-levers]]'s
performance concerns, or [[077-actionaudit-massive-unexplained-diff-after-crash-and-storm]]'s
still-open "why so many unexplained actionaudit entries" question) is not
yet investigated — flagging here rather than following it now, since it's
outside this issue's own scope (measuring the backlog, which this data
point already helped confirm).

**Plausible explanation surfaced 2026-09-04** (external research, a
user-supplied transcript: "Investigating Slow Apple Fileproviderd
Performance," `~/Downloads/Investigating Slow Apple Fileproviderd
Performance.md`): the working-set/enumeration design is documented as
forcing a full resync from scratch whenever a sync anchor expires. Our
own `+ FP anchor: <page:<nil> anchor:179>` reading (same dump, same
timestamp) is a suspiciously small anchor value given millions of items
processed — consistent with an anchor having recently reset/expired
rather than having advanced monotonically across the whole session. This
would explain the pending `stream-reset` scheduler entry as an ordinary
(if not fully understood) consequence of anchor expiry, not evidence of
data loss or a bug — but this is inference from an external report, not
directly confirmed against our own logs; still worth treating as the
leading hypothesis rather than an open mystery.

**Enum/status values checked against the public SDK — no match.** Searched
every header in `FileProvider.framework`'s public SDK
(`NSFileProviderDomain.h`, `NSFileProviderItem.h`,
`NSFileProviderEnumerating.h`, `NSFileProviderReplicatedExtension.h`,
`NSFileProviderManager.h`, `NSFileProviderTesting.h`, etc.) for anything
scheduling/deletion/content-status/materialization-shaped. The only
matches are prose (doc comments) and one unrelated public enum,
`NSFileProviderMaterializationFlags` (`NSFileProviderReplicatedExtension.h:84`,
currently just one bit, `KnownSparseRanges = 1 << 0`) — nothing with
literal numeric values lining up with `reconciliation_table`'s
`fs_scheduling_state`/`fp_scheduling_state`/`*_content_status`/
`*_deletion_status`/`*_materialization_status`/`is_pending` columns.
Confirms (doesn't just assume) these are private `fileproviderd`-internal
values with no public decoder ring — reinforces the version-pinning
caveat under item 3 below.

**Row-sample from the largest bucket — important correction to how to read
these numbers.** Sampled `reconciliation_table` rows in the largest
`(fs_scheduling_state, fp_scheduling_state)` bucket (`4, 4` →
1,183,825 rows) joined to `FS_snapshot` on `fs_id`:

```sql
SELECT fs.filename, fs.metadata_kind, fs.metadata_is_dataless, fs.metadata_size,
       r.is_pending, r.fs_content_status, r.fp_content_status
FROM reconciliation_table r
JOIN FS_snapshot fs ON fs.id = r.fs_id
WHERE r.fs_scheduling_state = 4 AND r.fp_scheduling_state = 4
LIMIT 15;
```

Every one of the 15 sampled rows has `metadata_is_dataless = 1` — these are
placeholder (not-yet-materialized) items, not files with active work
pending. **This means a raw `COUNT(*) FROM reconciliation_table` (or even
the `is_pending` grouping above) is not automatically "the backlog" in the
sense this issue cares about** — the table tracks every known item
regardless of materialization state, and its single largest bucket by far
looks like "known, dataless, quiescent," not "actively being fetched or
synced." Before treating any of these counts as a headline backlog number,
still-needed work: (a) confirm what `is_pending` actually gates (its
values didn't cleanly separate along the dataless/materialized line in
this sample — `is_pending` was 9 for some dataless rows and 0 for others),
and (b) find the column/combination that actually corresponds to "waiting
on real work" (fetch-in-progress, upload-in-progress, pending
delete-propagation) rather than "exists, not yet materialized." The
`is_pending` index name (`reconciliation_is_pending`) and its prominent
placement suggest it's meant to be exactly this signal, but the sample
above shows it isn't a clean dataless/materialized split, so its true
semantics are still unconfirmed, not just undocumented.

**Strong behavioral evidence toward decoding `is_pending`, 2026-09-04,
from ~6 hours of 5-minute trend sampling (55 consecutive intervals,
published as a live chart artifact this session).** Checked pairwise
across every interval, not just endpoints: **Δ(count where
`is_pending=0`) + Δ(count where `is_pending=7`) ≈ −Δ(count where
`is_pending=11`) at every single one of the 55 ticks**, typically
matching within ~0.2%. `is_pending` values 2, 6, and 9 stayed essentially
flat (noise-level ±20 the entire session) and don't participate in this
flow. This is a tight, real conservation relationship, not coincidence —
items are moving almost exclusively **out of `is_pending=11` and into
`is_pending=0` and `is_pending=7`** (in varying proportion tick to tick),
never the reverse (`11` never grew, `0` never shrank by more than
transient noise, across 6 hours).

**Interpretation** (behavioral inference from this flow, not a confirmed
semantic — still no public decoder, see above): `is_pending=11` looks
like the *initial/pending* state new or not-yet-processed items sit in;
`is_pending=0` and `is_pending=7` look like two different *resolved*
states items settle into once something completes. They're not the same
kind of "done," though — `0` is even (bit 0 clear) while `7`, like `11`,
is odd (bit 0 set), so `7` plausibly represents "resolved on one side
(`fs_`/`fp_`) but not fully on the other," rather than being fully
equivalent to `0`. This is the opposite direction from a naive "0 = needs
action, 11 = complete" reading — the data says `11` is the "before"
bucket that only ever shrinks, and `0`/`7` are "after" buckets fed by it.

**Follow-up, same session: is_pending does not track content-upload
state.** Checked whether any `is_pending` value correlates with an
active/pending content upload to the extension — it doesn't, cleanly
ruled out:

- Joined `reconciliation_table` to `FP_snapshot`'s
  `decoration_is_uploading`/`decoration_is_uploaded` columns across every
  `is_pending` value (0, 2, 6, 7, 9, 11). **`decoration_is_uploading` was
  `0` in every single sampled row, across every bucket** — never caught
  as active anywhere. `decoration_is_uploaded` was `1` in essentially
  every row that has an FP-side record at all (0, 2, 6, 7, 9) — content
  has already fully round-tripped for nearly the entire domain.
- `is_pending=11`'s real distinguishing feature, found by checking:
  **every one of its ~1.33M rows has `fp_id IS NULL`** — these are items
  known to our own store but with no FileProvider-side representation at
  all yet. It's a *pre-registration* state (not yet created as an OS-side
  item), not "awaiting upload" — refines the "11 = pending, 0/7 =
  resolved" framing above: 11 specifically means "not yet created on the
  FP side," and its split into `0` vs `7` downstream happens sometime
  *after* FP-side creation.
- `is_pending=7`'s distinguishing flag (`fp_updated_fields=65544`, bits 3
  and 16) is therefore some other kind of outstanding FP-side bookkeeping
  — not content transfer. A plausible next guess, given this session's
  other open thread, is Spotlight-indexing-pending, but a check against
  `speculative_fulfilled` (the column the schema's own
  `reconciliation_content_indexable_non_user_evicted` index is built on)
  came back inconclusive — `speculative_fulfilled=4` dominates `0`, `7`,
  and `11` alike, so it doesn't discriminate. Not resolved.

**Why the upload check came back empty everywhere**: a real content
transfer is almost certainly much faster than this issue's 5-minute
sampling interval, so a point-in-time SQL snapshot essentially never
lands mid-transfer — this technique is the wrong granularity for
"what's uploading right now." Answering that would need continuous
correlation against the extension's own stats log (which timestamps real
upload calls as they happen) rather than periodic SQL polling — the same
real-time-correlation approach [[082-benchmark-workingset-enumerate-changes-time-to-reply]]
already proposes for a related question.

**`is_pending=2` decoded, 2026-09-04 — a deletion-tracking bucket,
distinct from the 0/7/11 family above.** Profiled the same way: of its
5,039 rows, ~3,694 (73%) have a nonzero `fs_deletion_status` (35, 3, or
10) — and these account for nearly *all* deletion-flagged rows in the
**entire** table (the general breakdown found only 3,850/70/58 rows total
with those exact values across all 2.86M rows). Sampled rows with
`fs_deletion_status=3` directly: every one is a directory
(`metadata_kind=1`) named like a bare git repository (`tag.git`,
`sfsbook.git`, `runc`, `winmux.git`, `reverser.git`, ...) — consistent
with the tree-reorganization activity mentioned earlier this session
(moving/restructuring git repos triggers real directory deletions at
their old locations). The remaining ~27% (`fs_deletion_status=0`) is a
different, smaller population — content files and `.metadata_never_index`
markers (see [[049-snapshots-spotlight-mitigation-cheap-tactics]]), not
deletion-related — so `is_pending=2` isn't perfectly pure, but the
majority signal is clear and concrete: **`is_pending=2` tracks
deletion-in-progress bookkeeping**, unrelated to the creation/upload
lifecycle `0`/`7`/`11` track. This is now the third `is_pending` value
with a real, evidence-backed characterization (11 = pre-registration,
0/7 = post-registration resolved states, 2 = deletion tracking) — only
`6` and `9` (both tiny, single-digit-to-low-teens counts throughout)
remain uncharacterized.

## Task

Evaluate these, roughly in order of effort/risk. Item 1 is done (negative);
its finding promotes a new item 0 above the rest.

0. **New, highest priority given what #1 found: investigate the
   `FPSpotlightIndexer` directly.** `SupportsSearch`/`supportsStringSearchRequest`
   is a red herring (see the Context correction above — it governs
   interactive Finder search, not background indexing, and was never going
   to affect this). The real question: is
   [[049-snapshots-spotlight-mitigation-cheap-tactics]]'s
   `.metadata_never_index` mechanism actually covering whatever tree
   produced a 2.7M-pending/2.86M-total indexer queue — 049 closed as a
   "lower-road alternative," not a full fix, so a gap here wouldn't be
   surprising. Check whether the tree(s) driving this queue (the large
   imports from this session — a large source tree, a Chromium checkout, VTK
   archives, web-platform-tests) actually have `.metadata_never_index`
   applied, and if not, why the existing mitigation doesn't reach them. If
   it can be legitimately extended/fixed, that may resolve both the
   measurement problem (dump reaching the reconciliation section at all)
   and a real, separate, possibly bigger performance problem (2.86M queued
   items is enormous regardless of whether `dump` can see past it).
1. ~~Try `-l/--limit-dump-size` on `dump <domain>` under real load~~ —
   **done, negative**: see Context above. Ruled out; does not solve the
   reliability problem on its own.
2. **WAL-file growth as a *rate* proxy, formalized**: the existing skill
   doc already uses WAL-size growth as a coarse liveness check when dump
   won't respond at all. Consider sampling WAL size at a fixed interval and
   reporting bytes/sec as a standing "how hard is it working right now"
   metric, independent of dump entirely — doesn't give an exact backlog
   *count*, but a rate a human can sanity-check against "is this settling
   or still climbing" without waiting on dump.
3. **Direct, read-only inspection of fileproviderd's own tracking
   database** — higher-risk, higher-reward, needs real research before
   attempting: this session's `sample` output identified the daemon's own
   store as SQLite via Apple's `libprequelite.dylib` under
   `~/Library/Application Support/FileProvider/<instance-uuid>/database/`.
   A direct, read-only `sqlite3` query against that file (if its schema is
   inspectable and stable enough to find a reconciliation-count-shaped
   table/column) could sidestep needing the daemon itself to be free
   enough to answer an XPC request at all. Real risks to resolve before
   trying this for real: (a) undocumented, private schema that could
   change across macOS versions without notice — treat anything learned
   here as version-pinned, not a stable interface; (b) whether SQLite's own
   locking lets a read happen safely while `fileproviderd` holds the
   database open for writes (WAL mode, which this file appears to use per
   its `-wal` suffix, generally *does* allow concurrent readers, but
   confirm rather than assume); (c) this is `fileproviderd`'s private
   state, not ours — treat with the same "read-only, never interfere"
   discipline already standing for the production kopia repository, and
   verify read-only access genuinely can't corrupt or block the daemon
   before ever running a query against a live domain.
4. **A background Monitor loop that self-degrades gracefully**, formalizing
   what this session did by hand: on a dump timeout, fall back to (in
   order) a shorter re-try, then process-identity + crash-log corroboration
   (already scripted ad hoc this session), then the WAL-rate proxy from #2,
   surfacing "confirmed backlog size N" vs. "daemon busy, no reading, but
   confirmed alive and not crashed" as two distinct, clearly-labeled states
   instead of collapsing both into "dump failed."

## Acceptance criteria

This is a proposal issue: closing it means a decision has been made on
which of the remaining options (0, 2-4) is worth building, backed by at
least investigating option 0 (the Spotlight indexer lead) and reporting the
result — not that anything has necessarily been implemented. Option 1 has
already been tried and ruled out (see Context). If option 0 resolves the
Spotlight indexer situation and that alone makes `dump` reach the
reconciliation section reliably, options 2-4 may not be worth pursuing at
all.

## Notes

- This is a **backlog** research item, not started — filed per
  `always.md`'s "each work-item will start at a clean context" convention.
- Not a criticism of `fileproviderctl` itself — it's an Apple-provided
  diagnostic tool with its own constraints; the goal here is finding a
  measurement path that degrades better under the specific load pattern
  this project's domains produce, not fixing the tool.

## Follow-up work (2026-11-09)

Where everything from this issue is tracked:

| Work | Tracked in |
|---|---|
| Build the measurement tool (`fpstate`, `fpdb.Locate`) and update backlogserver | 145 (high priority) |
| `touch -t` is undone on a mount | 143 |
| Retry loop after `syncAnchorExpired` | 144 |
| Spotlight lead found in 080 | 081 (backlog) |
| Merging the 080 branch | this issue (merged after the runbook §10 gate) |
