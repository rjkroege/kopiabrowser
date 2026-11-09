-- fileproviderd database schema (.schema), captured 2026-11-09 for prompts/080.
-- Guest goldenmac, macOS 27.2 (26B123), DB v13.6.r202608311200 (history.db_version 851974 = 13<<16|6).
-- From a copy of ~/Library/Application Support/FileProvider/72C0BA20-.../database/db{,-wal,-shm}
-- (KopiaTest domain, 9 items). Private, undocumented schema: version-pinned.
CREATE TABLE jobs (
  id INTEGER PRIMARY KEY,
  type TINYINT NOT NULL,
  side TINYINT NOT NULL,

  scheduling_priority UNSIGNED INTEGER NOT NULL,
  scheduling_timestamp INTEGER NOT NULL,
  scheduling_state TINYINT NOT NULL,
  scheduling_state_conditions SMALLINT NOT NULL,
  scheduling_state_continuation BLOB NULL,

  reason INT NOT NULL,

  source_item_id NULL,
  source_snapshot_version UINT NULL,

  target_item_id NULL,
  target_filename TEXT NULL,

  bouncing_context BLOB NULL,
  captured_content UNSIGNED INT NULL,
  diffs TINYINT NULL
, domain_version UNSIGNED INT NULL);
CREATE INDEX jobs_side__source_id__type__scheduling_state
    ON jobs(side, source_item_id, type, scheduling_state);
CREATE INDEX jobs_state__side__type__scheduling_ordering
    ON jobs(scheduling_state, side, type, scheduling_priority DESC, scheduling_timestamp);
CREATE INDEX jobs_state__side__scheduling_ordering
    ON jobs(scheduling_state, side, scheduling_priority DESC, scheduling_timestamp);
CREATE INDEX jobs__side__scheduling_ordering
    ON jobs(side, scheduling_priority DESC, scheduling_timestamp);
CREATE TABLE FS_item_jobs (
  id INTEGER PRIMARY KEY,
  item_id INT NOT NULL,
  type TINYINT NOT NULL,

  scheduling_priority UNSIGNED INTEGER NOT NULL,
  scheduling_timestamp INTEGER NOT NULL,
  scheduling_state TINYINT NOT NULL,
  scheduling_state_conditions SMALLINT NOT NULL,
  scheduling_state_continuation BLOB NULL,
  reason INT NOT NULL,

  pending_scheduling_priority UNSIGNED INTEGER NOT NULL DEFAULT 0,
  pending_scheduling_timestamp INTEGER NOT NULL DEFAULT 9223372036854775807,
  pending_reason INT NOT NULL DEFAULT 0
);
CREATE INDEX FS_item_jobs_item ON FS_item_jobs(item_id);
CREATE UNIQUE INDEX FS_item_jobs_type ON FS_item_jobs(item_id, type);
CREATE INDEX FS_item_jobs_state ON FS_item_jobs(scheduling_state);
CREATE INDEX FS_item_jobs__type__state ON FS_item_jobs(type, scheduling_state);
CREATE INDEX FS_item_jobs_state_type__scheduling_ordering
    ON FS_item_jobs(scheduling_state, type, scheduling_priority DESC, scheduling_timestamp);
CREATE TABLE FS_throttle (
  kind TINYINT NOT NULL,
  item_id INT NULL,
  job_type INTEGER NULL,

  state TINYINT NOT NULL,
  priority UNSIGNED INT NOT NULL,
  retry_count SMALLINT NOT NULL,
  next_retry_date INTEGER NOT NULL,
  last_error_date INTEGER NOT NULL,
  last_error BLOB NULL,
  domain_wide_error INT NOT NULL
, domain_wide_error_category TEXT NULL);
CREATE UNIQUE INDEX FS_throttle_per_job
    ON FS_throttle(kind, item_id, job_type);
CREATE INDEX FS_throttle_id__kind__job_type__ordering
    ON FS_throttle(item_id, kind, job_type);
CREATE TABLE FP_item_jobs (
  id INTEGER PRIMARY KEY,
  item_id BLOB NOT NULL,
  type TINYINT NOT NULL,

  scheduling_priority UNSIGNED INTEGER NOT NULL,
  scheduling_timestamp INTEGER NOT NULL,
  scheduling_state TINYINT NOT NULL,
  scheduling_state_conditions SMALLINT NOT NULL,
  scheduling_state_continuation BLOB NULL,
  reason INT NOT NULL,

  pending_scheduling_priority UNSIGNED INTEGER NOT NULL DEFAULT 0,
  pending_scheduling_timestamp INTEGER NOT NULL DEFAULT 9223372036854775807,
  pending_reason INT NOT NULL DEFAULT 0
);
CREATE INDEX FP_item_jobs_item ON FP_item_jobs(item_id);
CREATE UNIQUE INDEX FP_item_jobs_type ON FP_item_jobs(item_id, type);
CREATE INDEX FP_item_jobs_state ON FP_item_jobs(scheduling_state);
CREATE INDEX FP_item_jobs__type__state ON FP_item_jobs(type, scheduling_state);
CREATE INDEX FP_item_jobs_state_type__scheduling_ordering
    ON FP_item_jobs(scheduling_state, type, scheduling_priority DESC, scheduling_timestamp);
CREATE TABLE FP_throttle (
  kind TINYINT NOT NULL,
  item_id BLOB NULL,
  job_type INTEGER NULL,

  state TINYINT NOT NULL,
  priority UNSIGNED INT NOT NULL,
  retry_count SMALLINT NOT NULL,
  next_retry_date INTEGER NOT NULL,
  last_error_date INTEGER NOT NULL,
  last_error BLOB NULL,
  domain_wide_error INT NOT NULL
, domain_wide_error_category TEXT NULL);
CREATE UNIQUE INDEX FP_throttle_per_job
    ON FP_throttle(kind, item_id, job_type);
CREATE INDEX FP_throttle_id__kind__job_type__ordering
    ON FP_throttle(item_id, kind, job_type);
