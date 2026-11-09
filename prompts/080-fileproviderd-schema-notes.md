# W6: what the fileproviderd schema says (macOS 27.2, db revision 202608311200)

Source: `prompts/080-fileproviderd-schema-macos27.2.sql` (1331 lines). Desk
reading only; nothing was run. Counts: 72 `CREATE TRIGGER`, 55 `CREATE
INDEX` statements (51 plain + 4 `UNIQUE`; the "51 indexes" in the issue
seems to leave the UNIQUE ones out). There are 9 partial indexes and no
expression indexes. The only non-column index keys are the two
`filename COLLATE NOCASE` keys.

Things that hold for every trigger below:

- Triggers exist only on `FS_snapshot`, `FP_snapshot`,
  `reconciliation_table`, `tombstone_table` and `background_downloader`.
  **No trigger reads or writes `is_pending`, `fs/fp_scheduling_state`,
  `*_scheduling_state_conditions`, `fs/fp_content_status` (beyond a
  change test), `*_materialization_status`, `speculative_fulfilled`,
  `last_content_change`, `jobs`, `FS/FP_item_jobs`, `FS/FP_throttle`,
  `engine_state` or `history`.** fileproviderd's code maintains all of
  those. The schema can only show how they are queried (indexes), not how
  they move.
- Custom SQL functions registered by fileproviderd: `NEXT_ANCHOR(x)`,
  `PROPAGATION_DATE_CHANGED(mode, id)`, `IS_DONATABLE(...)`,
  `PENDING_BACKGROUND_DOWNLOADS_CHANGED(n)`. What they return and what side
  effects they have is not in the schema. `last_change` values seen are
  ns timestamps, so `PROPAGATION_DATE_CHANGED` returns "now" (and probably
  posts a notification).
- The `recursive_update` triggers update the parent row's
  `recursive_*` column, which has to fire the same trigger again for the
  grandparent. SQLite allows that only with `PRAGMA recursive_triggers = ON`.
  The cycle guard in those triggers would be dead code otherwise, so
  fileproviderd almost certainly turns it on.

## (1) Triggers

Columns: R = reads, W = writes. "rt" = `reconciliation_table`. Predicates
are quoted as written.

