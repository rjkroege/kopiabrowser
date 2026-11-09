package fpdb

import (
	"context"
	"fmt"
	"time"
)

// TrashID and RootID are fileproviderd's FP_snapshot identifiers for the
// two container items. The store calls the root "root".
const (
	TrashID = "NSFileProviderTrashContainerItemIdentifier"
	RootID  = "NSFileProviderRootContainerItemIdentifier"
)

// anchorExpiredCondition is FP_item_jobs.scheduling_state_conditions bit 21,
// seen while the working set answered syncAnchorExpired (080 E14(e), 144).
const anchorExpiredCondition = 1 << 21

// Backlog is 080 W7.1's headline: reconciliation_table rows that aren't at
// rest, in buckets that don't overlap, plus the queues and retry state that
// explain them.
//
// A row is at rest when is_pending = 0, scheduling 4/4, conditions 0/0,
// deletion 0/0, updated fields 0/0, and both IDs are present. Every other
// row lands in exactly one of Parked, LocalToExtension, ExtensionToDisk or
// Other, tested in that order.
type Backlog struct {
	Rows   int `json:"rows"`
	AtRest int `json:"atRest"`

	// LocalToExtension: changes made on disk that fileproviderd still has
	// to send to the extension (fp_id IS NULL, fs scheduling not idle, an
	// FS-side delete, or is_pending 2, 4, 11, 12).
	LocalToExtension Local `json:"localToExtension"`
	// ExtensionToDisk: changes the extension reported that fileproviderd
	// still has to apply to disk (fp scheduling not idle, an FP-side
	// delete, is_pending 6 or 8, or an FP-only row that isn't parked).
	ExtensionToDisk int `json:"extensionToDisk"`
	// Other: not at rest, but in none of the buckets (for example only an
	// updated-fields bit set). 0 in every 080 capture; non-zero means
	// something 080 didn't decode.
	Other int `json:"other"`

	// NotCommitted: our own upload backlog, FP_snapshot rows with
	// decoration_is_uploaded = 0 (the store's dirty items), not counting
	// trash. Overlaps the buckets above.
	NotCommitted int `json:"notCommitted"`

	// Retrying: throttle rows with retry_count > 0, the direct "failing and
	// retrying" detector (080 E14(d)).
	Retrying []Throttle `json:"retrying"`
	// AnchorExpired: FP_item_jobs rows of type 5 with condition bit 21, the
	// signature of a working set that answered syncAnchorExpired (144).
	AnchorExpired []ItemJob `json:"anchorExpired"`

	// Shown, not counted.
	Parked        int `json:"parked"`        // FP-only rows under a dataless directory
	Held          int `json:"held"`          // throttle rows with retry_count 0 (delete holds, normal)
	Jobs          int `json:"jobs"`          // jobs rows (already inside the buckets)
	FSItemJobs    int `json:"fsItemJobs"`    // FS_item_jobs rows
	FPItemJobs    int `json:"fpItemJobs"`    // FP_item_jobs rows
	TombstonesFS  int `json:"tombstonesFS"`  // FS-side tombstones (collected within seconds)
	TombstonesFP  int `json:"tombstonesFP"`  // FP-side tombstones (anchor set; never collected on our domains, 080 hole 11)
	BackgroundDLs int `json:"backgroundDLs"` // background_downloader rows

	Taken time.Time `json:"taken"`
}

// Local is the local → extension bucket with its sub-buckets. The
// sub-buckets don't overlap; Rest is what's in none of the three.
type Local struct {
	Total           int `json:"total"`
	WaitingOnParent int `json:"waitingOnParent"`
	Scheduled       int `json:"scheduled"`
	Deleting        int `json:"deleting"`
	Rest            int `json:"rest"`
}

// Pending is the backlog proper: everything that isn't at rest except
// parked rows.
func (b *Backlog) Pending() int { return b.LocalToExtension.Total + b.ExtensionToDisk + b.Other }

// Throttle is one FS_throttle / FP_throttle row.
type Throttle struct {
	Side            string `json:"side"` // "fs" or "fp"
	ItemID          string `json:"itemID"`
	Kind            int64  `json:"kind"`
	JobType         int64  `json:"jobType"`
	State           int64  `json:"state"`
	RetryCount      int64  `json:"retryCount"`
	DomainWideError int64  `json:"domainWideError"`
	NextRetryNs     int64  `json:"nextRetryNs"`
	LastErrorNs     int64  `json:"lastErrorNs"`
	// Error is a readable fragment of the archived NSError (domain and
	// code if they can be picked out of the bplist), or "".
	Error string `json:"error,omitempty"`
}