CREATE TABLE FS_snapshot (
  id INT PRIMARY KEY,
  parent_id INT NOT NULL,
  filename TEXT NOT NULL,

  vfs_fileid INT NOT NULL,
vfs_generationid INT NOT NULL,
  
  snapshot_version UNSIGNED INT NOT NULL DEFAULT 0,

  metadata_kind TINYINT NOT NULL,
  metadata_is_dataless BOOL NOT NULL,
  metadata_is_package BOOL NOT NULL,
  metadata_size UNSIGNED BIG INT NOT NULL,
  metadata_posix_permissions SMALLINT NOT NULL,
  metadata_creation_date BIGINT NULL,
  metadata_content_modification_date BIGINT NULL,
  metadata_last_used_date BIGINT NULL,
  metadata_tag_data BLOB NULL,
  metadata_favorite_rank BIGINT UNSIGNED NULL,
  metadata_is_hidden BOOL NOT NULL,
  metadata_extension_hidden BOOL NOT NULL,
  metadata_child_item_count INT NULL,
  metadata_extended_attributes BLOB NULL,
  metadata_is_locked BOOL NOT NULL,
  metadata_physical_size UNSIGNED BIG INT NULL,
  metadata_is_evictable BOOL NOT NULL,
  metadata_is_pinned BOOL NOT NULL,
  metadata_is_in_pinned_folder BOOL NOT NULL,
  metadata_before_bounce_filename TEXT DEFAULT NULL,
  metadata_quarantine_blob BLOB NULL,
  metadata_is_syncroot BOOL NOT NULL,

  captured_content BLOB NULL,

  recursive_dataless_count UNSIGNED INT NOT NULL DEFAULT 0,
recursive_non_evictable_count UNSIGNED INT NOT NULL DEFAULT 0
, metadata_is_ignoreroot BOOL NOT NULL DEFAULT 0, metadata_closest_syncroot UNSIGNED INT NOT NULL DEFAULT 0, metadata_os_type UNSIGNED INT DEFAULT NULL, recursive_evictable_count UNSIGNED INT NOT NULL DEFAULT 0, metadata_link_count UNSIGNED INT, decoration_content_policy UNSIGNED INT NOT NULL DEFAULT 0, decoration_inherited_content_policy UNSIGNED INT NOT NULL DEFAULT 0, metadata_collaboration_identifier TEXT NULL, metadata_is_detached_root BOOL NOT NULL DEFAULT 0, recursive_dataless_with_clone_count UNSIGNED INT NOT NULL DEFAULT 0);
CREATE INDEX FS_snapshot_vfs_fileid_idx ON FS_snapshot(vfs_fileid);
CREATE INDEX FS_snapshot_parent_id_idx ON FS_snapshot(parent_id);
CREATE INDEX FS_snapshot_parent_id__filename_idx
    ON FS_snapshot(parent_id, filename  COLLATE NOCASE);
CREATE INDEX FS_snapshot_materialize_children ON FS_snapshot(parent_id, metadata_is_dataless, metadata_kind);
CREATE TABLE FP_snapshot (
  id BLOB PRIMARY KEY,
  parent_id BLOB NOT NULL,
  filename TEXT NOT NULL,

  content_version BLOB NOT NULL,
  structural_version BLOB NOT NULL,
  snapshot_version UNSIGNED INT NOT NULL DEFAULT 0,

  metadata_kind TINYINT NOT NULL,
  metadata_is_dataless BOOL NOT NULL,
  metadata_is_package BOOL NOT NULL,
  metadata_size UNSIGNED BIG INT NOT NULL,
  metadata_posix_permissions SMALLINT NOT NULL,
  metadata_creation_date BIGINT NULL,
  metadata_content_modification_date BIGINT NULL,
  metadata_last_used_date BIGINT NULL,
  metadata_tag_data BLOB NULL,
  metadata_favorite_rank BIGINT UNSIGNED NULL,
  metadata_is_hidden BOOL NOT NULL,
  metadata_extension_hidden BOOL NOT NULL,
  metadata_child_item_count INT NULL,
  metadata_extended_attributes BLOB NULL,
  metadata_is_locked BOOL NOT NULL,
  metadata_physical_size UNSIGNED BIG INT NULL,
  metadata_is_evictable BOOL NOT NULL,
  metadata_is_pinned BOOL NOT NULL,
  metadata_is_in_pinned_folder BOOL NOT NULL,
  metadata_before_bounce_filename TEXT DEFAULT NULL,
  metadata_quarantine_blob BLOB NULL,
  metadata_is_syncroot BOOL NOT NULL,

  captured_content BLOB NULL,

  -- Allowed operations on the item
decoration_capabilities INT,

-- Transfer status
decoration_is_uploading BOOL NOT NULL,
decoration_is_uploaded BOOL NOT NULL,
decoration_uploading_error BLOB NULL,
decoration_downloading_error BLOB NULL,
decoration_is_excluded_from_sync BOOL NOT NULL,

-- Sharing
decoration_is_shared BOOL NOT NULL,
decoration_is_top_level_shared_item BOOL NOT NULL,
decoration_is_shared_by_current_user BOOL NOT NULL,
decoration_preformatted_owner_name TEXT NULL,
decoration_preformatted_most_recent_editor_name TEXT NULL,
decoration_last_edited_by_current_user BOOL NOT NULL,
decoration_sharing_permissions TEXT NULL,

-- App libraries
decoration_is_container BOOL NOT NULL,
decoration_is_container_pristine BOOL NOT NULL,
decoration_app_container_bundle_identifier TEXT NULL,
decoration_cloud_container_identifier TEXT NULL,
decoration_container_display_name TEXT NULL,

-- Other
decoration_display_name TEXT NULL,
decoration_has_unresolved_conflicts BOOL NOT NULL,

-- Free-form data
decoration_item_decoration BLOB NULL,
decoration_user_info BLOB NULL
, metadata_is_ignoreroot BOOL NOT NULL DEFAULT 0, metadata_closest_syncroot UNSIGNED INT NOT NULL DEFAULT 0, decoration_inherited_user_info BLOB NULL, metadata_os_type UNSIGNED INT DEFAULT NULL, recursive_disallow_deletion_count UNSIGNED INT NOT NULL DEFAULT 0, recursive_disallow_exclusion_count UNSIGNED INT NOT NULL DEFAULT 0, metadata_collaboration_identifier TEXT NULL, decoration_content_policy UNSIGNED INT NOT NULL DEFAULT 0, decoration_inherited_content_policy UNSIGNED INT NOT NULL DEFAULT 0, decoration_conflicting_versions BLOB, decoration_last_editor_device_name TEXT, metadata_is_detached_root BOOL NOT NULL DEFAULT 0, decoration_namespace_policy UNSIGNED INT NOT NULL DEFAULT 0, decoration_inherited_namespace_policy UNSIGNED INT NOT NULL DEFAULT 0);
CREATE INDEX FP_snapshot_parent_id_idx ON FP_snapshot(parent_id);
CREATE INDEX FP_snapshot_parent_id__filename_idx
    ON FP_snapshot(parent_id, filename  COLLATE NOCASE);