| # | trigger | table | event | maintains (R / W) | values / bits tested |
|---|---|---|---|---|---|
| 1 | `background_download/fs_snapshot/delete` | fs_snapshot | AFTER DELETE | deletes `background_downloader` rows `WHERE id = old.id` | none. So `background_downloader.id` is an `FS_snapshot.id` |
| 2 | `materialized_set/reconciliation_table/insert` | rt | AFTER INSERT | W rt.`enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))` if materialized; deletes `tombstone_table WHERE (fp_id = new.fp_id OR fs_id = new.fs_id)` | `EXISTS (SELECT id FROM fs_snapshot WHERE id = new.fs_id AND metadata_is_dataless = 0)` |
| 3 | `materialized_set/reconciliation_table/bind_fp_id` | rt | AFTER UPDATE OF fp_id | same anchor bump; deletes tombstone `WHERE fp_id = new.fp_id` | `WHEN new.fp_id IS NOT NULL`; same `metadata_is_dataless = 0` test |
| 4 | `materialized_set/reconciliation_table/bind_fs_id` | rt | AFTER UPDATE OF fs_id | same anchor bump; deletes tombstone `WHERE fs_id = new.fs_id` | `WHEN new.fs_id IS NOT NULL`; `metadata_is_dataless = 0` |
| 5 | `materialized_set/reconciliation_table/unbind_fp_id` | rt | AFTER UPDATE OF fp_id | inserts tombstone `(NULL, old.fp_id, <anchor>, PROPAGATION_DATE_CHANGED(0, NULL))`; then sets rt.`enumeration_anchor = NULL` | `WHEN old.fp_id IS NOT NULL AND (new.fp_id IS NULL OR old.fp_id != new.fp_id)`; anchor = NULL if `old.enumeration_anchor IS NULL`, a new anchor if still materialized (`metadata_is_dataless = 0`), else `old.enumeration_anchor` |
| 6 | `materialized_set/reconciliation_table/unbind_fs_id` | rt | AFTER UPDATE OF fs_id | inserts tombstone `(old.fs_id, NULL, NULL, PROPAGATION_DATE_CHANGED(0, NULL))`; bumps rt anchor | `WHEN old.fs_id IS NOT NULL AND (new.fs_id IS NULL OR old.fs_id != new.fs_id)`; bump only `AND old.enumeration_anchor IS NOT NULL` |
| 7 | `materialized_set/reconciliation_table/remove_item_fp_id` | rt | AFTER DELETE | inserts tombstone `(NULL, old.fp_id, <anchor>, PROPAGATION_DATE_CHANGED(0, NULL))` | `WHEN old.fp_id IS NOT NULL`; same CASE as #5, with `NEXT_ANCHOR(MAX((SELECT anchor FROM enumeration_view), old.enumeration_anchor))` |
| 8 | `materialized_set/reconciliation_table/remove_item_fs_id` | rt | AFTER DELETE | inserts tombstone `(old.fs_id, NULL, NULL, PROPAGATION_DATE_CHANGED(0, NULL))` | `WHEN old.fs_id IS NOT NULL` |
| 9 | `materialized_set/tombstone_table/garbage_collect` | tombstone_table | AFTER UPDATE OF enumeration_anchor, last_change | deletes the row | `WHEN new.enumeration_anchor IS NULL AND new.last_change IS NULL` |
| 10 | `materialized_set/fs_snapshot/metadata_is_dataless` | fs_snapshot | AFTER UPDATE OF metadata_is_dataless | bumps rt.`enumeration_anchor` `WHERE fs_id = new.id AND fp_id IS NOT NULL` | `WHEN old.metadata_is_dataless != new.metadata_is_dataless` (both directions) |
| 11 | `materialized_set/fs_snapshot/insert` | fs_snapshot | AFTER INSERT | same bump | `WHEN new.metadata_is_dataless = 0` |
| 12 | `materialized_set/fs_snapshot/delete` | fs_snapshot | AFTER DELETE | same bump (`fs_id = old.id`) | `WHEN old.metadata_is_dataless = 0` |
| 13 | `materialized_set/tombstone_table/remove_entry` | tombstone_table | AFTER DELETE | W rt.`enumeration_anchor = MAX(IFNULL(enumeration_anchor, 0), old.enumeration_anchor)` `WHERE fp_id = old.fp_id` (moves the anchor back on resurrection) | `WHEN old.enumeration_anchor IS NOT NULL` |
| 14 | `hierarchical_user_info/FP_snapshot/entry_update` | FP_snapshot | AFTER UPDATE OF decoration_user_info, parent_id | W `decoration_inherited_user_info = NULL` on the row | `WHEN new.metadata_kind == 1`; `+decoration_inherited_user_info IS NOT NULL` |
| 15 | `hierarchical_user_info/FP_snapshot/recursive_invalidation` | FP_snapshot | AFTER UPDATE OF decoration_inherited_user_info | NULLs children's `decoration_inherited_user_info` (recurses down); `SELECT PROPAGATION_DATE_CHANGED(2, new.id)` | `WHEN new.decoration_inherited_user_info IS NULL AND new.metadata_kind == 1`; children `+metadata_kind == 1` |
| 16 | `recursive_dataless_count/FS_snapshot/insert` | FS_snapshot | AFTER INSERT | self `recursive_dataless_count + 1` | `WHEN new.metadata_is_dataless != 0` (any kind) |
| 17 | `recursive_dataless_count/FS_snapshot/insert_parent` | FS_snapshot | AFTER INSERT | self `+= SUM(children's recursive_dataless_count)` (children inserted before the parent) | `WHEN new.metadata_kind = 1`; children `parent_id = new.id AND id != new.id` |
| 18 | `recursive_dataless_count/FS_snapshot/delete` | FS_snapshot | AFTER DELETE | parent `-= old.recursive_dataless_count` | none |
| 19 | `recursive_dataless_count/FS_snapshot/local_update` | FS_snapshot | AFTER UPDATE OF metadata_is_dataless | self ±1 | `WHEN (old.metadata_is_dataless != 0) != (new.metadata_is_dataless != 0)` |
| 20 | `recursive_dataless_count/FS_snapshot/recursive_update` | FS_snapshot | AFTER UPDATE OF recursive_dataless_count | parent `- old + new` (propagates the delta up) | `WHEN old.recursive_dataless_count != new.recursive_dataless_count`; skipped if `old.id` is among the ancestors of `old.parent_id` (cycle guard; also stops at root, whose parent is itself) |
| 21 | `recursive_dataless_count/FS_snapshot/recursive_update_reparent` | FS_snapshot | AFTER UPDATE OF parent_id | old parent `-= new.recursive_dataless_count`, new parent `+=` | `WHEN old.parent_id != new.parent_id`; `id != new.id` |
| 22 | `recursive_disallow_deletion_count/FP_snapshot/insert` | FP_snapshot | AFTER INSERT | self +1 | `WHEN (new.decoration_capabilities & 32) = 0` (32 = `allowsDeleting` missing) |
| 23 | `recursive_disallow_deletion_count/FP_snapshot/insert_parent` | FP_snapshot | AFTER INSERT | self `+= SUM(children)` | `WHEN new.metadata_kind = 1` |
| 24 | `recursive_disallow_deletion_count/FP_snapshot/delete` | FP_snapshot | AFTER DELETE | parent `-= old` | none |
| 25 | `recursive_disallow_deletion_count/FP_snapshot/local_update` | FP_snapshot | AFTER UPDATE OF decoration_capabilities | self ±1 | `WHEN ((old.decoration_capabilities & 32) = 0) != ((new.decoration_capabilities & 32) = 0)` |
| 26 | `recursive_disallow_deletion_count/FP_snapshot/recursive_update` | FP_snapshot | AFTER UPDATE OF recursive_disallow_deletion_count | parent `- old + new`, cycle guard | `WHEN old.… != new.…` |
| 27 | `recursive_disallow_deletion_count/FP_snapshot/recursive_update_reparent` | FP_snapshot | AFTER UPDATE OF parent_id | move count between parents | `WHEN old.parent_id != new.parent_id` |
| 28 | `recursive_disallow_exclusion_count/FP_snapshot/insert` | FP_snapshot | AFTER INSERT | self +1 | `WHEN (new.decoration_capabilities & 128) = 0` (128 = `allowsExcludingFromSync` missing) |
| 29 | `recursive_disallow_exclusion_count/FP_snapshot/insert_parent` | FP_snapshot | AFTER INSERT | self `+= SUM(children)` | `WHEN new.metadata_kind = 1` |
| 30 | `recursive_disallow_exclusion_count/FP_snapshot/delete` | FP_snapshot | AFTER DELETE | parent `-= old` | none |
| 31 | `recursive_disallow_exclusion_count/FP_snapshot/local_update` | FP_snapshot | AFTER UPDATE OF decoration_capabilities | self ±1 | `WHEN ((old.decoration_capabilities & 128) = 0) != ((new.decoration_capabilities & 128) = 0)` |
| 32 | `recursive_disallow_exclusion_count/FP_snapshot/recursive_update` | FP_snapshot | AFTER UPDATE OF recursive_disallow_exclusion_count | parent `- old + new`, cycle guard | `WHEN old.… != new.…` |
| 33 | `recursive_disallow_exclusion_count/FP_snapshot/recursive_update_reparent` | FP_snapshot | AFTER UPDATE OF parent_id | move count between parents | `WHEN old.parent_id != new.parent_id` |
| 34 | `background_download/purge` | background_downloader | AFTER UPDATE (any column) | deletes the row (same `id`, `extent_location IS old…`, `extent_length IS old…`) | `WHEN new.reason = 0 AND new.state != 1` |
| 35 | `background_downloader/speculative_downloads/insert` | background_downloader | AFTER INSERT | `SELECT PENDING_BACKGROUND_DOWNLOADS_CHANGED(2)` | `WHEN new.reason & 64 AND new.state = 0` |
| 36 | `background_downloader/speculative_downloads/update` | background_downloader | AFTER UPDATE OF state, reason | same notification | `WHEN (new.reason & 64 OR old.reason & 64) AND (new.state = 0 OR old.state = 0)` |
| 37 | `background_downloader/speculative_downloads/delete` | background_downloader | AFTER DELETE | same notification | `WHEN old.reason & 64 AND old.state = 0` |
| 38 | `recursive_non_evictable_count/FS_snapshot/insert` | FS_snapshot | AFTER INSERT | self +1 | `WHEN (new.metadata_is_evictable & 65535) = 0 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0` |
| 39 | `recursive_non_evictable_count/FS_snapshot/insert_parent` | FS_snapshot | AFTER INSERT | self `+= SUM(children)` | `WHEN new.metadata_kind = 1` |
| 40 | `recursive_non_evictable_count/FS_snapshot/delete` | FS_snapshot | AFTER DELETE | parent `-= old` | none |
| 41 | `recursive_non_evictable_count/FS_snapshot/local_update` | FS_snapshot | AFTER UPDATE OF metadata_is_evictable, metadata_is_dataless | self ±1 | predicate of #38 evaluated on old vs new, fires when it flips |
| 42 | `recursive_non_evictable_count/FS_snapshot/recursive_update` | FS_snapshot | AFTER UPDATE OF recursive_non_evictable_count | parent `- old + new`, cycle guard | `WHEN old.… != new.…` |
| 43 | `recursive_non_evictable_count/FS_snapshot/recursive_update_reparent` | FS_snapshot | AFTER UPDATE OF parent_id | move count between parents | `WHEN old.parent_id != new.parent_id` |
| 44 | `recursive_evictable_count/FS_snapshot/insert` | FS_snapshot | AFTER INSERT | self +1 | `WHEN (new.metadata_is_evictable & 65535) != 0 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0` |
| 45 | `recursive_evictable_count/FS_snapshot/insert_parent` | FS_snapshot | AFTER INSERT | self `+= SUM(children)` | `WHEN new.metadata_kind = 1` |
| 46 | `recursive_evictable_count/FS_snapshot/delete` | FS_snapshot | AFTER DELETE | parent `-= old` | none |
| 47 | `recursive_evictable_count/FS_snapshot/local_update` | FS_snapshot | AFTER UPDATE OF metadata_is_evictable, metadata_is_dataless | self ±1 | predicate of #44 on old vs new |
| 48 | `recursive_evictable_count/FS_snapshot/recursive_update` | FS_snapshot | AFTER UPDATE OF recursive_evictable_count | parent `- old + new`, cycle guard | `WHEN old.… != new.…` |
| 49 | `recursive_evictable_count/FS_snapshot/recursive_update_reparent` | FS_snapshot | AFTER UPDATE OF parent_id | move count between parents | `WHEN old.parent_id != new.parent_id` |
| 50 | `last_change/reconciliation_table/propagation_changes` | rt | AFTER UPDATE OF `fs_deletion_status, fs_deletion_status, fs_scheduling_state, fp_updated_fields, fp_deletion_status, fp_content_status, fp_scheduling_state` | W rt.`last_change = PROPAGATION_DATE_CHANGED(0, fs_id)` | `WHEN new.fs_updated_fields != old.fs_updated_fields OR new.fs_deletion_status & 1 != old.fs_deletion_status & 1 OR new.fp_updated_fields != old.fp_updated_fields OR new.fp_deletion_status & 1 != old.fp_deletion_status & 1 OR new.fp_content_status != old.fp_content_status OR new.fs_scheduling_state != old.fs_scheduling_state OR new.fp_scheduling_state != old.fp_scheduling_state`. Note: `fs_deletion_status` is listed twice and `fs_updated_fields` is missing from the `UPDATE OF` list, so an UPDATE whose SET touches only `fs_updated_fields` does not fire it |
| 51 | `last_change/fs_snapshot/recursive_dataless_change` | fs_snapshot | AFTER UPDATE OF recursive_dataless_count | W rt.`last_change = PROPAGATION_DATE_CHANGED(kind = 1, fs_id)` | `WHEN new != old AND (new == 0 OR old == 0)` (only the zero / non-zero edge) |
| 52 | `last_change/fs_snapshot/recursive_dataless_w_clone_change` | fs_snapshot | AFTER UPDATE OF recursive_dataless_with_clone_count | same | same zero-edge test |
| 53 | `last_change/fs_snapshot/recursive_evictable_change` | fs_snapshot | AFTER UPDATE OF recursive_evictable_count | same | same zero-edge test (no trigger for `recursive_non_evictable_count`) |
| 54 | `last_change/fp_snapshot/recursive_capabilities_change` | fp_snapshot | AFTER UPDATE OF recursive_disallow_deletion_count, recursive_disallow_exclusion_count | W rt.`last_change = PROPAGATION_DATE_CHANGED(CASE WHEN kind = 1 THEN 2 ELSE 0 END, fp_id)` | zero-edge test on either count |
| 55 | `last_change/fp_snapshot/decoration_change` | fp_snapshot | AFTER UPDATE (any column, no WHEN) | W rt.`last_change = PROPAGATION_DATE_CHANGED(0, fs_id)` `WHERE fp_id = new.id` | none: every FP_snapshot update bumps it |
| 56 | `last_change/reconciliation_table/creation` | rt | AFTER INSERT | W rt.`last_change = PROPAGATION_DATE_CHANGED(0, new.fs_id)` | none |
| 57 | `recursive_dataless_with_clone_count/FS_snapshot/insert` | FS_snapshot | AFTER INSERT | self `+ 1` if a file with a captured clone | `WHEN new.metadata_is_dataless != 0`; `new.metadata_kind IN (0)`; `rt.fs_id == new.id AND rt.fs_captured_content_file_id IS NOT NULL` |
| 58 | `recursive_dataless_with_clone_count/FS_snapshot/local_update` | FS_snapshot | AFTER UPDATE OF metadata_is_dataless | self ±1 (if clone exists) | `WHEN (old.metadata_is_dataless != 0) != (new.metadata_is_dataless != 0)`; `metadata_kind IN (0)`; same rt clone test |
| 59 | `recursive_dataless_with_clone_count/reconciliation_table/captured_content_update_document` | rt | AFTER UPDATE OF fs_captured_content_file_id | FS_snapshot `+1` if `new.fs_captured_content_file_id IS NOT NULL` else `-1` | target `metadata_kind IN (0) AND metadata_is_dataless != 0`. **No WHEN: it does not compare old to new**, so a non-NULL→non-NULL or NULL→NULL write moves the count |
| 60 | `recursive_dataless_with_clone_count/FS_snapshot/delete` | FS_snapshot | AFTER DELETE | parent `-= old` | none |
| 61 | `recursive_dataless_with_clone_count/FS_snapshot/recursive_update` | FS_snapshot | AFTER UPDATE OF recursive_dataless_with_clone_count | parent `- old + new`, cycle guard | `WHEN old.… != new.…` |
| 62 | `recursive_dataless_with_clone_count/FS_snapshot/insert_parent` | FS_snapshot | AFTER INSERT | self `+= SUM(children)` | `WHEN new.metadata_kind = 1` |
| 63 | `recursive_dataless_with_clone_count/FS_snapshot/recursive_update_reparent` | FS_snapshot | AFTER UPDATE OF parent_id | move count between parents | `WHEN old.parent_id != new.parent_id` |
| 64 | `donation_status/fp_snapshot/eligibility_change` | fp_snapshot | AFTER UPDATE OF decoration_is_container, metadata_is_hidden, decoration_capabilities, parent_id | W rt.`donation_status` = 0 if being deleted, else `IS_DONATABLE(...)` | `WHEN OLD.decoration_is_container != NEW.… OR OLD.metadata_is_hidden != NEW.… OR (OLD.decoration_capabilities & 33554432) IS NOT (NEW.decoration_capabilities & 33554432) OR OLD.parent_id != NEW.parent_id`; deletion test `(reconciliation_table.fs_deletion_status & -17) != 0`; app container `filename = 'Documents' COLLATE NOCASE`, `decoration_is_container = 1`, non-empty `decoration_app_container_bundle_identifier` |
| 65 | `donation_status/reconciliation_table/fp_id_binding` | rt | AFTER UPDATE OF fp_id | W `donation_status` = 0 / `IS_DONATABLE(...)` / 0 if no FP_snapshot row | `WHEN NEW.fp_id IS NOT NULL AND (OLD.fp_id IS NULL OR OLD.fp_id != NEW.fp_id)`; `(NEW.fs_deletion_status & -17) != 0` |
| 66 | `donation_status/reconciliation_table/fp_id_unbinding` | rt | AFTER UPDATE OF fp_id | W `donation_status` = 0 if being deleted else **1** | `WHEN OLD.fp_id IS NOT NULL AND NEW.fp_id IS NULL`; `& -17` |
| 67 | `donation_status/reconciliation_table/creation_without_binding` | rt | AFTER INSERT | W `donation_status` = 0 / **1** | `WHEN NEW.fs_id IS NOT NULL AND NEW.fp_id IS NULL`; `& -17` |
| 68 | `donation_status/reconciliation_table/creation_with_binding` | rt | AFTER INSERT | W `donation_status` = 0 / `IS_DONATABLE(...)` | `WHEN NEW.fp_id IS NOT NULL`; `& -17` |
| 69 | `donation_status/fp_snapshot/app_container_visibility_change` | fp_snapshot | AFTER UPDATE OF metadata_is_hidden | recomputes `donation_status` of the container's `Documents` child | `WHEN OLD.metadata_is_hidden != NEW.metadata_is_hidden AND NEW.decoration_is_container = 1 AND …bundle_identifier IS NOT NULL AND length(…) > 0` |
| 70 | `donation_status/fp_snapshot/app_container_insertion` | fp_snapshot | AFTER INSERT | same recompute for `Documents` child | `WHEN NEW.decoration_is_container = 1 AND …bundle_identifier non-empty` |
| 71 | `donation_status/reconciliation_table/deletion_change` | rt | AFTER UPDATE OF fs_deletion_status | W `donation_status`: 0 if deleting; **1** if `NEW.fp_id IS NULL AND NEW.fs_id IS NOT NULL`; else `IS_DONATABLE(...)` | `WHEN (OLD.fs_deletion_status & -17) IS NOT (NEW.fs_deletion_status & -17)` |
| 72 | `donation_status/fp_snapshot/app_container_bundle_identifier_arrival` | fp_snapshot | AFTER UPDATE OF decoration_app_container_bundle_identifier | same recompute for `Documents` child | `WHEN (OLD.…bundle_identifier IS NULL OR length(OLD.…) = 0) AND NEW.… IS NOT NULL AND length(NEW.…) > 0 AND NEW.decoration_is_container = 1` |

