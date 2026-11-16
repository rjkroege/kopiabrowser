// Package stats is the KopiaBrowser observability subsystem (prompts/design.md §9.1).
// A Recorder writes each strongly-typed Event as a single JSON line to the
// standard library logger — the same destination as freeform diagnostics, which
// the FFI's kfp_set_log_path points at the durable app-group log file.
//
// Logging is optional, and controlled entirely by that log path: pointing
// kfp_set_log_path at a file enables durable logging; passing "" disables it by
// routing the standard logger to io.Discard. The stats package itself keeps no
// enable/disable flag — Record always emits to the standard logger, and the log
// destination decides whether anything is written.
//
// The per-kind aggregation that will back the app-UI `stats.get` op (design
// §9.1) is not built yet and will be reworked when that UI lands, so it does
// not live here: the production Recorder never aggregates and retains nothing.
// Tests that need to inspect the event stream fold the logged lines with the
// test-only package stats/statstest.
package stats

import (
	"encoding/json"
	"log"
	"time"
)

// Event is a strongly-typed statistics event. The implementations are the
// concrete Event structs in this package; Kind names the event, prefixing its
// logged line so a reader can recover the concrete type (stats/statstest).
type Event interface {
	Kind() string
}

// --- event types --------------------------------------------------------------

// SnapshotEvent records one snapshot push (createsnapshot.go, debounce.go). A
// failed push carries only Trigger and Err; a successful one carries the
// manifest, timing, and short-circuit counters (CleanOpens must stay 0).
type SnapshotEvent struct {
	Trigger     string `json:"trigger"`
	Manifest    string `json:"manifest,omitempty"`
	DurationMs  int64  `json:"duration_ms,omitempty"`
	FilesReused int64  `json:"files_reused"`
	FilesHashed int64  `json:"files_hashed"`
	CleanOpens  int64  `json:"clean_opens"`
	Skipped     int    `json:"skipped"`
	Expired     int    `json:"expired"`
	Err         string `json:"err,omitempty"`
}

func (SnapshotEvent) Kind() string { return "snapshot" }

// StoreEvent records a bbolt drain batch (store.go).
type StoreEvent struct {
	Op    string `json:"op"`
	Batch int    `json:"batch"`
	Err   string `json:"err,omitempty"`
}

func (StoreEvent) Kind() string { return "store" }

// ReconcileEvent records the outcome of the startup delta-content reconcile
// pass for one file (store.go).
type ReconcileEvent struct {
	Result  string `json:"result"`
	Item    string `json:"item,omitempty"`
	Content string `json:"content,omitempty"`
}

func (ReconcileEvent) Kind() string { return "reconcile" }

// PollEvent records a manifest poll for external changes (snapshots.go).
// Base/Latest are the snapshot ids in play at the moment of this poll — the
// store's tracked baseManifest and the newest manifest id currently visible
// for the source — so an external audit (gokopiafp/cmd/actionaudit,
// prompts/045's addendum) can pair consecutive polls into (old,new) manifest
// windows and diff them against what was actually logged as changed.
type PollEvent struct {
	Count   int       `json:"count"`
	Added   int       `json:"added"`
	Removed int       `json:"removed"`
	Ms      int64     `json:"ms"`
	Time    time.Time `json:"time"`
	Base    string    `json:"base,omitempty"`
	Latest  string    `json:"latest,omitempty"`
}

func (PollEvent) Kind() string { return "poll" }

// RebaseEvent records a mutable-top fast-forward onto another client's snapshot
// (snapshots.go, design Q3). PrevManifest is the base manifest id being
// fast-forwarded from, so, like PollEvent's Base/Latest, an external audit can
// pair the transition and diff it (prompts/045's addendum).
type RebaseEvent struct {
	PrevManifest string `json:"prevManifest,omitempty"`
	Manifest     string `json:"manifest"`
	Updated      int    `json:"updated"`
	Added        int    `json:"added"`
	Removed      int    `json:"removed"`
	Conflicts    int    `json:"conflicts"`
}

func (RebaseEvent) Kind() string { return "rebase" }

// BackingEvent records a change in whether a domain's backing content is in
// the repository (session/backing.go, prompts/075). It is written once per
// transition, not on every poll. Missing is true when the content went away
// and false when it came back. What is "source" (a live domain: every
// snapshot of the source is gone) or "pinned" (a pinned domain: its manifest
// is gone).
type BackingEvent struct {
	What     string `json:"what"`
	Source   string `json:"source"`
	Manifest string `json:"manifest,omitempty"`
	Missing  bool   `json:"missing"`
}

func (BackingEvent) Kind() string { return "backing" }

// FetchEvent records one kfp_read content fetch (session.go). Err is the
// negative read error code, or 0 on success.
type FetchEvent struct {
	Item   string `json:"item"`
	Offset int64  `json:"offset"`
	Bytes  int64  `json:"bytes"`
	Err    int64  `json:"err"`
	Ranged bool   `json:"ranged"`
	Ms     int64  `json:"ms"`
}

func (FetchEvent) Kind() string { return "fetch" }

// ConflictEvent records an external snapshot that advanced the source while
// local edits were pending (debounce.go, design Q8 last-writer-wins).
type ConflictEvent struct {
	Manifest string `json:"manifest"`
	Trigger  string `json:"trigger"`
}

func (ConflictEvent) Kind() string { return "conflict" }