CREATE TABLE reconciliation_table (
  fs_id INT NULL UNIQUE,
  fs_deletion_status TINYINT NOT NULL,
  fs_updated_fields SMALLINT NOT NULL,
  fs_materialization_status TINYINT NULL,
  fs_vfs_fileid INT NULL,
fs_vfs_generationid INT NULL,
fs_content_size INT NULL,
  fs_structural_parent_id INT NULL,
fs_structural_filename TEXT NULL,
  fs_content_status TINYINT NOT NULL,
  fs_was_dataless_before_disk_import BOOL NOT NULL,
  fs_disk_import_status TINYINT NULL,
  fs_captured_content_file_id UNSIGNED INT NULL,
  fs_captured_content_test_content BLOB NULL,
  fs_scheduling_state TINYINT NOT NULL,
  fs_scheduling_state_conditions SMALLINT NOT NULL,

  fp_id BLOB NULL UNIQUE,
  fp_deletion_status TINYINT NOT NULL,
  fp_updated_fields SMALLINT NOT NULL,
  fp_materialization_status TINYINT NULL,
  fp_content_version BLOB NULL,
  fp_structural_version BLOB NULL,
  fp_content_status TINYINT NOT NULL,
  fp_was_dataless_before_disk_import BOOL NOT NULL,
  fp_disk_import_status TINYINT NULL,
  fp_captured_content_file_id UNSIGNED INT NULL,
  fp_captured_content_test_content BLOB NULL,
  fp_scheduling_state TINYINT NOT NULL,
  fp_scheduling_state_conditions SMALLINT NOT NULL,

  kind TINYINT,
  colliding_id BLOB NULL,
  scheduling_priority UNSIGNED INTEGER NOT NULL,
  scheduling_timestamp INTEGER NOT NULL,
  item_is_flocked BOOL,

  -- In order to be able to enumerate changes in the list of items that are
  -- materialized on disk, we track the items from the reconciliation table
  -- for which the children status (or has been) of interest.
  --
  -- In order to allow the change-based enumeration, we use an auto-incremented
  -- integer and assign its value to items for which the children monitoring
  -- has changed. This is done in two places:
  --  - in reconciliation_table for items that are still live and reconciled
  --  - in the new tombstone_table for delete items
  enumeration_anchor INT NULL,

  -- Update the enumeration on an item by keeping track of the last known
  -- change for that item on disk or on the FP
  last_change INT NULL
, fs_domain_version UNSIGNED INT NOT NULL DEFAULT 0, fp_captured_content_location INT NULL, fp_captured_content_length INT NULL, fs_captured_content_location INT NULL, fs_captured_content_length INT NULL, is_pending UNSIGNED INT NOT NULL DEFAULT 0, conflicting_versions_in_genstore BOOL NOT NULL DEFAULT 0, fs_captured_content_flags UNSIGNED INT, fp_captured_content_flags UNSIGNED INT, speculative_fulfilled BOOL NOT NULL DEFAULT 0, fp_captured_content_gen_count INT NULL, fs_captured_content_gen_count INT NULL, last_content_change INT64 NOT NULL DEFAULT 9223372036854775807, donation_status TINYINT NOT NULL DEFAULT 0);
CREATE INDEX reconciliation_fp_scheduling_state ON reconciliation_table(fp_scheduling_state);
CREATE INDEX reconciliation__fp_scheduling_state__fs_id ON reconciliation_table(fp_scheduling_state, fs_id);
CREATE INDEX reconciliation__fp_scheduling_state__fp_id ON reconciliation_table(fp_scheduling_state, fp_id);
CREATE INDEX reconciliation_table_last_change ON reconciliation_table(last_change);
CREATE INDEX reconciliation_fs_disk_import_status__fs_id ON reconciliation_table(fs_disk_import_status, fs_id);
CREATE INDEX reconciliation_fs_disk_import_status__fp_id ON reconciliation_table(fs_disk_import_status, fp_id);
CREATE TABLE engine_state (
  rowid INTEGER PRIMARY KEY CHECK (rowid = 0),

  db_uuid              BLOB NOT NULL,
  db_bugfix_revision   UNSIGNED INT NOT NULL,

  fs_stream_uuid       BLOB DEFAULT NULL,
  fs_stream_event_id   INT DEFAULT NULL,
  fp_stream_sync_token BLOB DEFAULT NULL
, domain_version UNSIGNED INT NOT NULL DEFAULT 0, feature_flags UNSIGNED INT NOT NULL DEFAULT 0, scheduling_state UNSIGNED INT NOT NULL DEFAULT 0, error_generation INT NOT NULL DEFAULT 0);
CREATE TABLE history (
  timestamp INT NOT NULL,
  os_version TEXT NOT NULL,
  db_version INT NOT NULL,
  db_revision INT NOT NULL,
  fs_version TEXT NOT NULL,
  fp_version TEXT NOT NULL
, reason TEXT NULL);
CREATE TRIGGER "background_download/fs_snapshot/delete"
 AFTER DELETE ON fs_snapshot
BEGIN
  DELETE FROM background_downloader
   WHERE id = old.id;
END;
CREATE TABLE "tombstone_table" (
  fs_id INT NULL UNIQUE,
  fp_id BLOB NULL UNIQUE,
  enumeration_anchor INT NULL,
  last_change INT NULL
);
CREATE INDEX tombstone_table_asc ON tombstone_table(last_change ASC, fs_id, fp_id);
CREATE INDEX reconciliation_pending_set
          ON reconciliation_table(fp_id, fs_scheduling_state, fp_scheduling_state,
                                  scheduling_timestamp ASC, fp_updated_fields, fs_updated_fields,
                                  fp_deletion_status, fs_deletion_status, fs_id,
                                  fp_scheduling_state_conditions);
CREATE INDEX FS_item_jobs__scheduling_state__scheduling_state_conditions__pending_scheduling_timestamp
          ON FS_item_jobs(scheduling_state, scheduling_state_conditions, pending_scheduling_timestamp);
CREATE INDEX FP_item_jobs__scheduling_state__scheduling_state_conditions__pending_scheduling_timestamp
          ON FP_item_jobs(scheduling_state, scheduling_state_conditions, pending_scheduling_timestamp);
CREATE INDEX FS_snapshot_parent_id__id__syncroot ON FS_snapshot(id, vfs_fileid, parent_id, metadata_is_syncroot);
CREATE VIEW enumeration_view (anchor)
    AS SELECT IFNULL(MAX(anchor), 0)
         FROM (SELECT MAX(enumeration_anchor) as anchor
                 FROM reconciliation_table
                UNION ALL
               SELECT MAX(enumeration_anchor) as anchor
                 FROM tombstone_table)
/* enumeration_view(anchor) */;
CREATE TRIGGER "materialized_set/reconciliation_table/insert"
 AFTER INSERT ON reconciliation_table
BEGIN
  -- Mark the item has updated if we are interested in its children, otherwise
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE rowID = new.rowID
     AND EXISTS (SELECT id FROM fs_snapshot WHERE id = new.fs_id AND metadata_is_dataless = 0);

  -- Delete the entry from the tombstone table if the fp_id is present
  -- in the reconciliation table. If the the item was actually present
  -- in the tombstone, a followup trigger will be called to move
  -- the anchor from the tombstone table to the reconciliation table
  -- Must be executed after the previous update to preserve the previous anchor
  -- in the computation of the enumeration_view
  DELETE FROM tombstone_table
   WHERE (fp_id = new.fp_id OR fs_id = new.fs_id);