The view used by #2–#7 and #10–#12:
`enumeration_view(anchor) = IFNULL(MAX(anchor), 0)` over `MAX(enumeration_anchor)`
of `reconciliation_table` UNION ALL `tombstone_table`. So anchors are one
counter shared by live rows and tombstones.

## (2) Partial indexes, plus the plain indexes that reveal a query

Partial (all 9):

| index | table(columns) | predicate (verbatim) | reading |
|---|---|---|---|
| `jobs_global_progress_fp` | jobs(side, source_item_id, type, diffs) | `WHERE side == 0` | "global progress" (Finder/NSProgress totals) for side 0, named `_fp`; so side 0 is the FP side in some sense (source or target unclear) |
| `reconciliation_global_progress_fs` | rt(kind, fs_id) | `WHERE fs_updated_fields & 8` | upload progress = rows whose disk content changed (bit 3) |
| `reconciliation_global_progress_fp` | rt(kind, fp_id) | `WHERE fp_updated_fields & 8 AND fp_content_status IN (3, 1, 2)` | download progress = remote content changed and content status 1/2/3 |
| `recursive_deletion_root` | rt(fs_deletion_status) | `WHERE fs_deletion_status & 34 = 2` | roots of a recursive delete: bit 1 (2) set, bit 5 (32) clear |
| `FP_snapshot_uploading_errors` | FP_snapshot(decoration_is_uploaded, decoration_uploading_error, id) | `WHERE decoration_is_uploaded == 0 AND decoration_uploading_error IS NOT NULL` | items whose upload failed and is not done |
| `background_downloader__reason_speculativeSet` | background_downloader(reason) | `WHERE (reason & 64) != 0` | speculative downloads (bit 6 of `reason`) |
| `reconciliation_content_indexable_non_user_evicted` | rt(last_content_change) | `WHERE kind = 0 AND speculative_fulfilled & 4 = 0 AND speculative_fulfilled & 2 = 0` | files whose content Spotlight may index: not "not indexable" (4), not "user evicted" (2) |
| `idx_reconciliation_eagerly_download_optimized` | rt(fs_disk_import_status) | `WHERE fp_content_status IN (0, 1, 4) AND fs_disk_import_status IS NULL AND fs_id IS NOT NULL` | eager-download candidates: on disk, not in disk import, content status 0/1/4 |
| `reconciliation_donation_status` | rt(donation_status) | `WHERE donation_status = 1` | the `donation_status = 1` set is queried on its own |

