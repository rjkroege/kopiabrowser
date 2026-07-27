package statstest_test

import (
	"bytes"
	"log"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

// record logs events through a real stats.Recorder into a buffer, mirroring what
// the FFI does with a log path set, and returns the buffer for Aggregates to
// fold. It mutates the process-global standard logger, so callers must not run
// in parallel.
func record(t *testing.T, events ...stats.Event) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	rec := stats.New()
	for _, e := range events {
		rec.Record(e)
	}

	return &buf
}

// Aggregates counts events per kind; distinct kinds do not bleed together, and
// an unrecorded kind is absent.
func TestAggregatesCountsPerKind(t *testing.T) {
	agg := statstest.Aggregates(record(t,
		stats.FetchEvent{Bytes: 10},
		stats.FetchEvent{Bytes: 20},
		stats.PollEvent{Count: 1},
	))

	if got := agg["fetch"].Count; got != 2 {
		t.Errorf("fetch count = %d, want 2", got)
	}
	if got := agg["poll"].Count; got != 1 {
		t.Errorf("poll count = %d, want 1", got)
	}
	if _, ok := agg["never"]; ok {
		t.Errorf("unrecorded kind present in aggregates")
	}
}

// Each event's numeric fields fold into the per-kind sums, additively.
func TestAggregatesSnapshotSums(t *testing.T) {
	agg := statstest.Aggregates(record(t,
		stats.SnapshotEvent{Trigger: "a", FilesHashed: 3, FilesReused: 10, DurationMs: 100},
		stats.SnapshotEvent{Trigger: "b", FilesHashed: 4, FilesReused: 5, DurationMs: 50},
	))

	sums := agg["snapshot"].Sums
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
func TestAggregatesNoNumericFields(t *testing.T) {
	agg := statstest.Aggregates(record(t,
		stats.ReconcileEvent{Result: "orphan", Content: "x.1"},
	))

	a := agg["reconcile"]
	if a.Count != 1 {
		t.Errorf("reconcile count = %d, want 1", a.Count)
	}
	if len(a.Sums) != 0 {
		t.Errorf("reconcile sums = %v, want empty", a.Sums)
	}
}

// An empty log aggregates to an empty map, and non-event lines are ignored.
func TestAggregatesEmpty(t *testing.T) {
	if got := statstest.Aggregates(record(t)); len(got) != 0 {
		t.Errorf("empty aggregates = %v, want empty", got)
	}

	var buf bytes.Buffer
	buf.WriteString("freeform diagnostic, not an event\n")
	if got := statstest.Aggregates(&buf); len(got) != 0 {
		t.Errorf("non-event lines aggregated = %v, want empty", got)
	}
}

// Aggregates reads the buffer non-destructively, so the same log can be folded
// more than once (the before/after pattern the session tests rely on).
func TestAggregatesNonDestructive(t *testing.T) {
	buf := record(t, stats.FetchEvent{Bytes: 1})

	if got := statstest.Aggregates(buf)["fetch"].Count; got != 1 {
		t.Fatalf("first fold count = %d, want 1", got)
	}
	if got := statstest.Aggregates(buf)["fetch"].Count; got != 1 {
		t.Errorf("second fold count = %d, want 1 (buffer consumed?)", got)
	}
}