END;
CREATE TRIGGER "materialized_set/reconciliation_table/bind_fp_id"
 AFTER UPDATE OF fp_id ON reconciliation_table
  WHEN new.fp_id IS NOT NULL
BEGIN
  -- Mark the item has updated if we lost the binding and were previously dataless
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE rowID = new.rowID
     AND EXISTS (SELECT id FROM fs_snapshot WHERE id = new.fs_id AND metadata_is_dataless = 0);

  -- Delete the entry from the tombstone table if the fp_id is present
  -- in the reconciliation table. If the the item was actually present
  -- in the tombstone, a followup trigger will be called to move
  -- the anchor from the tombstone table to the reconciliation table
  -- Must be executed after the previous update to preserve the previous anchor
  -- in the computation of the enumeration_view
  DELETE FROM tombstone_table
   WHERE fp_id = new.fp_id;
END;
CREATE TRIGGER "materialized_set/reconciliation_table/bind_fs_id"
 AFTER UPDATE OF fs_id ON reconciliation_table
  WHEN new.fs_id IS NOT NULL
BEGIN
  -- Mark the item has updated if we lost the binding and were previously dataless
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE rowID = new.rowID
     AND EXISTS (SELECT id FROM fs_snapshot WHERE id = new.fs_id AND metadata_is_dataless = 0);

  -- Delete the entry from the tombstone table if the fs_id is present
  -- in the reconciliation table. If the the item was actually present
  -- in the tombstone, a followup trigger will be called to move
  -- the anchor from the tombstone table to the reconciliation table
  -- Must be executed after the previous update to preserve the previous anchor
  -- in the computation of the enumeration_view
  DELETE FROM tombstone_table
   WHERE fs_id = new.fs_id;
END;
CREATE TRIGGER "materialized_set/reconciliation_table/unbind_fp_id"
 AFTER UPDATE OF fp_id ON reconciliation_table
  WHEN old.fp_id IS NOT NULL AND (new.fp_id IS NULL OR old.fp_id != new.fp_id)
BEGIN
  -- Add the entry in tombstone table. Propagate the anchor from the reconciliation table
  -- if the item was monitored at the time of removal
  INSERT INTO tombstone_table (fs_id, fp_id, enumeration_anchor, last_change)
       VALUES (NULL, old.fp_id,
               CASE
                   WHEN old.enumeration_anchor IS NULL THEN NULL
                   WHEN EXISTS (SELECT id FROM fs_snapshot WHERE id = old.fs_id AND metadata_is_dataless = 0)
                   THEN NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
                   ELSE old.enumeration_anchor
               END,
               PROPAGATION_DATE_CHANGED(0, NULL));

  -- Clear the enumeration anchor in the reconciliation table
  -- Must be executed after the previous update to preserve the previous anchor
  -- in the computation of the enumeration_view
  UPDATE reconciliation_table
     SET enumeration_anchor = NULL
   WHERE rowID = old.rowID;
END;
CREATE TRIGGER "materialized_set/reconciliation_table/unbind_fs_id"
 AFTER UPDATE OF fs_id ON reconciliation_table
  WHEN old.fs_id IS NOT NULL AND (new.fs_id IS NULL OR old.fs_id != new.fs_id)
BEGIN
  -- Add the entry in tombstone table. Propagate the anchor from the reconciliation table
  -- if the item was monitored at the time of removal
  INSERT INTO tombstone_table (fs_id, fp_id, enumeration_anchor, last_change)
       VALUES (old.fs_id, NULL, NULL, PROPAGATION_DATE_CHANGED(0, NULL));

  -- Update the anchor for the corresponding item
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE rowID = old.rowID AND old.enumeration_anchor IS NOT NULL;
END;
CREATE TRIGGER "materialized_set/reconciliation_table/remove_item_fp_id"
 AFTER DELETE ON reconciliation_table
  WHEN old.fp_id IS NOT NULL
BEGIN
  -- Add the entry in tombstone table. Propagate the anchor from the reconciliation table
  -- if the item was monitored at the time of removal
  INSERT INTO tombstone_table (fs_id, fp_id, enumeration_anchor, last_change)
       VALUES (NULL, old.fp_id,
               CASE
                   WHEN old.enumeration_anchor IS NULL THEN NULL
                   WHEN EXISTS (SELECT id FROM fs_snapshot WHERE id = old.fs_id AND metadata_is_dataless = 0)
                   THEN NEXT_ANCHOR(MAX((SELECT anchor FROM enumeration_view), old.enumeration_anchor))
                   ELSE old.enumeration_anchor
               END,
               PROPAGATION_DATE_CHANGED(0, NULL));
END;
CREATE TRIGGER "materialized_set/reconciliation_table/remove_item_fs_id"
 AFTER DELETE ON reconciliation_table
  WHEN old.fs_id IS NOT NULL
BEGIN
  INSERT INTO tombstone_table (fs_id, fp_id, enumeration_anchor, last_change)
       VALUES (old.fs_id, NULL, NULL, PROPAGATION_DATE_CHANGED(0, NULL));
END;
CREATE TRIGGER "materialized_set/tombstone_table/garbage_collect"
 AFTER UPDATE OF enumeration_anchor, last_change ON tombstone_table
  WHEN new.enumeration_anchor IS NULL AND new.last_change IS NULL
BEGIN
  DELETE FROM tombstone_table
   WHERE rowID = new.rowID;
END;
CREATE TRIGGER "materialized_set/fs_snapshot/metadata_is_dataless"
 AFTER UPDATE OF metadata_is_dataless ON fs_snapshot
  WHEN old.metadata_is_dataless != new.metadata_is_dataless
BEGIN
  -- Mark the item as updated in the reconciliation table if present
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE fs_id = new.id AND fp_id IS NOT NULL;
END;
CREATE TRIGGER "materialized_set/fs_snapshot/insert"
 AFTER INSERT ON fs_snapshot
  WHEN new.metadata_is_dataless = 0
BEGIN
  -- Mark the item as updated in the reconciliation table if present
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE fs_id = new.id AND fp_id IS NOT NULL;
END;
CREATE TRIGGER "materialized_set/fs_snapshot/delete"
  AFTER DELETE ON fs_snapshot
  WHEN old.metadata_is_dataless = 0
BEGIN
  -- Mark the item as updated in the reconciliation table if present
  UPDATE reconciliation_table
     SET enumeration_anchor = NEXT_ANCHOR((SELECT anchor FROM enumeration_view))
   WHERE fs_id = old.id AND fp_id IS NOT NULL;
END;
CREATE TRIGGER "materialized_set/tombstone_table/remove_entry"
 AFTER DELETE ON tombstone_table
  WHEN old.enumeration_anchor IS NOT NULL