Expression indexes: none. `FS_snapshot_parent_id__filename_idx` and
`FP_snapshot_parent_id__filename_idx` use `filename COLLATE NOCASE` (case-
insensitive name lookup per directory).

Plain indexes that show a query shape relevant to the backlog:

| index | columns | reading |
|---|---|---|
| `reconciliation_pending_set` | rt(fp_id, fs_scheduling_state, fp_scheduling_state, scheduling_timestamp ASC, fp_updated_fields, fs_updated_fields, fp_deletion_status, fs_deletion_status, fs_id, fp_scheduling_state_conditions) | a covering index for a "pending set" query; these are the columns that decide pending. `is_pending` is **not** in it |
| `reconciliation_is_pending` | rt(is_pending) | `is_pending` is queried by value (count/select by state) |
| `reconciliation_background_upload_simple` | rt(fs_scheduling_state, fs_scheduling_state_conditions, scheduling_priority DESC, scheduling_timestamp, fs_id) | the upload scheduler picks rt rows by `fs_scheduling_state` (+conditions), priority order |
| `reconciliation_fp_scheduling_state`, `reconciliation__fp_scheduling_state__fs_id`, `…__fp_id` | rt(fp_scheduling_state[, id]) | the FP-side scheduler picks rt rows by `fp_scheduling_state` |
| `reconciliation_global_progress_materialize` | rt(fs_materialization_status, kind) | materialization progress grouped by status |
| `reconciliation_materialized_set_opt`, `tombstone_materialized_set_opt` | (enumeration_anchor, fp_id[, fp_content_status]) | materialized-set change enumeration by anchor |
| `reconciliation_table_last_change`, `reconciliation_kind_last_change`, `tombstone_table_asc` (last_change ASC, fs_id, fp_id) | | change enumeration by `last_change` time, live rows and tombstones |
| `reconciliation_kind_last_content_change` | rt(kind, last_content_change) | content-change enumeration (Spotlight) |
| `jobs_state__side__type__scheduling_ordering`, `jobs_state__side__scheduling_ordering`, `FS/FP_item_jobs_state_type__scheduling_ordering` | (scheduling_state, [side,] [type,] priority DESC, timestamp) | job schedulers pick by state then priority |
| `FS/FP_item_jobs__scheduling_state__scheduling_state_conditions__pending_scheduling_timestamp` | (scheduling_state, conditions, pending_scheduling_timestamp) | "jobs in state S blocked on condition C whose deferred time has come" |
| `FS/FP_item_jobs_type` UNIQUE | (item_id, type) | at most one job of each type per item; the job tables hold item×type, not a history |
| `FS/FP_throttle_per_job` UNIQUE | (kind, item_id, job_type) | one throttle row per (kind, item, job type); `item_id` and `job_type` are nullable, so domain-wide rows (NULL item) are possible and not unique-constrained |

