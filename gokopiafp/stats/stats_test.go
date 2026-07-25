package stats

// White-box tests for Recorder. In-package so they can drive rotation through
// the unexported maxBytes/size fields (New wires maxBytes to a fixed 8 MiB and
// exposes no setter) and inspect the aggregate map directly. Three concerns:
// (1) events are collected correctly (per-kind Count/Last, nil-receiver safety,
// concurrency); (2) the on-disk NDJSON is valid and append-only; (3) the
// computed aggregates (sums, copy isolation, rotation survival) are correct.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// readLines returns the non-empty NDJSON records written to dir, one decoded
// map per line, and fails if any line is not valid JSON.
func readLines(t *testing.T, dir, name string) []map[string]any {
	t.Helper()

	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("reading %s: %v", name, err)
	}

	var out []map[string]any
	for _, ln := range strings.Split(string(data), "\n") {
		if ln == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(ln), &m); err != nil {
			t.Fatalf("line is not valid JSON: %q: %v", ln, err)
		}
		out = append(out, m)
	}
	return out
}

// --- collection correctness ---------------------------------------------------

// A recorder counts events per kind and stamps Last; distinct kinds do not
// bleed into one another.
func TestEventCountsPerKind(t *testing.T) {
	r, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	before := time.Now().UTC()
	r.Event("upload", map[string]any{"bytes": 10})
	r.Event("upload", map[string]any{"bytes": 20})
	r.Event("prune", nil)
	after := time.Now().UTC()

	agg := r.Aggregates()
	if got := agg["upload"].Count; got != 2 {
		t.Errorf("upload count = %d, want 2", got)
	}
	if got := agg["prune"].Count; got != 1 {
		t.Errorf("prune count = %d, want 1", got)
	}
	if _, ok := agg["never"]; ok {
		t.Errorf("unrecorded kind present in aggregates")
	}

	// Last is set to the event time, in [before, after].
	last := agg["upload"].Last
	if last.Before(before) || last.After(after) {
		t.Errorf("upload Last = %v, want within [%v, %v]", last, before, after)
	}
}

// A nil *Recorder is documented as valid and inert: Event drops, Aggregates is
// nil, Close is a no-op. Guards at call sites depend on this.
func TestNilRecorderIsInert(t *testing.T) {
	var r *Recorder

	r.Event("upload", map[string]any{"bytes": 1}) // must not panic
	if got := r.Aggregates(); got != nil {
		t.Errorf("nil Aggregates = %v, want nil", got)
	}
	if err := r.Close(); err != nil {
		t.Errorf("nil Close = %v, want nil", err)
	}
}

// Event is mutex-guarded; under -race, concurrent writers must still produce an
// exact total count and sum with no lost updates.
func TestEventConcurrent(t *testing.T) {
	r, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	const goroutines, per = 8, 100

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				r.Event("op", map[string]any{"n": 1})
			}
		}()
	}
	wg.Wait()

	agg := r.Aggregates()
	if got, want := agg["op"].Count, int64(goroutines*per); got != want {
		t.Errorf("count = %d, want %d", got, want)
	}
	if got, want := agg["op"].Sums["n"], float64(goroutines*per); got != want {
		t.Errorf("sum = %v, want %v", got, want)
	}
}

// --- on-disk validity ---------------------------------------------------------

// Every persisted record is valid JSON carrying an RFC3339Nano time, the kind,
// and the caller's fields verbatim.
func TestEventWritesValidNDJSON(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	r.Event("upload", map[string]any{"bytes": 42, "path": "/x"})

	lines := readLines(t, dir, eventsFileName)
	if len(lines) != 1 {
		t.Fatalf("got %d lines, want 1", len(lines))
	}
	rec := lines[0]

	if rec["kind"] != "upload" {
		t.Errorf("kind = %v, want upload", rec["kind"])
	}
	if _, err := time.Parse(time.RFC3339Nano, rec["time"].(string)); err != nil {
		t.Errorf("time %q not RFC3339Nano: %v", rec["time"], err)
	}
	// JSON numbers decode to float64.
	if rec["bytes"].(float64) != 42 {
		t.Errorf("bytes = %v, want 42", rec["bytes"])
	}
	if rec["path"] != "/x" {
		t.Errorf("path = %v, want /x", rec["path"])
	}
}

// A field value that cannot be JSON-marshaled makes the whole event a no-op: it
// is neither written nor aggregated, and the caller is not failed. (Marshal
// runs before aggregation in Event, so a drop leaves Count untouched.)
func TestEventDropsUnmarshalableValue(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	r.Event("bad", map[string]any{"ch": make(chan int)}) // channels are not JSON

	if _, ok := r.Aggregates()["bad"]; ok {
		t.Errorf("dropped event was still aggregated")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, eventsFileName)); len(data) != 0 {
		t.Errorf("dropped event was still written: %q", data)
	}
}