BEGIN
  UPDATE reconciliation_table
     SET enumeration_anchor = MAX(IFNULL(enumeration_anchor, 0), old.enumeration_anchor)
   WHERE fp_id = old.fp_id;
END;
CREATE INDEX jobs_global_progress_fp ON jobs(side, source_item_id, type, diffs)
       WHERE side == 0;
CREATE INDEX reconciliation_global_progress_fs ON reconciliation_table(kind, fs_id)
       WHERE fs_updated_fields & 8;
CREATE INDEX reconciliation_global_progress_fp ON reconciliation_table(kind, fp_id)
       WHERE fp_updated_fields & 8 AND fp_content_status IN (3, 1, 2);
CREATE INDEX reconciliation_global_progress_materialize ON reconciliation_table(fs_materialization_status, kind);
CREATE TRIGGER "hierarchical_user_info/FP_snapshot/entry_update"
 AFTER UPDATE OF decoration_user_info, parent_id ON FP_snapshot
  WHEN new.metadata_kind == 1
BEGIN
  UPDATE FP_snapshot
     SET decoration_inherited_user_info = NULL
   WHERE rowID = new.rowID
     AND +decoration_inherited_user_info IS NOT NULL;
END;
CREATE TRIGGER "hierarchical_user_info/FP_snapshot/recursive_invalidation"
 AFTER UPDATE OF decoration_inherited_user_info ON FP_snapshot
  WHEN new.decoration_inherited_user_info IS NULL AND new.metadata_kind == 1
BEGIN
  UPDATE FP_snapshot
     SET decoration_inherited_user_info = NULL
   WHERE parent_id = new.id AND id != new.id
     AND +metadata_kind == 1
     AND +decoration_inherited_user_info IS NOT NULL;

  -- Update the last change date
  SELECT PROPAGATION_DATE_CHANGED(2, new.id);
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/insert"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_is_dataless != 0
BEGIN
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count + 1
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/insert_parent"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count + IFNULL((SELECT SUM(recursive_dataless_count)
                                       FROM FS_snapshot
                                      WHERE parent_id = new.id AND id != new.id),
                                    0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/delete"
  AFTER DELETE ON FS_snapshot