// ItemJob is one FS_item_jobs / FP_item_jobs row.
type ItemJob struct {
	ItemID     string `json:"itemID"`
	Type       int64  `json:"type"`
	State      int64  `json:"state"`
	Conditions int64  `json:"conditions"`
	Reason     int64  `json:"reason"`
}

// rowClass classifies every reconciliation_table row (see Backlog).
const rowClass = `
WITH c AS (SELECT
  CASE
    WHEN is_pending = 0 AND fs_scheduling_state = 4 AND fp_scheduling_state = 4
      AND fs_scheduling_state_conditions = 0 AND fp_scheduling_state_conditions = 0
      AND fs_deletion_status = 0 AND fp_deletion_status = 0
      AND fs_updated_fields = 0 AND fp_updated_fields = 0
      AND fs_id IS NOT NULL AND fp_id IS NOT NULL THEN 'rest'
    WHEN fs_id IS NULL AND fp_scheduling_state = 0 AND (fp_scheduling_state_conditions & 2) != 0 THEN 'parked'
    WHEN fs_id IS NOT NULL AND (fp_id IS NULL OR fs_scheduling_state != 4 OR fs_deletion_status != 0
      OR is_pending IN (2, 4, 11, 12)) THEN
      CASE
        WHEN fs_deletion_status != 0 THEN 'l_del'
        WHEN fs_scheduling_state = 0 AND (fs_scheduling_state_conditions & 2) != 0 THEN 'l_parent'
        WHEN fs_scheduling_state IN (1, 2) THEN 'l_sched'
        ELSE 'l_rest'
      END
    WHEN fs_id IS NULL OR fp_scheduling_state != 4 OR fp_deletion_status != 0 OR is_pending IN (6, 8) THEN 'disk'
    ELSE 'other'
  END AS class
  FROM reconciliation_table)
`

const headlineSQL = rowClass + `
SELECT
  count(*) AS rows,
  coalesce(sum(class = 'rest'), 0) AS rest,
  coalesce(sum(class = 'parked'), 0) AS parked,
  coalesce(sum(class = 'l_del'), 0) AS l_del,
  coalesce(sum(class = 'l_parent'), 0) AS l_parent,
  coalesce(sum(class = 'l_sched'), 0) AS l_sched,
  coalesce(sum(class = 'l_rest'), 0) AS l_rest,
  coalesce(sum(class = 'disk'), 0) AS disk,
  coalesce(sum(class = 'other'), 0) AS other,
  (SELECT count(*) FROM FP_snapshot WHERE NOT decoration_is_uploaded
     AND CAST(id AS TEXT) != '` + TrashID + `') AS not_committed,
  (SELECT count(*) FROM jobs) AS jobs,
  (SELECT count(*) FROM FS_item_jobs) AS fs_item_jobs,
  (SELECT count(*) FROM FP_item_jobs) AS fp_item_jobs,
  (SELECT count(*) FROM tombstone_table WHERE enumeration_anchor IS NULL) AS tomb_fs,
  (SELECT count(*) FROM tombstone_table WHERE enumeration_anchor IS NOT NULL) AS tomb_fp,
  (SELECT count(*) FROM background_downloader) AS bgdl,
  (SELECT count(*) FROM FS_throttle WHERE retry_count = 0)
    + (SELECT count(*) FROM FP_throttle WHERE retry_count = 0) AS held
FROM c`

// throttleSQL lists every throttle row; Backlog keeps those retrying.
// last_error is an archived NSError (bplist); its hex goes to errorFrom.
const throttleSQL = `
SELECT 'fs' AS side, CAST(item_id AS TEXT) AS item, kind, job_type, state, retry_count, domain_wide_error,
  coalesce(next_retry_date, 0) AS next_retry, coalesce(last_error_date, 0) AS last_error_date, hex(last_error) AS err
FROM FS_throttle WHERE retry_count > 0
UNION ALL
SELECT 'fp', CAST(item_id AS TEXT), kind, job_type, state, retry_count, domain_wide_error,
  coalesce(next_retry_date, 0), coalesce(last_error_date, 0), hex(last_error)
FROM FP_throttle WHERE retry_count > 0
ORDER BY 1, 2`

