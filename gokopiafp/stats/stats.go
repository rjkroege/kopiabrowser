// Package stats is the KopiaBrowser observability subsystem (design.md §9.1).
// A Recorder folds strongly-typed Events into per-kind in-memory aggregates
// (served by the `stats.get` FFI op) and, when logging is enabled, writes each
// event as pretty-printed JSON to the standard library logger — the same
// destination as freeform diagnostics, which the FFI's kfp_set_log_path points
// at the durable app-group log file.
//
// Logging is optional (SetLoggingEnabled, exposed to Swift as
// kfp_set_logging_enabled). The default is compiled in: on for debug builds
// (`-tags debug`), off otherwise, and overridable at process start with the
// KOPIAFP_LOGGING environment variable. Aggregation is never gated — stats.get
// reflects every recorded event regardless of the logging flag.
package stats

import (
	"encoding/json"
	"io"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// loggingEnabled gates all standard-logger output (both events and freeform
// diagnostics, via GatedWriter). Its default comes from the build-tag const
// defaultLogging; init lets KOPIAFP_LOGGING override it, and Swift toggles it
// at runtime through the FFI.
var loggingEnabled atomic.Bool

func init() {
	if v, ok := os.LookupEnv("KOPIAFP_LOGGING"); ok {
		loggingEnabled.Store(v == "1" || v == "true")
		return
	}

	loggingEnabled.Store(defaultLogging)
}

// SetLoggingEnabled turns durable logging on or off at runtime. Aggregation is
// unaffected — stats.get always reflects every recorded event.
func SetLoggingEnabled(on bool) { loggingEnabled.Store(on) }

// GatedWriter wraps an io.Writer so writes are silently dropped while logging
// is disabled. The FFI points the standard logger at GatedWriter{durable log
// file}, so the single loggingEnabled flag gates both event and freeform
// output. Fatal runtime tracebacks (debug.SetCrashOutput) bypass this and write
// to the file unconditionally — a crash is always worth recording.
type GatedWriter struct{ W io.Writer }

func (g GatedWriter) Write(p []byte) (int, error) {
	if !loggingEnabled.Load() {
		return len(p), nil
	}

	return g.W.Write(p)
}

// Event is a strongly-typed statistics event. The implementations are the
// concrete *Event structs in this package; unexported interface methods seal
// the set so only stats knows how to fold an event. accumulate adds the event's
// numeric fields to the running per-kind aggregate.
type Event interface {
	kind() string
	accumulate(*Aggregate)
}

// Aggregate summarizes all events of one kind (backs `stats.get`).
type Aggregate struct {
	Count int64              `json:"count"`
	Sums  map[string]float64 `json:"sums,omitempty"`
	Last  time.Time          `json:"last"`
}

func (a *Aggregate) add(field string, v float64) { a.Sums[field] += v }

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
	Err         string `json:"err,omitempty"`
}

func (SnapshotEvent) kind() string { return "snapshot" }

func (e SnapshotEvent) accumulate(a *Aggregate) {
	a.add("duration_ms", float64(e.DurationMs))
	a.add("files_reused", float64(e.FilesReused))
	a.add("files_hashed", float64(e.FilesHashed))
	a.add("clean_opens", float64(e.CleanOpens))
	a.add("skipped", float64(e.Skipped))
}

// StoreEvent records a bbolt drain batch (store.go).
type StoreEvent struct {
	Op    string `json:"op"`
	Batch int    `json:"batch"`
	Err   string `json:"err,omitempty"`
}

func (StoreEvent) kind() string { return "store" }

func (e StoreEvent) accumulate(a *Aggregate) { a.add("batch", float64(e.Batch)) }

// ReconcileEvent records the outcome of the startup delta-content reconcile
// pass for one file (store.go).
type ReconcileEvent struct {
	Result  string `json:"result"`
	Item    string `json:"item,omitempty"`
	Content string `json:"content,omitempty"`
}

func (ReconcileEvent) kind() string { return "reconcile" }

func (ReconcileEvent) accumulate(*Aggregate) {}

// PollEvent records a manifest poll for external changes (snapshots.go).
type PollEvent struct {
	Count   int       `json:"count"`
	Added   int       `json:"added"`
	Removed int       `json:"removed"`
	Ms      int64     `json:"ms"`
	Time    time.Time `json:"time"`
}

func (PollEvent) kind() string { return "poll" }

func (e PollEvent) accumulate(a *Aggregate) {
	a.add("count", float64(e.Count))
	a.add("added", float64(e.Added))
	a.add("removed", float64(e.Removed))
	a.add("ms", float64(e.Ms))
}

// RebaseEvent records a mutable-top fast-forward onto another client's snapshot
// (snapshots.go, design Q3).
type RebaseEvent struct {
	Manifest  string `json:"manifest"`
	Updated   int    `json:"updated"`
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
	Conflicts int    `json:"conflicts"`
}

func (RebaseEvent) kind() string { return "rebase" }

func (e RebaseEvent) accumulate(a *Aggregate) {
	a.add("updated", float64(e.Updated))
	a.add("added", float64(e.Added))
	a.add("removed", float64(e.Removed))
	a.add("conflicts", float64(e.Conflicts))
}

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

func (FetchEvent) kind() string { return "fetch" }

func (e FetchEvent) accumulate(a *Aggregate) {
	a.add("bytes", float64(e.Bytes))
	a.add("ms", float64(e.Ms))
}

// ConflictEvent records an external snapshot that advanced the source while
// local edits were pending (debounce.go, design Q8 last-writer-wins).
type ConflictEvent struct {
	Manifest string `json:"manifest"`
	Trigger  string `json:"trigger"`
}

func (ConflictEvent) kind() string { return "conflict" }

func (ConflictEvent) accumulate(*Aggregate) {}

// --- recorder -----------------------------------------------------------------

// Recorder folds events into per-kind aggregates and logs them. A nil
// *Recorder is valid and inert, so instrumentation call sites need no guards.
type Recorder struct {
	mu  sync.Mutex
	agg map[string]*Aggregate
}

// New returns a ready Recorder. Events log through the standard library logger,
// so there is no file to open and nothing to close.
func New() *Recorder {
	return &Recorder{agg: map[string]*Aggregate{}}
}

// Record folds e into the aggregates and, when logging is enabled, writes it as
// pretty-printed JSON to the standard logger.
func (r *Recorder) Record(e Event) {
	if r == nil {
		return
	}

	k := e.kind()

	r.mu.Lock()

	a := r.agg[k]
	if a == nil {
		a = &Aggregate{Sums: map[string]float64{}}
		r.agg[k] = a
	}

	a.Count++
	a.Last = time.Now().UTC()
	e.accumulate(a)

	r.mu.Unlock()

	if !loggingEnabled.Load() {
		return
	}

	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return // typed events are always marshalable; belt and suspenders
	}

	log.Printf("stats %s\n%s", k, data)
}

// Aggregates returns a deep copy of the per-kind aggregates (backs `stats.get`).
func (r *Recorder) Aggregates() map[string]Aggregate {
	if r == nil {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	out := make(map[string]Aggregate, len(r.agg))

	for k, a := range r.agg {
		sums := make(map[string]float64, len(a.Sums))
		for sk, sv := range a.Sums {
			sums[sk] = sv
		}

		out[k] = Aggregate{Count: a.Count, Sums: sums, Last: a.Last}
	}

	return out
}
