# fpdb fixtures

fileproviderd databases (gzipped, `VACUUM INTO` compacted) from the guest
captures of prompts/080 (`build/fpstate/<label>`, macOS 27.2, revision
202608311200). Tests gunzip them into a temp directory.

| file | source | what it holds |
|---|---|---|
| `e14a-2.*` | E14(a) | `README.txt` with a stale content version: store and FP size 86, on disk 67, FP content version `fault-stale`. Plus the capture's `fs.txt` (fswalk) and `store.ndjson` (kvdump) |
| `e14e.db` | E14(e) | anchor-expiry signature (`FP_item_jobs` type 5, condition bit 21, on root and trash) and a retrying `FP_throttle` row (`-1004`, retry 2) left from E14(d) |
| `e11-b.*` | E11 | three parked FP-only rows under a dataless directory, 65 FP-side tombstones |
| `backlog.db` | E1 (`e1-c`), edited | one row in every W7.1 bucket, see below |

`backlog.db` is `e1-c` with its triggers dropped and then:

| rowid | item | edit | bucket |
|---|---|---|---|
| 1, 2 | root, trash | none | at rest |
| 3 | README.txt | `fp_id` NULL, `is_pending` 12 | local, other |
| 4 | empty.txt | `is_pending` 2, `fs_deletion_status` 131, fs sched 2 | local, deleting |
| 5 | docs | `fp_id` NULL, `is_pending` 11, fs sched 0, cond 2 | local, waiting on parent |
| 6 | code | `fp_id` NULL, `is_pending` 11, fs sched 2 | local, scheduled |
| 7 | media | `is_pending` 6, fp sched 2 | extension → disk |
| 8 | link-to-readme | `fp_updated_fields` 8 only | other |
| 9 | meta | `fs_id` NULL, fp sched 0, cond 2 | parked |

plus `FP_snapshot` `i4` not uploaded, e14e's `FP_throttle` and
`FP_item_jobs` rows, one `FS_throttle` delete hold (retry 0), and two
tombstones (one FS-side, one FP-side).
