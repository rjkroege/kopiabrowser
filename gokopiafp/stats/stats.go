// Package stats is the KopiaBrowser observability subsystem (design.md §9.1).
// A Recorder writes each strongly-typed Event as pretty-printed JSON to the
// standard library logger — the same destination as freeform diagnostics, which
// the FFI's kfp_set_log_path points at the durable app-group log file.
//
// Logging is optional (SetLoggingEnabled, exposed to Swift as
// kfp_set_logging_enabled). The default is compiled in: on for debug builds
// (`-tags debug`), off otherwise, and overridable at process start with the
// KOPIAFP_LOGGING environment variable.
//
// The per-kind aggregation that will back the app-UI `stats.get` op (design
// §9.1) is not built yet and will be reworked when that UI lands, so it does
// not live here: the production Recorder never aggregates and retains nothing.
// Tests that need to inspect the event stream turn on capture (CaptureForTest)
// and fold the events with the test-only package stats/statstest.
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

// SetLoggingEnabled turns durable logging on or off at runtime.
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
// concrete Event structs in this package; Kind names the event for the log
// header and for test-only aggregation (stats/statstest).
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
type PollEvent struct {
	Count   int       `json:"count"`
	Added   int       `json:"added"`
	Removed int       `json:"removed"`
	Ms      int64     `json:"ms"`
	Time    time.Time `json:"time"`
}

func (PollEvent) Kind() string { return "poll" }

// RebaseEvent records a mutable-top fast-forward onto another client's snapshot
// (snapshots.go, design Q3).
type RebaseEvent struct {
	Manifest  string `json:"manifest"`
	Updated   int    `json:"updated"`
	Added     int    `json:"added"`
	Removed   int    `json:"removed"`
	Conflicts int    `json:"conflicts"`
}

func (RebaseEvent) Kind() string { return "rebase" }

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

// --- recorder -----------------------------------------------------------------

// Recorder writes events to the standard logger. A nil *Recorder is valid and
// inert, so instrumentation call sites need no guards. In production it retains
// nothing; tests may enable capture to inspect the event stream.
type Recorder struct {
	capture atomic.Bool

	mu       sync.Mutex
	captured []Event
}

// New returns a ready Recorder. Events log through the standard library logger,
// so there is no file to open and nothing to close.
func New() *Recorder {
	return &Recorder{}
}

// Record writes e as pretty-printed JSON to the standard logger when logging is
// enabled, and retains it when capture is on (tests only).
func (r *Recorder) Record(e Event) {
	if r == nil {
		return
	}

	if r.capture.Load() {
		r.mu.Lock()
		r.captured = append(r.captured, e)
		r.mu.Unlock()
	}

	if !loggingEnabled.Load() {
		return
	}

	data, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return // typed events are always marshalable; belt and suspenders
	}

	log.Printf("stats %s\n%s", e.Kind(), data)
}

// CaptureForTest makes the Recorder retain every subsequently recorded event
// for inspection via Captured. It is off by default — the production Recorder
// retains nothing — and is meant for tests, which fold the captured events with
// the stats/statstest package.
func (r *Recorder) CaptureForTest() {
	if r == nil {
		return
	}

	r.capture.Store(true)
}

// Captured returns a copy of the events recorded since CaptureForTest was
// called (nil if capture was never enabled).
func (r *Recorder) Captured() []Event {
	if r == nil {
		return nil
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]Event, len(r.captured))
	copy(out, r.captured)

	return out
}