BEGIN
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count - old.recursive_dataless_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/local_update"
  AFTER UPDATE OF metadata_is_dataless ON FS_snapshot
          WHEN (old.metadata_is_dataless != 0) != (new.metadata_is_dataless != 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FS_snapshot
     SET recursive_dataless_count = CASE WHEN new.metadata_is_dataless != 0 THEN recursive_dataless_count + 1
                        ELSE recursive_dataless_count - 1
                        END
   WHERE id = new.id AND (new.metadata_is_dataless != 0) != (old.metadata_is_dataless != 0);
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/recursive_update"
  AFTER UPDATE OF recursive_dataless_count ON FS_snapshot
          WHEN old.recursive_dataless_count != new.recursive_dataless_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count - old.recursive_dataless_count + new.recursive_dataless_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FS_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FS_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_dataless_count/FS_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FS_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count - new.recursive_dataless_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FS_snapshot
     SET recursive_dataless_count = recursive_dataless_count + new.recursive_dataless_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/insert"
  AFTER INSERT ON FP_snapshot
          WHEN (new.decoration_capabilities & 32) = 0
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count + 1
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/insert_parent"
  AFTER INSERT ON FP_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count + IFNULL((SELECT SUM(recursive_disallow_deletion_count)
                                       FROM FP_snapshot
                                      WHERE parent_id = new.id AND id != new.id),
                                    0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/delete"
  AFTER DELETE ON FP_snapshot
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count - old.recursive_disallow_deletion_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/local_update"
  AFTER UPDATE OF decoration_capabilities ON FP_snapshot
          WHEN ((old.decoration_capabilities & 32) = 0) != ((new.decoration_capabilities & 32) = 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = CASE WHEN (new.decoration_capabilities & 32) = 0 THEN recursive_disallow_deletion_count + 1
                        ELSE recursive_disallow_deletion_count - 1
                        END
   WHERE id = new.id AND ((new.decoration_capabilities & 32) = 0) != ((old.decoration_capabilities & 32) = 0);
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/recursive_update"
  AFTER UPDATE OF recursive_disallow_deletion_count ON FP_snapshot
          WHEN old.recursive_disallow_deletion_count != new.recursive_disallow_deletion_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count - old.recursive_disallow_deletion_count + new.recursive_disallow_deletion_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FP_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FP_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_disallow_deletion_count/FP_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FP_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count - new.recursive_disallow_deletion_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FP_snapshot
     SET recursive_disallow_deletion_count = recursive_disallow_deletion_count + new.recursive_disallow_deletion_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/insert"
  AFTER INSERT ON FP_snapshot
          WHEN (new.decoration_capabilities & 128) = 0
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count + 1
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/insert_parent"
  AFTER INSERT ON FP_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count + IFNULL((SELECT SUM(recursive_disallow_exclusion_count)
                                       FROM FP_snapshot
                                      WHERE parent_id = new.id AND id != new.id),
                                    0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/delete"
  AFTER DELETE ON FP_snapshot
BEGIN
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count - old.recursive_disallow_exclusion_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/local_update"
  AFTER UPDATE OF decoration_capabilities ON FP_snapshot
          WHEN ((old.decoration_capabilities & 128) = 0) != ((new.decoration_capabilities & 128) = 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = CASE WHEN (new.decoration_capabilities & 128) = 0 THEN recursive_disallow_exclusion_count + 1
                        ELSE recursive_disallow_exclusion_count - 1
                        END
   WHERE id = new.id AND ((new.decoration_capabilities & 128) = 0) != ((old.decoration_capabilities & 128) = 0);
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/recursive_update"
  AFTER UPDATE OF recursive_disallow_exclusion_count ON FP_snapshot
          WHEN old.recursive_disallow_exclusion_count != new.recursive_disallow_exclusion_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count - old.recursive_disallow_exclusion_count + new.recursive_disallow_exclusion_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FP_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FP_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_disallow_exclusion_count/FP_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FP_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count - new.recursive_disallow_exclusion_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FP_snapshot
     SET recursive_disallow_exclusion_count = recursive_disallow_exclusion_count + new.recursive_disallow_exclusion_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE INDEX recursive_deletion_root ON reconciliation_table(fs_deletion_status)
 WHERE fs_deletion_status & 34 = 2;
CREATE TABLE "background_downloader" (
          id INT INT NOT NULL,
          extent_location INT DEFAULT NULL,
          extent_length INT DEFAULT NULL,
          scheduling_timestamp INT NOT NULL,
          state TINYINT NOT NULL,
          reason INT NOT NULL,
          CONSTRAINT PK_background_download PRIMARY KEY (id, extent_location, extent_length)
);
CREATE INDEX background_downloader__state__scheduling_timestamp
    ON background_downloader(state, scheduling_timestamp);
CREATE TRIGGER "background_download/purge"
 AFTER UPDATE ON background_downloader
  WHEN new.reason = 0 AND new.state != 1
BEGIN
  DELETE FROM background_downloader
   WHERE (id = new.id
      AND extent_location IS old.extent_location
      AND extent_length IS old.extent_length);
END;
CREATE INDEX reconciliation_is_pending ON reconciliation_table(is_pending);
CREATE INDEX reconciliation_table__item_is_flocked ON reconciliation_table(item_is_flocked);
CREATE INDEX FP_snapshot_uploading_errors
          ON FP_snapshot(decoration_is_uploaded, decoration_uploading_error, id)
            WHERE decoration_is_uploaded == 0 AND decoration_uploading_error IS NOT NULL;
CREATE INDEX background_downloader__reason_speculativeSet
          ON background_downloader(reason)
       WHERE (reason & 64) != 0;
CREATE TRIGGER "background_downloader/speculative_downloads/insert"
 AFTER INSERT ON background_downloader
 WHEN new.reason & 64
 AND new.state = 0
BEGIN
 SELECT PENDING_BACKGROUND_DOWNLOADS_CHANGED(2);
END;
CREATE TRIGGER "background_downloader/speculative_downloads/update"
 AFTER UPDATE OF state, reason ON background_downloader
 WHEN (new.reason & 64
        OR old.reason & 64)
 AND (new.state = 0
      OR old.state = 0)
BEGIN
 SELECT PENDING_BACKGROUND_DOWNLOADS_CHANGED(2);
END;
CREATE TRIGGER "background_downloader/speculative_downloads/delete"
 AFTER DELETE ON background_downloader
 WHEN old.reason & 64
 AND old.state = 0
BEGIN
 SELECT PENDING_BACKGROUND_DOWNLOADS_CHANGED(2);
END;
CREATE INDEX reconciliation_fs_id_old_version_clone
ON reconciliation_table(fs_captured_content_file_id, fs_id);
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/insert"
  AFTER INSERT ON FS_snapshot
          WHEN (new.metadata_is_evictable & 65535) = 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0
BEGIN
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count + 1
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/insert_parent"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count + IFNULL((SELECT SUM(recursive_non_evictable_count)
                                       FROM FS_snapshot
                                      WHERE parent_id = new.id AND id != new.id),
                                    0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/delete"
  AFTER DELETE ON FS_snapshot
BEGIN
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count - old.recursive_non_evictable_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/local_update"
  AFTER UPDATE OF metadata_is_evictable, metadata_is_dataless ON FS_snapshot
          WHEN ((old.metadata_is_evictable & 65535) = 0
 AND old.metadata_is_dataless = 0 AND old.metadata_kind = 0) != ((new.metadata_is_evictable & 65535) = 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = CASE WHEN (new.metadata_is_evictable & 65535) = 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0 THEN recursive_non_evictable_count + 1
                        ELSE recursive_non_evictable_count - 1
                        END
   WHERE id = new.id AND ((new.metadata_is_evictable & 65535) = 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0) != ((old.metadata_is_evictable & 65535) = 0
 AND old.metadata_is_dataless = 0 AND old.metadata_kind = 0);
END;
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/recursive_update"
  AFTER UPDATE OF recursive_non_evictable_count ON FS_snapshot
          WHEN old.recursive_non_evictable_count != new.recursive_non_evictable_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count - old.recursive_non_evictable_count + new.recursive_non_evictable_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FS_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FS_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_non_evictable_count/FS_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FS_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count - new.recursive_non_evictable_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FS_snapshot
     SET recursive_non_evictable_count = recursive_non_evictable_count + new.recursive_non_evictable_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/insert"
  AFTER INSERT ON FS_snapshot
          WHEN (new.metadata_is_evictable & 65535) != 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0
BEGIN
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count + 1
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/insert_parent"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count + IFNULL((SELECT SUM(recursive_evictable_count)
                                       FROM FS_snapshot
                                      WHERE parent_id = new.id AND id != new.id),
                                    0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/delete"
  AFTER DELETE ON FS_snapshot
BEGIN
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count - old.recursive_evictable_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/local_update"
  AFTER UPDATE OF metadata_is_evictable, metadata_is_dataless ON FS_snapshot
          WHEN ((old.metadata_is_evictable & 65535) != 0
 AND old.metadata_is_dataless = 0 AND old.metadata_kind = 0) != ((new.metadata_is_evictable & 65535) != 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FS_snapshot
     SET recursive_evictable_count = CASE WHEN (new.metadata_is_evictable & 65535) != 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0 THEN recursive_evictable_count + 1
                        ELSE recursive_evictable_count - 1
                        END
   WHERE id = new.id AND ((new.metadata_is_evictable & 65535) != 0
 AND new.metadata_is_dataless = 0 AND new.metadata_kind = 0) != ((old.metadata_is_evictable & 65535) != 0
 AND old.metadata_is_dataless = 0 AND old.metadata_kind = 0);
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/recursive_update"
  AFTER UPDATE OF recursive_evictable_count ON FS_snapshot
          WHEN old.recursive_evictable_count != new.recursive_evictable_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count - old.recursive_evictable_count + new.recursive_evictable_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FS_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FS_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_evictable_count/FS_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FS_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count - new.recursive_evictable_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FS_snapshot
     SET recursive_evictable_count = recursive_evictable_count + new.recursive_evictable_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE TRIGGER "last_change/reconciliation_table/propagation_changes"
 AFTER UPDATE OF fs_deletion_status, fs_deletion_status, fs_scheduling_state,
                 fp_updated_fields, fp_deletion_status, fp_content_status, fp_scheduling_state
              ON reconciliation_table
  WHEN new.fs_updated_fields != old.fs_updated_fields
       OR new.fs_deletion_status & 1 != old.fs_deletion_status & 1
       OR new.fp_updated_fields != old.fp_updated_fields
       OR new.fp_deletion_status & 1 != old.fp_deletion_status & 1
       OR new.fp_content_status != old.fp_content_status
       OR new.fs_scheduling_state != old.fs_scheduling_state
       OR new.fp_scheduling_state != old.fp_scheduling_state
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(0, fs_id)
   WHERE rowID = new.rowID;
END;
CREATE TRIGGER "last_change/fs_snapshot/recursive_dataless_change"
  AFTER UPDATE OF recursive_dataless_count ON fs_snapshot
          WHEN new.recursive_dataless_count != old.recursive_dataless_count
           AND (new.recursive_dataless_count == 0 OR old.recursive_dataless_count == 0)
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(kind = 1, fs_id)
   WHERE fs_id = new.id;
END;
CREATE TRIGGER "last_change/fs_snapshot/recursive_dataless_w_clone_change"
  AFTER UPDATE OF recursive_dataless_with_clone_count ON fs_snapshot
          WHEN new.recursive_dataless_with_clone_count != old.recursive_dataless_with_clone_count
           AND (new.recursive_dataless_with_clone_count == 0 OR old.recursive_dataless_with_clone_count == 0)
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(kind = 1, fs_id)
   WHERE fs_id = new.id;
END;
CREATE TRIGGER "last_change/fs_snapshot/recursive_evictable_change"
  AFTER UPDATE OF recursive_evictable_count ON fs_snapshot
          WHEN new.recursive_evictable_count != old.recursive_evictable_count
           AND (new.recursive_evictable_count == 0 OR old.recursive_evictable_count == 0)
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(kind = 1, fs_id)
   WHERE fs_id = new.id;
END;
CREATE TRIGGER "last_change/fp_snapshot/recursive_capabilities_change"
  AFTER UPDATE OF recursive_disallow_deletion_count, recursive_disallow_exclusion_count ON fp_snapshot
          WHEN (new.recursive_disallow_deletion_count != old.recursive_disallow_deletion_count
                AND (new.recursive_disallow_deletion_count == 0 OR old.recursive_disallow_deletion_count == 0))
            OR (new.recursive_disallow_exclusion_count != old.recursive_disallow_exclusion_count
                AND (new.recursive_disallow_exclusion_count == 0 OR old.recursive_disallow_exclusion_count == 0))
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(CASE WHEN kind = 1 THEN 2 ELSE 0 END, fp_id)
   WHERE fp_id = new.id;
END;
CREATE TRIGGER "last_change/fp_snapshot/decoration_change"
  AFTER UPDATE ON fp_snapshot
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(0, fs_id)
   WHERE fp_id = new.id;
END;
CREATE TRIGGER "last_change/reconciliation_table/creation"
  AFTER INSERT ON reconciliation_table
BEGIN
  -- Update the last change date
  UPDATE reconciliation_table
     SET last_change = PROPAGATION_DATE_CHANGED(0, new.fs_id)
   WHERE rowID = new.rowID;
END;
CREATE INDEX reconciliation_kind_last_change
ON reconciliation_table(kind, last_change);
CREATE INDEX reconciliation_kind_last_content_change
ON reconciliation_table(kind, last_content_change);
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/insert"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_is_dataless != 0
BEGIN
  UPDATE FS_snapshot
   SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count +
                  CASE WHEN new.metadata_kind IN (0)
                  THEN IFNULL((SELECT 1
                               FROM reconciliation_table AS rt
                               WHERE rt.fs_id == new.id
                               AND rt.fs_captured_content_file_id IS NOT NULL),0)
                  ELSE 0
                  END
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/local_update"
  AFTER UPDATE OF metadata_is_dataless ON FS_snapshot
          WHEN (old.metadata_is_dataless != 0) != (new.metadata_is_dataless != 0)
BEGIN
  -- Update the recursive param for the current item
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = CASE WHEN new.metadata_kind IN (0)
                        THEN CASE WHEN new.metadata_is_dataless != 0
                                  THEN recursive_dataless_with_clone_count + IFNULL((SELECT 1
                                                         FROM reconciliation_table AS rt
                                                         WHERE rt.fs_id == new.id
                                                         AND rt.fs_captured_content_file_id IS NOT NULL), 0)
                                  ELSE recursive_dataless_with_clone_count - IFNULL((SELECT 1
                                                         FROM reconciliation_table AS rt
                                                         WHERE rt.fs_id == new.id
                                                         AND rt.fs_captured_content_file_id IS NOT NULL), 0)
                             END
                        ELSE recursive_dataless_with_clone_count
                   END
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/reconciliation_table/captured_content_update_document"
AFTER UPDATE OF fs_captured_content_file_id ON reconciliation_table
BEGIN
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = CASE WHEN new.fs_captured_content_file_id IS NOT NULL
                        THEN recursive_dataless_with_clone_count + 1
                        ELSE recursive_dataless_with_clone_count -1
                        END
   WHERE id = new.fs_id
   AND metadata_kind IN (0)
   AND metadata_is_dataless != 0;
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/delete"
  AFTER DELETE ON FS_snapshot
BEGIN
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count - old.recursive_dataless_with_clone_count
   WHERE id = old.parent_id;
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/recursive_update"
  AFTER UPDATE OF recursive_dataless_with_clone_count ON FS_snapshot
          WHEN old.recursive_dataless_with_clone_count != new.recursive_dataless_with_clone_count
BEGIN
  -- Update the count for the parent, supporting reparenting cases
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count - old.recursive_dataless_with_clone_count + new.recursive_dataless_with_clone_count
   WHERE id = old.parent_id
     AND NOT (old.id IN (WITH RECURSIVE parent_1(id) AS (
  SELECT rec_snap_1.parent_id
    FROM FS_snapshot AS rec_snap_1
   WHERE rec_snap_1.id = old.parent_id

   UNION

  SELECT rec_snap_1.parent_id
    FROM parent_1
   INNER JOIN FS_snapshot AS rec_snap_1 ON rec_snap_1.id = parent_1.id
   WHERE rec_snap_1.parent_id != rec_snap_1.id)
SELECT id
  FROM parent_1));
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/insert_parent"
  AFTER INSERT ON FS_snapshot
          WHEN new.metadata_kind = 1
BEGIN
  UPDATE FS_snapshot
   SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count + IFNULL((SELECT SUM(recursive_dataless_with_clone_count)
                                  FROM FS_snapshot
                                  WHERE parent_id = new.id AND id != new.id),
                                  0)
   WHERE id = new.id;
END;
CREATE TRIGGER "recursive_dataless_with_clone_count/FS_snapshot/recursive_update_reparent"
  AFTER UPDATE OF parent_id ON FS_snapshot
          WHEN old.parent_id != new.parent_id
BEGIN
  -- If the item was reparented, delete from the old parent
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count - new.recursive_dataless_with_clone_count
   WHERE id = old.parent_id AND id != new.id AND old.parent_id != new.parent_id;

  -- If the item was reparented, add to the new parent
  UPDATE FS_snapshot
     SET recursive_dataless_with_clone_count = recursive_dataless_with_clone_count + new.recursive_dataless_with_clone_count
   WHERE id = new.parent_id AND id != new.id AND old.parent_id != new.parent_id;
END;
CREATE INDEX reconciliation_content_indexable_non_user_evicted
ON reconciliation_table(last_content_change)
WHERE kind = 0
AND speculative_fulfilled & 4 = 0
AND speculative_fulfilled & 2 = 0;
CREATE INDEX reconciliation_materialized_set_opt
ON reconciliation_table(enumeration_anchor, fp_id, fp_content_status);
CREATE INDEX tombstone_materialized_set_opt
ON tombstone_table(enumeration_anchor, fp_id);
CREATE INDEX FS_snapshot_parent_id__id__ignore ON FS_snapshot(metadata_kind, metadata_is_dataless,
                                                                  id, parent_id, metadata_is_ignoreroot);
CREATE INDEX reconciliation_background_upload_simple
  ON reconciliation_table(
      fs_scheduling_state,
      fs_scheduling_state_conditions,
      scheduling_priority DESC,
      scheduling_timestamp,
      fs_id
  );
CREATE INDEX idx_reconciliation_eagerly_download_optimized
ON reconciliation_table(fs_disk_import_status)
WHERE fp_content_status IN (0, 1, 4)
  AND fs_disk_import_status IS NULL
  AND fs_id IS NOT NULL;
CREATE INDEX reconciliation_donation_status ON reconciliation_table(donation_status) WHERE donation_status = 1;
CREATE TRIGGER "donation_status/fp_snapshot/eligibility_change"
  AFTER UPDATE OF decoration_is_container, metadata_is_hidden, decoration_capabilities, parent_id ON fp_snapshot
  WHEN OLD.decoration_is_container != NEW.decoration_is_container
    OR OLD.metadata_is_hidden != NEW.metadata_is_hidden
    OR (OLD.decoration_capabilities & 33554432) IS NOT (NEW.decoration_capabilities & 33554432)
    OR OLD.parent_id != NEW.parent_id
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (reconciliation_table.fs_deletion_status & -17) != 0 THEN 0 ELSE IS_DONATABLE(NEW.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = NEW.parent_id
      AND NEW.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  NEW.metadata_is_hidden), NEW.decoration_capabilities, NEW.parent_id, NEW.id) END
   WHERE fp_id = NEW.id;
END;
CREATE TRIGGER "donation_status/reconciliation_table/fp_id_binding"
  AFTER UPDATE OF fp_id ON reconciliation_table
  WHEN NEW.fp_id IS NOT NULL AND (OLD.fp_id IS NULL OR OLD.fp_id != NEW.fp_id)
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (NEW.fs_deletion_status & -17) != 0 THEN 0 ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = NEW.fp_id),
  0) END
   WHERE rowID = NEW.rowID;
END;
CREATE TRIGGER "donation_status/reconciliation_table/fp_id_unbinding"
  AFTER UPDATE OF fp_id ON reconciliation_table
  WHEN OLD.fp_id IS NOT NULL AND NEW.fp_id IS NULL
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (NEW.fs_deletion_status & -17) != 0 THEN 0 ELSE 1 END
   WHERE rowID = NEW.rowID;
END;
CREATE TRIGGER "donation_status/reconciliation_table/creation_without_binding"
  AFTER INSERT ON reconciliation_table
  WHEN NEW.fs_id IS NOT NULL AND NEW.fp_id IS NULL
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (NEW.fs_deletion_status & -17) != 0 THEN 0 ELSE 1 END
   WHERE rowID = NEW.rowID;
END;
CREATE TRIGGER "donation_status/reconciliation_table/creation_with_binding"
  AFTER INSERT ON reconciliation_table
  WHEN NEW.fp_id IS NOT NULL
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (NEW.fs_deletion_status & -17) != 0 THEN 0 ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = NEW.fp_id),
  0) END
   WHERE rowID = NEW.rowID;
