package stats

// White-box tests for Recorder and the logging gate. Three concerns:
// (1) events are collected correctly (per-kind Count/Last/Sums, nil-receiver
// safety, concurrency); (2) each typed event's accumulate folds the right
// numeric fields; (3) the logging gate controls durable output without
// affecting aggregation, and emitted events are pretty-printed JSON.
//
// These tests mutate process-global state (the loggingEnabled flag and the
// standard logger's output), so none of them use t.Parallel.

import (
	"bytes"
	"encoding/json"
	"log"
	"strings"
	"sync"
	"testing"
	"time"
)

// captureLog routes the standard logger through a GatedWriter at a buffer with
// logging enabled, restoring everything (and disabling logging) on cleanup.
func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(GatedWriter{W: &buf})
	log.SetFlags(0)
	SetLoggingEnabled(true)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
		SetLoggingEnabled(false)
	})

	return &buf
}

// --- collection correctness ---------------------------------------------------

// A recorder counts events per kind and stamps Last; distinct kinds do not
// bleed into one another.
func TestRecordCountsPerKind(t *testing.T) {
	r := New()

	before := time.Now().UTC()
	r.Record(FetchEvent{Bytes: 10})
	r.Record(FetchEvent{Bytes: 20})
	r.Record(PollEvent{Count: 1})
	after := time.Now().UTC()

	agg := r.Aggregates()
	if got := agg["fetch"].Count; got != 2 {
		t.Errorf("fetch count = %d, want 2", got)
	}
	if got := agg["poll"].Count; got != 1 {
		t.Errorf("poll count = %d, want 1", got)
	}
	if _, ok := agg["never"]; ok {
		t.Errorf("unrecorded kind present in aggregates")
	}

	last := agg["fetch"].Last
	if last.Before(before) || last.After(after) {
		t.Errorf("fetch Last = %v, want within [%v, %v]", last, before, after)
	}
}

// A nil *Recorder is documented as valid and inert: Record drops, Aggregates is
// nil. Guards at call sites depend on this.
func TestNilRecorderIsInert(t *testing.T) {
	var r *Recorder

	r.Record(FetchEvent{Bytes: 1}) // must not panic
	if got := r.Aggregates(); got != nil {
		t.Errorf("nil Aggregates = %v, want nil", got)
	}
}

// Record is mutex-guarded; under -race, concurrent writers must still produce an
// exact total count and sum with no lost updates.
func TestRecordConcurrent(t *testing.T) {
	r := New()

	const goroutines, per = 8, 100

	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				r.Record(StoreEvent{Op: "drain", Batch: 1})
			}
		}()
	}
	wg.Wait()

	agg := r.Aggregates()
	if got, want := agg["store"].Count, int64(goroutines*per); got != want {
		t.Errorf("count = %d, want %d", got, want)
	}
	if got, want := agg["store"].Sums["batch"], float64(goroutines*per); got != want {
		t.Errorf("sum = %v, want %v", got, want)
	}
}

// --- accumulate correctness ---------------------------------------------------

// Each event's accumulate folds exactly its numeric fields into the per-kind
// sums, additively across events.
func TestAccumulateSnapshotSums(t *testing.T) {
	r := New()

	r.Record(SnapshotEvent{Trigger: "a", FilesHashed: 3, FilesReused: 10, DurationMs: 100})
	r.Record(SnapshotEvent{Trigger: "b", FilesHashed: 4, FilesReused: 5, DurationMs: 50})

	sums := r.Aggregates()["snapshot"].Sums
	for k, want := range map[string]float64{
		"files_hashed": 7,
		"files_reused": 15,
		"duration_ms":  150,
		"clean_opens":  0,
	} {
		if sums[k] != want {
			t.Errorf("sum[%q] = %v, want %v", k, sums[k], want)
		}
	}
}