// PrefetchEvent records one content.ensure region operation
// (gokopiafp/prefetch), the prompts/018-prefetch-cache.md sparse-region cache.
// Op is "hit" (already covered, no I/O), "new" (fresh region created for a
// seek), "extend" (an existing region grew), "invalidate" (rebase advanced
// the item's ObjectID, cache reset), "evict" (LRU eviction over the
// resident-file cap), "evict-requested" (a caller explicitly dropped a
// resident entry via Cache.Evict — prompts/076's EvictHierarchy action,
// added 2026-09-14 so a FileProvider-level eviction actually frees this
// cache's disk too, not just evictOldestLocked's LRU pressure),
// "evict-deferred" (Cache.Evict on an entry still being downloaded; it is
// dropped as "evict-requested" when released, prompts/179), or
// "reconcile-reset" (open-time bookkeeping distrust).
// RegionStart/End and FetchedBytes are only meaningful for "new"/"extend".
type PrefetchEvent struct {
	Item         string `json:"item"`
	Op           string `json:"op"`
	RegionStart  int64  `json:"region_start,omitempty"`
	RegionEnd    int64  `json:"region_end,omitempty"`
	FetchedBytes int64  `json:"fetched_bytes,omitempty"`
	Ms           int64  `json:"ms,omitempty"`
	Err          string `json:"err,omitempty"`
}

func (PrefetchEvent) Kind() string { return "prefetch" }

// OpEvent records one dispatched read or write item op — item.get/
// dir.enumerate (prompts/005-dir-enumerate-cache.md Step 0/4), or
// item.create/item.modify/item.delete (added prompts/087's 2026-09-14
// update, to separate write-request volume from read volume on the
// backlogserver dashboard). Op distinguishes call volume between ops during
// a reconciliation replay; Source (dir.enumerate only) is "cache" when the
// directory's already-registered store state answered the call with no repo
// round trip, or "repo" when a fresh ReadDir was needed.
//
// Read ops are recorded only on success (a not-found item.get/dir.enumerate
// never reaches real work). Write ops are recorded once per dispatched
// *attempt*, success or failure — found live, 2026-09-14: during the
// prompts/088 reconciliation replay, the overwhelming majority of
// item.create calls fail with AlreadyExists (fileproviderd re-proposing
// items the store already has), and a success-only recording made that
// entire write-pressure signal invisible on the dashboard even though it
// was clearly visible in the raw log. A failed write attempt is itself
// meaningful call-volume here, unlike a failed read.
//
// Outcome (write ops only, see the writeOutcome helper in session/ops.go)
// further splits that write-attempt volume into "new" (the store's state
// genuinely changed) vs. "duplicate" (rejected because the store already
// reflects what was asked for — an AlreadyExists collision) vs. "error"
// (anything else) — added 2026-09-14 so the dashboard's write-volume chart
// can separate genuinely new writes from a reconciliation replay
// re-proposing content the store already has, rather than lumping both
// into one undifferentiated "write" line.
type OpEvent struct {
	Op      string `json:"op"`
	Source  string `json:"source,omitempty"`
	Outcome string `json:"outcome,omitempty"`
}

func (OpEvent) Kind() string { return "op" }

// DispatchEvent summarizes request inter-arrival timing for one op kind over
// the last Count requests (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md):
// how much time elapsed between successive dispatches of that op into
// Manager.Call. fileproviderd's own request pacing/throttling is invisible to
// us except as this cadence — a floor that stays flat regardless of how fast
// the op itself answers is the signature of external pacing, not our own
// code being slow.
type DispatchEvent struct {
	Op    string `json:"op"`
	Count int    `json:"count"`
	MinMs int64  `json:"min_ms"`
	P50Ms int64  `json:"p50_ms"`
	P99Ms int64  `json:"p99_ms"`
	MaxMs int64  `json:"max_ms"`
}

func (DispatchEvent) Kind() string { return "dispatch" }

// LockEvent summarizes how long callers waited to acquire store.Store's main
// mutex on its hot read paths (Get, ChildrenOf) over the last Count
// acquisitions (prompts/090, closing 006-item-get-dominates-storm-call-volume's
// long-open "profile store.Store.mu contention" task). Wait times staying
// sub-millisecond even under heavy load rules out our own locking as a storm
// bottleneck.
type LockEvent struct {
	Count int   `json:"count"`
	MinUs int64 `json:"min_us"`
	P50Us int64 `json:"p50_us"`
	P99Us int64 `json:"p99_us"`
	MaxUs int64 `json:"max_us"`
}

func (LockEvent) Kind() string { return "lock" }

// --- recorder -----------------------------------------------------------------

// Recorder writes events to the standard logger. A nil *Recorder is valid and
// inert, so instrumentation call sites need no guards. It retains nothing; the
// logged lines are the only record.
type Recorder struct{}

// New returns a ready Recorder. Events log through the standard library logger,
// so there is no file to open and nothing to close.
func New() *Recorder {
	return &Recorder{}
}

// Record writes e as a single JSON line to the standard logger, prefixed by its
// Kind so a reader can recover the concrete type (stats/statstest). Whether the
// emitted line is durably recorded depends on the standard logger's
// destination, which the FFI sets from the log path (a file to log, io.Discard
// to stay quiet).
func (r *Recorder) Record(e Event) {
	if r == nil {
		return
	}

	data, err := json.Marshal(e)
	if err != nil {
		return // typed events are always marshalable; belt and suspenders
	}

	log.Printf("stats %s %s", e.Kind(), data)
}