// A fresh Recorder over an existing events file appends rather than truncates.
// It also starts with empty in-memory aggregates: aggregates are not replayed
// from disk on open (a deliberate limitation worth pinning down).
func TestNewAppendsAndDoesNotReplay(t *testing.T) {
	dir := t.TempDir()

	r1, err := New(dir)
	if err != nil {
		t.Fatalf("New #1: %v", err)
	}
	r1.Event("op", map[string]any{"n": 1})
	if err := r1.Close(); err != nil {
		t.Fatalf("Close #1: %v", err)
	}

	r2, err := New(dir)
	if err != nil {
		t.Fatalf("New #2: %v", err)
	}
	defer r2.Close() //nolint:errcheck

	if got := r2.Aggregates(); len(got) != 0 {
		t.Errorf("reopened recorder replayed aggregates: %v", got)
	}

	r2.Event("op", map[string]any{"n": 1})

	if lines := readLines(t, dir, eventsFileName); len(lines) != 2 {
		t.Errorf("file has %d lines after reopen+append, want 2", len(lines))
	}
}

// New creates the target directory, including missing parents.
func TestNewCreatesNestedDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b", "c")
	r, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	if _, err := os.Stat(filepath.Join(dir, eventsFileName)); err != nil {
		t.Errorf("events file not created: %v", err)
	}
}

// --- computed-stat correctness ------------------------------------------------

// Only int, int64, and float64 fields fold into the sums; non-numeric fields
// are ignored.
//
// NOTE: uint/uint64 are also silently ignored — the type switch in Event has no
// case for them. If byte counts are ever passed as unsigned they will vanish
// from the sums while still counting toward Count. This test pins the current
// behavior; flag it if unsigned counters are expected.
func TestEventSumsNumericFieldsOnly(t *testing.T) {
	r, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	r.Event("m", map[string]any{
		"i":   int(3),
		"i64": int64(4),
		"f":   1.5,
		"s":   "ignored",
		"b":   true,
		"u":   uint(9), // currently dropped from sums
	})
	r.Event("m", map[string]any{"i": int(7)})

	sums := r.Aggregates()["m"].Sums
	for k, want := range map[string]float64{"i": 10, "i64": 4, "f": 1.5} {
		if sums[k] != want {
			t.Errorf("sum[%q] = %v, want %v", k, sums[k], want)
		}
	}
	for _, k := range []string{"s", "b", "u"} {
		if _, ok := sums[k]; ok {
			t.Errorf("non-summable field %q leaked into sums = %v", k, sums[k])
		}
	}
}

// Aggregates returns a deep copy: mutating the result must not corrupt the
// recorder's internal state, and repeated calls are independent.
func TestAggregatesReturnsIndependentCopy(t *testing.T) {
	r, err := New(t.TempDir())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	r.Event("op", map[string]any{"n": 5})

	first := r.Aggregates()
	first["op"].Sums["n"] = 999    // mutate the returned Sums map
	first["injected"] = Aggregate{} // mutate the returned top-level map

	second := r.Aggregates()
	if second["op"].Sums["n"] != 5 {
		t.Errorf("internal sum corrupted by caller mutation: %v", second["op"].Sums["n"])
	}
	if _, ok := second["injected"]; ok {
		t.Errorf("caller-injected key leaked into recorder state")
	}
}

// Crossing maxBytes rotates events.ndjson to events.1.ndjson and continues in a
// fresh file, while the in-memory aggregates span the rotation intact. A record
// is ~60 bytes, so a 100-byte threshold rotates exactly once across two events:
// the first lands in events.1.ndjson, the second in a fresh events.ndjson.
func TestEventRotates(t *testing.T) {
	dir := t.TempDir()
	r, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer r.Close() //nolint:errcheck

	r.maxBytes = 100

	const n = 2
	for i := 0; i < n; i++ {
		r.Event("op", map[string]any{"n": 1})
	}

	if _, err := os.Stat(filepath.Join(dir, rotatedName)); err != nil {
		t.Fatalf("rotated file %s not created: %v", rotatedName, err)
	}

	// Both generations hold valid JSON and, for a single rotation, all records
	// survive. NOTE: rotation keeps only one generation — a further rotation
	// would overwrite events.1.ndjson and discard these records. The durable
	// record of totals is the in-memory aggregate, not the files.
	got := len(readLines(t, dir, rotatedName)) + len(readLines(t, dir, eventsFileName))
	if got != n {
		t.Errorf("records across one rotation = %d, want %d", got, n)
	}

	// Aggregates are in-memory and unaffected by the file rename.
	if c := r.Aggregates()["op"].Count; c != n {
		t.Errorf("count after rotation = %d, want %d", c, n)
	}

	// The live file's tracked size matches what is on disk after rotation.
	fi, err := os.Stat(filepath.Join(dir, eventsFileName))
	if err != nil {
		t.Fatalf("stat live file: %v", err)
	}
	if r.size != fi.Size() {
		t.Errorf("tracked size = %d, on-disk size = %d", r.size, fi.Size())
	}
}
