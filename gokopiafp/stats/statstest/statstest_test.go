package statstest_test

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

// Aggregates counts events per kind; distinct kinds do not bleed together, and
// an unrecorded kind is absent.
func TestAggregatesCountsPerKind(t *testing.T) {
	agg := statstest.Aggregates([]stats.Event{
		stats.FetchEvent{Bytes: 10},
		stats.FetchEvent{Bytes: 20},
		stats.PollEvent{Count: 1},
	})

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
	agg := statstest.Aggregates([]stats.Event{
		stats.SnapshotEvent{Trigger: "a", FilesHashed: 3, FilesReused: 10, DurationMs: 100},
		stats.SnapshotEvent{Trigger: "b", FilesHashed: 4, FilesReused: 5, DurationMs: 50},
	})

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
	agg := statstest.Aggregates([]stats.Event{
		stats.ReconcileEvent{Result: "orphan", Content: "x.1"},
	})

	a := agg["reconcile"]
	if a.Count != 1 {
		t.Errorf("reconcile count = %d, want 1", a.Count)
	}
	if len(a.Sums) != 0 {
		t.Errorf("reconcile sums = %v, want empty", a.Sums)
	}
}

// An empty event stream aggregates to an empty map.
func TestAggregatesEmpty(t *testing.T) {
	if got := statstest.Aggregates(nil); len(got) != 0 {
		t.Errorf("empty aggregates = %v, want empty", got)
	}
}