var anchorSQL = fmt.Sprintf(`
SELECT CAST(item_id AS TEXT) AS item, type, scheduling_state AS state,
  scheduling_state_conditions AS cond, reason
FROM FP_item_jobs WHERE type = 5 AND (scheduling_state_conditions & %d) != 0
ORDER BY 1`, anchorExpiredCondition)

// Backlog computes the headline from the clone.
func (d *DB) Backlog(ctx context.Context) (*Backlog, error) {
	type alias = struct {
		Rows         int `json:"rows"`
		Rest         int `json:"rest"`
		Parked       int `json:"parked"`
		LDel         int `json:"l_del"`
		LParent      int `json:"l_parent"`
		LSched       int `json:"l_sched"`
		LRest        int `json:"l_rest"`
		Disk         int `json:"disk"`
		Other        int `json:"other"`
		NotCommitted int `json:"not_committed"`
		Jobs         int `json:"jobs"`
		FSItemJobs   int `json:"fs_item_jobs"`
		FPItemJobs   int `json:"fp_item_jobs"`
		TombFS       int `json:"tomb_fs"`
		TombFP       int `json:"tomb_fp"`
		BGDL         int `json:"bgdl"`
		Held         int `json:"held"`
	}

	var rows []alias

	if err := d.Query(ctx, headlineSQL, &rows); err != nil {
		return nil, fmt.Errorf("headline: %w", err)
	}

	if len(rows) != 1 {
		return nil, fmt.Errorf("headline: %d rows", len(rows))
	}

	r := rows[0]
	b := &Backlog{
		Rows:   r.Rows,
		AtRest: r.Rest,
		LocalToExtension: Local{
			Total:           r.LDel + r.LParent + r.LSched + r.LRest,
			WaitingOnParent: r.LParent,
			Scheduled:       r.LSched,
			Deleting:        r.LDel,
			Rest:            r.LRest,
		},
		ExtensionToDisk: r.Disk,
		Other:           r.Other,
		NotCommitted:    r.NotCommitted,
		Parked:          r.Parked,
		Held:            r.Held,
		Jobs:            r.Jobs,
		FSItemJobs:      r.FSItemJobs,
		FPItemJobs:      r.FPItemJobs,
		TombstonesFS:    r.TombFS,
		TombstonesFP:    r.TombFP,
		BackgroundDLs:   r.BGDL,
		Taken:           d.Taken,
		Retrying:        []Throttle{},
		AnchorExpired:   []ItemJob{},
	}

	var thr []struct {
		Side      string `json:"side"`
		Item      string `json:"item"`
		Kind      int64  `json:"kind"`
		JobType   int64  `json:"job_type"`
		State     int64  `json:"state"`
		Retry     int64  `json:"retry_count"`
		DWE       int64  `json:"domain_wide_error"`
		NextRetry int64  `json:"next_retry"`
		LastErr   int64  `json:"last_error_date"`
		Err       string `json:"err"`
	}

	if err := d.Query(ctx, throttleSQL, &thr); err != nil {
		return nil, fmt.Errorf("throttles: %w", err)
	}

	for _, t := range thr {
		b.Retrying = append(b.Retrying, Throttle{
			Side: t.Side, ItemID: t.Item, Kind: t.Kind, JobType: t.JobType, State: t.State,
			RetryCount: t.Retry, DomainWideError: t.DWE, NextRetryNs: t.NextRetry, LastErrorNs: t.LastErr,
			Error: errorFrom(t.Err),
		})
	}

	var aj []struct {
		Item   string `json:"item"`
		Type   int64  `json:"type"`
		State  int64  `json:"state"`
		Cond   int64  `json:"cond"`
		Reason int64  `json:"reason"`
	}

	if err := d.Query(ctx, anchorSQL, &aj); err != nil {
		return nil, fmt.Errorf("anchor-expiry jobs: %w", err)
	}

	for _, j := range aj {
		b.AnchorExpired = append(b.AnchorExpired, ItemJob{ItemID: j.Item, Type: j.Type, State: j.State, Conditions: j.Cond, Reason: j.Reason})
	}

	return b, nil
}