END;
CREATE TRIGGER "donation_status/fp_snapshot/app_container_visibility_change"
  AFTER UPDATE OF metadata_is_hidden ON fp_snapshot
  WHEN OLD.metadata_is_hidden != NEW.metadata_is_hidden
    AND NEW.decoration_is_container = 1
    AND NEW.decoration_app_container_bundle_identifier IS NOT NULL
    AND length(NEW.decoration_app_container_bundle_identifier) > 0
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (reconciliation_table.fs_deletion_status & -17) != 0 THEN 0 ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = reconciliation_table.fp_id),
  0) END
   WHERE fp_id IN (SELECT documents_child.id
                     FROM fp_snapshot AS documents_child
                    WHERE documents_child.parent_id = NEW.id
                      AND documents_child.filename = 'Documents' COLLATE NOCASE);
END;
CREATE TRIGGER "donation_status/fp_snapshot/app_container_insertion"
  AFTER INSERT ON fp_snapshot
  WHEN NEW.decoration_is_container = 1
    AND NEW.decoration_app_container_bundle_identifier IS NOT NULL
    AND length(NEW.decoration_app_container_bundle_identifier) > 0
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (reconciliation_table.fs_deletion_status & -17) != 0 THEN 0 ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = reconciliation_table.fp_id),
  0) END
   WHERE fp_id IN (SELECT documents_child.id
                     FROM fp_snapshot AS documents_child
                    WHERE documents_child.parent_id = NEW.id
                      AND documents_child.filename = 'Documents' COLLATE NOCASE);