## (3) Implications

Backlog-related first.

- **`is_pending`** [schema-proven] No trigger touches it and it is not in
  the `reconciliation_pending_set` index or the `last_change` trigger
  predicate. fileproviderd code writes it; it is a cached classification,
  not derived by SQL. [schema-suggested] Its plain index means it is
  counted/selected by value, so a `GROUP BY is_pending` is the query
  fileproviderd itself is built to answer cheaply. Value meanings (11, 12,
  0, 7, 2, 6, 9) cannot come from the schema.
- **"Pending" is defined by other columns** [schema-suggested] The covering
  index `reconciliation_pending_set` and trigger #50's predicate name the
  same set: `fs/fp_scheduling_state`, `fs/fp_updated_fields`,
  `fs/fp_deletion_status`, `fp_scheduling_state_conditions`,
  `scheduling_timestamp` (#50 adds `fp_content_status`). "Pending set" is
  the name of the public `NSFileProviderManager.enumeratorForPendingItems()`
  (`NSFileProviderPendingSetEnumerator`). That API is likely backed by
  this index, which would give the extension a supported backlog read.
- **`fs/fp_scheduling_state`** [schema-suggested] The reconciliation table
  is itself a work queue. The upload scheduler selects on
  `fs_scheduling_state, fs_scheduling_state_conditions` in priority order,
  and the FP side has three indexes on `fp_scheduling_state`. `jobs` and
  `*_item_jobs` carry the same column set
  (`scheduling_state/_conditions/_continuation`, priority, timestamp), so
  the enum is probably shared. The value at rest (4) would be "idle/done".
  Any other value means scheduled, running or blocked work.
  `*_scheduling_state_conditions` is probably a bit set of blocking
  conditions.
- **`*_updated_fields`** [schema-proven] A change in either column bumps
  `last_change` (#50), and bit 3 (`& 8`) marks a row for global progress on
  both sides. [schema-suggested] Non-zero means changed properties not yet
  propagated to the other side, i.e. outstanding work. Bit 3 is content.
  `fs_updated_fields` changes do not fire #50 by themselves (missing from
  the `UPDATE OF` list) [schema-proven], so `last_change` can lag an
  FS-side change.
- **`*_deletion_status` bits** [schema-proven] Bit 0 (1) is the bit
  whose change bumps `last_change` (#50). Bit 1 (2) without bit 5 (32) =
  recursive-delete root (`& 34 = 2`). `& -17 != 0` (any bit except bit 4,
  16) forces `donation_status = 0`. So bit 4 is a flag that does not count
  as "being deleted". [schema-suggested] Bit 0 = deleted/deletion
  pending, bit 1 = recursive deletion, bit 5 = deleted as part of a
  parent's recursive deletion (child), bit 4 = something like trashed or
  deletion refused/ignored. 26.6.2's 3 = root (bits 0, 1), 35 = child
  (bits 0, 1, 5), 10 = root (bits 1, 3; bit 3 unknown). Any row with
  `deletion_status & -17 != 0` is deletion work in progress.
- **`fp_content_status` values** [schema-proven] {1, 2, 3} are the values
  counted in download progress when content changed remotely, and
  {0, 1, 4} are eager-download candidates. Only `fp_content_status` is
  tested (`fs_content_status` appears in no trigger or index predicate).
  [schema-suggested] 0 = not downloaded (dataless, seen), 2 = downloaded
  (seen on materialized items), 1 = in both sets (partially downloaded,
  or downloading), 3 = downloading/updating (progress, not eager),
  4 = needs download again (purged/evicted with intent, eager but not in
  progress). Outstanding download work = `fp_updated_fields & 8` with
  status in (1, 2, 3).
- **`tombstone_table`** [schema-proven] Rows are inserted by triggers on
  **every** delete of a reconciliation row and on every fs_id/fp_id unbind
  or rebind, one row per side (a fully bound row yields two tombstones).
  Each carries a fresh `last_change`. A row goes away only when code sets
  both `enumeration_anchor` and `last_change` to NULL (#9), or when the ID
  comes back (#2–#4). [schema-suggested] Tombstones are deletion
  notifications that change enumerators (materialized set, pending set /
  Finder propagation) have not yet consumed. They are not reconciliation
  work, and counting them with `is_pending = 2` rows double counts a
  deletion.
- **`enumeration_anchor`** [schema-proven] Set only when the item is bound
  to an `fp_id` and its `FS_snapshot` row is materialized
  (`metadata_is_dataless = 0`). It is re-bumped on every dataless flip
  either way and NULLed only on fp unbind. It comes from one counter shared
  with tombstones (`enumeration_view`). [schema-suggested] It is the
  cursor for `enumeratorForMaterializedItems` (the materialized set), so
  non-NULL means "is or has been materialized since binding". It is not a
  backlog signal. The guest's root/trash/symlink anchors fit this.
- **`last_change`** [schema-proven] Set on insert (#56), on any
  FP_snapshot update with no condition (#55), on pending-relevant changes
  (#50), and on zero/non-zero edges of the recursive counts (#51–#54).
  [schema-suggested] It is a "something observable changed" timestamp
  for change enumeration and propagation, bumped far too broadly to be a
  backlog measure. `last_content_change` has no trigger (code-maintained;
  default `INT64_MAX` = never).
- **`PROPAGATION_DATE_CHANGED(mode, id)` mode** [schema-suggested] 0 =
  this item (keyed by fs_id or NULL), 1 = FS-side directory (`kind = 1`,
  fs_id), 2 = FP-side directory/subtree (fp_id; used by user-info
  invalidation and capability counts). Code-defined.
- **`jobs` / `FS_item_jobs` / `FP_item_jobs`** [schema-proven] No triggers.
  At most one job per (item, type). `pending_scheduling_timestamp`
  defaults to `9223372036854775807` and `pending_scheduling_priority`/
  `pending_reason` to 0 ("nothing deferred"). [schema-suggested] Every row
  is a live job (no history table, unique per item×type), so a non-empty
  table is outstanding work. Jobs in a waiting state are those with a
  `scheduling_state_conditions` value and a finite
  `pending_scheduling_timestamp`. `jobs.side == 0` is the side named `fp`
  in `jobs_global_progress_fp`. That contradicts, or refines, the earlier
  "0 = FS" guess.
- **`FS_throttle` / `FP_throttle`** [schema-proven] No triggers. Keyed
  `(kind, item_id, job_type)` with `item_id` and `job_type` nullable, plus
  `domain_wide_error`/`_category`. [schema-suggested] `kind` separates
  per-item from domain-wide throttles. A row is a retry/back-off record;
  rows with `next_retry_date` in the future are blocked work.
- **`background_downloader`** [schema-proven] `id` is an `FS_snapshot.id`
  (#1). A row is deleted as soon as `reason = 0 AND state != 1` (#34).
  `PENDING_BACKGROUND_DOWNLOADS_CHANGED(2)` fires when a `reason & 64` row
  enters or leaves `state = 0`. [schema-suggested] `state` 0 = queued,
  1 = running. `reason` is a bit set of requesters (64 = speculative), and
  0 means nobody wants it any more. Every row is an outstanding download.
- **`FP_snapshot` upload errors** [schema-proven] fileproviderd keeps a
  dedicated set `decoration_is_uploaded == 0 AND decoration_uploading_error
  IS NOT NULL`. [schema-suggested] Count it as failed uploads awaiting
  retry; it should line up with `FP_throttle` rows.
- **`speculative_fulfilled`** [schema-proven] Bits 1 (2) and 2 (4) are
  tested, only in the Spotlight content-index predicate. [schema-suggested]
  4 = not indexable, 2 = user-evicted. Not a backlog signal.
- **`donation_status`** [schema-proven] Triggers write only 0, 1 or
  `IS_DONATABLE(...)`. It is 0 whenever `fs_deletion_status & -17 != 0`,
  and 1 for any row with `fs_id` but no `fp_id` (created locally, not yet
  known to the provider, or just unbound). It is recomputed on every
  binding and on container/hidden/capability bit 25 (`33554432`)/parent
  changes. [schema-suggested] 1 = eligible ("donatable", probably
  Spotlight/CoreSpotlight donation), not "pending donation". Every bound
  item at rest is 1 on the guest, and the triggers never write a "done"
  value. Not a backlog signal; a jump in `donation_status = 1` rows with
  `fp_id IS NULL` does track un-uploaded local items, though.
- **`recursive_dataless_count`** [schema-proven] Counts the item itself if
  `metadata_is_dataless != 0`, for **any kind** (dataless directories count
  as 1). Maintained on insert (self +1, then pushed to the parent by the
  `recursive_update` trigger), on insert of a directory (absorbs children
  inserted before it), on delete (parent minus the subtree), on dataless
  flip (±1), and on reparent (moved between parents), with a cycle/root
  guard. It covers only rows present in `FS_snapshot`: unenumerated
  contents of a dataless directory are not counted at all.
  [schema-suggested] Exact provided that (a) `recursive_triggers` is ON
  (else only one level propagates), (b) inserts don't supply a non-zero
  initial count, and (c) no single UPDATE changes `parent_id` together
  with a counted input. In that case the reparent trigger uses
  `new.recursive_*` from before the nested ±1, and trigger order decides
  the result.
- **`recursive_evictable_count` / `recursive_non_evictable_count`**
  [schema-proven] Count only `metadata_kind = 0` (regular files) with
  `metadata_is_dataless = 0`, split on `metadata_is_evictable & 65535`.
  `metadata_is_evictable` is not a plain BOOL: its low 16 bits are tested.
  So `root.recursive_evictable_count + root.recursive_non_evictable_count`
  = materialized regular files known to fileproviderd. The census of
  materialized files is one row of `FS_snapshot` (directories and
  symlinks are not counted). The maintenance is the same as above,
  except a `metadata_kind` change is not watched. [schema-suggested] Exact
  under the same three conditions.
- **`recursive_dataless_with_clone_count`** [schema-proven] Counts dataless
  regular files whose rt row has `fs_captured_content_file_id IS NOT NULL`
  (index name `reconciliation_fs_id_old_version_clone`: an APFS clone of an
  old version). Trigger #59 adds 1 on any write of a non-NULL value and
  subtracts 1 on any write of NULL, with no old/new comparison. Deleting
  or rebinding an rt row does not adjust it. [schema-suggested] This count
  can drift. Don't use it for anything exact.
- **`recursive_disallow_deletion_count` / `_exclusion_count`**
  (FP_snapshot) [schema-proven] Count items lacking capability bit 32
  (`allowsDeleting`) / 128 (`allowsExcludingFromSync`). We return 0x2F
  (+ bits 6, 29 seen), so deletion count 0 and exclusion count = every
  item. Not backlog-relevant.

## (4) Questions only experiments can answer

| question | experiment |
|---|---|
| Is `PRAGMA recursive_triggers` on, i.e. do counts reach the root through more than one level? One read-only query on a DB copy: `SELECT recursive_dataless_count FROM FS_snapshot WHERE id = 0` vs `SELECT count(*) FROM FS_snapshot WHERE metadata_is_dataless != 0 AND id != 0` (and the same for evictable + non-evictable vs `kind = 0 AND metadata_is_dataless = 0`), on a tree at least two levels deep | E3 (after `ls docs`), E4, E5, E13 for scale; also usable on the host's copy in W8 |
| Do the counts stay exact through materialize, evict, rename/move and delete of a directory? | E4, E5, E9, E10 |
| `is_pending` value table, and how it relates to scheduling_state / updated_fields / deletion_status (is it a function of them?) | E6–E10, E13 |
| `fs/fp_scheduling_state` values (4 = idle?) and `*_scheduling_state_conditions` bits | E6, E7, E12, E13, E14 |
| `*_updated_fields` bit layout beyond bit 3 = content | E7 (content), E8 (attributes), E9 (rename/move) |
| `*_deletion_status` bits 3 and 4; whether 16 = trashed | E10 (delete), plus a move-to-Trash variant |
| `fp_content_status` values 1, 3, 4 and `fs_content_status` at all | E4, E5, E11 (remote change of a materialized file) |
| Does `jobs` / `*_item_jobs` fill for every change, or only for some types? What do `type`, `reason`, `side` mean? Is `side 0` FP? | E6–E11, E13 |
| Do throttle rows appear on retryable errors, with `next_retry_date`? `kind` values, domain-wide rows | E14 (a, b, d, e, f) |
| Does `FP_snapshot_uploading_errors` match `FP_throttle` rows? | E14, E12 |
| When does fileproviderd NULL a tombstone's `last_change` / `enumeration_anchor` (i.e. what consumes them), and how long do they live? | E10, E13 |
| Does `donation_status` ever take a value other than 0/1 (a "donated" state)? | E6 (new local item: expect 1 with `fp_id IS NULL`), E13 |
| Does `enumeratorForPendingItems()` from the extension return what `reconciliation_pending_set` suggests, so it could replace DB reading? | not in E1–E14; a new experiment (call it from a Debug build during E6/E13) |
| `background_downloader` `state`/`reason` values beyond 0/1/64 | E4 (read), E11 with a pinned/materialized folder |
| What `PROPAGATION_DATE_CHANGED`, `NEXT_ANCHOR`, `IS_DONATABLE` do (side effects) | not observable from the DB; only indirectly via E4/E10 |
| `fs_captured_content_file_id` lifetime (old-version clone), and whether `recursive_dataless_with_clone_count` drifts | E7 then E5 (modify, then evict) |