// Events with no numeric fields still count but contribute no sums.
func TestAccumulateNoNumericFields(t *testing.T) {
	r := New()

	r.Record(ReconcileEvent{Result: "orphan", Content: "x.1"})

	a := r.Aggregates()["reconcile"]
	if a.Count != 1 {
		t.Errorf("reconcile count = %d, want 1", a.Count)
	}
	if len(a.Sums) != 0 {
		t.Errorf("reconcile sums = %v, want empty", a.Sums)
	}
}

// Aggregates returns a deep copy: mutating the result must not corrupt the
// recorder's internal state, and repeated calls are independent.
func TestAggregatesReturnsIndependentCopy(t *testing.T) {
	r := New()

	r.Record(StoreEvent{Op: "drain", Batch: 5})

	first := r.Aggregates()
	first["store"].Sums["batch"] = 999 // mutate the returned Sums map
	first["injected"] = Aggregate{}    // mutate the returned top-level map

	second := r.Aggregates()
	if second["store"].Sums["batch"] != 5 {
		t.Errorf("internal sum corrupted by caller mutation: %v", second["store"].Sums["batch"])
	}
	if _, ok := second["injected"]; ok {
		t.Errorf("caller-injected key leaked into recorder state")
	}
}

// --- logging gate -------------------------------------------------------------

// With logging on, Record emits "stats <kind>" plus indented (pretty) JSON that
// round-trips to the event's fields.
func TestRecordLogsPrettyJSON(t *testing.T) {
	buf := captureLog(t)

	r := New()
	r.Record(SnapshotEvent{Trigger: "unit-test", FilesHashed: 1})

	out := buf.String()
	if !strings.HasPrefix(out, "stats snapshot\n") {
		t.Fatalf("missing header line: %q", out)
	}
	if !strings.Contains(out, "\n  \"trigger\": \"unit-test\"") {
		t.Errorf("output is not pretty-printed JSON: %q", out)
	}

	// The JSON payload (everything after the header line) is valid.
	payload := strings.TrimPrefix(out, "stats snapshot\n")
	var m map[string]any
	if err := json.Unmarshal([]byte(payload), &m); err != nil {
		t.Fatalf("payload not valid JSON: %v\n%s", err, payload)
	}
	if m["trigger"] != "unit-test" {
		t.Errorf("trigger = %v, want unit-test", m["trigger"])
	}
}

// With logging off, Record writes nothing to the logger but still aggregates.
func TestRecordSilentWhenLoggingDisabled(t *testing.T) {
	var buf bytes.Buffer

	oldOut := log.Writer()
	log.SetOutput(GatedWriter{W: &buf})
	SetLoggingEnabled(false)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		SetLoggingEnabled(false)
	})

	r := New()
	r.Record(SnapshotEvent{Trigger: "quiet", FilesHashed: 2})

	if buf.Len() != 0 {
		t.Errorf("logging disabled but wrote: %q", buf.String())
	}
	if got := r.Aggregates()["snapshot"].Count; got != 1 {
		t.Errorf("aggregation gated by logging flag: count = %d, want 1", got)
	}
}

// GatedWriter reports a full write (so the standard logger never errors) but
// only forwards bytes while logging is enabled.
func TestGatedWriterDropsWhenDisabled(t *testing.T) {
	var buf bytes.Buffer
	w := GatedWriter{W: &buf}

	SetLoggingEnabled(false)
	t.Cleanup(func() { SetLoggingEnabled(false) })

	n, err := w.Write([]byte("hello"))
	if err != nil || n != 5 {
		t.Fatalf("Write while disabled = (%d, %v), want (5, nil)", n, err)
	}
	if buf.Len() != 0 {
		t.Errorf("bytes leaked while disabled: %q", buf.String())
	}

	SetLoggingEnabled(true)
	if _, err := w.Write([]byte("hi")); err != nil {
		t.Fatalf("Write while enabled: %v", err)
	}
	if buf.String() != "hi" {
		t.Errorf("forwarded = %q, want %q", buf.String(), "hi")
	}
}