END;
CREATE TRIGGER "donation_status/reconciliation_table/deletion_change"
  AFTER UPDATE OF fs_deletion_status ON reconciliation_table
  WHEN (OLD.fs_deletion_status & -17) IS NOT (NEW.fs_deletion_status & -17)
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE
          WHEN (NEW.fs_deletion_status & -17) != 0 THEN 0
          WHEN NEW.fp_id IS NULL AND NEW.fs_id IS NOT NULL THEN 1
          ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = reconciliation_table.fp_id),
  0)
        END
   WHERE rowID = NEW.rowID;
END;
CREATE TRIGGER "donation_status/fp_snapshot/app_container_bundle_identifier_arrival"
  AFTER UPDATE OF decoration_app_container_bundle_identifier ON fp_snapshot
  WHEN (OLD.decoration_app_container_bundle_identifier IS NULL
        OR length(OLD.decoration_app_container_bundle_identifier) = 0)
    AND NEW.decoration_app_container_bundle_identifier IS NOT NULL
    AND length(NEW.decoration_app_container_bundle_identifier) > 0
    AND NEW.decoration_is_container = 1
BEGIN
  UPDATE reconciliation_table
    SET donation_status = CASE WHEN (reconciliation_table.fs_deletion_status & -17) != 0 THEN 0 ELSE COALESCE(
  (SELECT IS_DONATABLE(s.decoration_is_container, COALESCE(
  (SELECT parent_container.metadata_is_hidden
     FROM fp_snapshot AS parent_container
    WHERE parent_container.id = s.parent_id
      AND s.filename = 'Documents' COLLATE NOCASE
      AND parent_container.decoration_is_container = 1
      AND parent_container.decoration_app_container_bundle_identifier IS NOT NULL
      AND length(parent_container.decoration_app_container_bundle_identifier) > 0),
  s.metadata_is_hidden), s.decoration_capabilities, s.parent_id, s.id)
  FROM fp_snapshot AS s WHERE s.id = reconciliation_table.fp_id),
  0) END
   WHERE fp_id IN (SELECT documents_child.id
                     FROM fp_snapshot AS documents_child
                    WHERE documents_child.parent_id = NEW.id
                      AND documents_child.filename = 'Documents' COLLATE NOCASE);
END;
