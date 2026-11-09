package fpdb

import (
	"context"
	"fmt"
)

// FPItem is the part of one FP_snapshot row (the item as the extension last
// reported it) that the consistency report compares.
type FPItem struct {
	ID                string `json:"id"`
	ParentID          string `json:"parent_id"`
	Filename          string `json:"filename"`
	ContentVersion    string `json:"content_version"`
	StructuralVersion string `json:"structural_version"`
	Size              int64  `json:"metadata_size"`
	Uploaded          int64  `json:"decoration_is_uploaded"`
}

// FSItem is the part of one FS_snapshot row (the item as fileproviderd
// last saw it on disk) that the consistency report compares.
type FSItem struct {
	ID          int64  `json:"id"`
	ParentID    int64  `json:"parent_id"`
	Filename    string `json:"filename"`
	FileID      int64  `json:"vfs_fileid"` // the inode
	Kind        int64  `json:"metadata_kind"`
	Dataless    int64  `json:"metadata_is_dataless"`
	Size        int64  `json:"metadata_size"`
	Permissions int64  `json:"metadata_posix_permissions"`
}

// Recon is one reconciliation_table row's identities. FSID or FPID is nil
// when that side doesn't exist (yet).
type Recon struct {
	FSID      *int64  `json:"fs_id"`
	FPID      *string `json:"fp_id"`
	Kind      int64   `json:"kind"`
	IsPending int64   `json:"is_pending"`
}

// Census is the root FS_snapshot row's trigger-maintained recursive counts
// (exact, 080 E3–E5 and W8).
type Census struct {
	Dataless     int64 `json:"recursive_dataless_count"`
	Evictable    int64 `json:"recursive_evictable_count"`
	NonEvictable int64 `json:"recursive_non_evictable_count"`
}

// Materialized is the number of materialized files under the root.
func (c Census) Materialized() int64 { return c.Evictable + c.NonEvictable }

// Tables is everything the consistency report reads from one clone.
type Tables struct {
	FP     []FPItem
	FS     []FSItem
	Recon  []Recon
	Census Census
}

// LoadTables reads the item tables from the clone.
func (d *DB) LoadTables(ctx context.Context) (*Tables, error) {
	t := &Tables{}

	queries := []struct {
		name string
		sql  string
		dst  any
	}{
		{"FP_snapshot", `SELECT CAST(id AS TEXT) AS id, CAST(parent_id AS TEXT) AS parent_id, filename,
			coalesce(CAST(content_version AS TEXT), '') AS content_version,
			coalesce(CAST(structural_version AS TEXT), '') AS structural_version,
			coalesce(metadata_size, 0) AS metadata_size, coalesce(decoration_is_uploaded, 0) AS decoration_is_uploaded
			FROM FP_snapshot`, &t.FP},
		{"FS_snapshot", `SELECT id, parent_id, filename, coalesce(vfs_fileid, 0) AS vfs_fileid, metadata_kind,
			coalesce(metadata_is_dataless, 0) AS metadata_is_dataless, coalesce(metadata_size, 0) AS metadata_size,
			coalesce(metadata_posix_permissions, 0) AS metadata_posix_permissions
			FROM FS_snapshot`, &t.FS},
		{"reconciliation_table", `SELECT fs_id, CAST(fp_id AS TEXT) AS fp_id, kind, is_pending FROM reconciliation_table`, &t.Recon},
	}

	for _, q := range queries {
		if err := d.Query(ctx, q.sql, q.dst); err != nil {
			return nil, fmt.Errorf("%s: %w", q.name, err)
		}
	}

	var root []Census
	if err := d.Query(ctx, `SELECT recursive_dataless_count, recursive_evictable_count, recursive_non_evictable_count
		FROM FS_snapshot WHERE id = 0`, &root); err != nil {
		return nil, fmt.Errorf("root census: %w", err)
	}

	if len(root) == 1 {
		t.Census = root[0]
	}

	return t, nil
}
