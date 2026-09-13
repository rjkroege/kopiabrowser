package session

// Tests for Manager's request inter-arrival/dispatch-rate instrumentation
// (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md):
// fileproviderd's own request pacing is otherwise invisible to us except as
// call cadence, so this turns it into logged, first-class data instead of
// something re-derived by hand from raw timestamps during an incident.

import (
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

// TestRecordDispatchFlushSummarizesCorrectly pins the percentile math against
// known synthetic inter-arrival gaps, independent of real request timing:
// directly manipulate the "last seen" clock so each successive recordDispatch
// call reports an exactly-known gap, then check the flushed DispatchEvent's
// min/p50/p99/max against hand-computed expectations.
func TestRecordDispatchFlushSummarizesCorrectly(t *testing.T) {
	m := NewManager()
	buf := captureStatsLog(t)

	const op = "test.op"

	// Seed "last" so the very first recordDispatch call below produces a real
	// gap instead of being swallowed as the (gap-less) first-ever dispatch.
	base := time.Now().Add(-time.Hour)
	m.dispatchLast[op] = base

	// Backdate "last" by (n - i) ms before each call, i = 1..n, so the gap
	// recorded on call i is exactly i ms — a fully known sorted distribution.
	n := dispatchFlushThreshold
	for i := 1; i <= n; i++ {
		m.dispatchMu.Lock()
		m.dispatchLast[op] = time.Now().Add(-time.Duration(i) * time.Millisecond)
		m.dispatchMu.Unlock()

		m.recordDispatch(op)
	}

	aggs := statstest.Aggregates(buf.Snapshot())

	agg, ok := aggs["dispatch"]
	if !ok {
		t.Fatalf("no dispatch event logged; log:\n%s", buf.Snapshot().String())
	}

	if agg.Count != 1 {
		t.Fatalf("dispatch events logged = %d, want exactly 1 (one flush at threshold)", agg.Count)
	}

	wantMin := int64(1)
	wantP50 := int64(n/2 + 1)
	wantP99 := int64(int(float64(n-1)*0.99) + 1)
	wantMax := int64(n)

	if got := int64(agg.Sums["min_ms"]); got != wantMin {
		t.Errorf("min_ms = %d, want %d", got, wantMin)
	}
	if got := int64(agg.Sums["p50_ms"]); got != wantP50 {
		t.Errorf("p50_ms = %d, want %d", got, wantP50)
	}
	if got := int64(agg.Sums["p99_ms"]); got != wantP99 {
		t.Errorf("p99_ms = %d, want %d", got, wantP99)
	}
	if got := int64(agg.Sums["max_ms"]); got != wantMax {
		t.Errorf("max_ms = %d, want %d", got, wantMax)
	}
}

// TestManagerCallRecordsDispatchPerOp confirms the actual wiring — that
// Manager.Call itself, not just a direct recordDispatch call, feeds this
// instrumentation, and that different op kinds are tracked independently
// (a storm on one op must not dilute or delay another op's own summary).
func TestManagerCallRecordsDispatchPerOp(t *testing.T) {
	m := NewManager()
	buf := captureStatsLog(t)

	// +1: the first call only establishes "last" and records no gap.
	for i := 0; i < dispatchFlushThreshold+1; i++ {
		m.Call([]byte(`{"op":"test.alpha"}`))
	}

	aggs := statstest.Aggregates(buf.Snapshot())

	alpha, ok := aggs["dispatch"]
	if !ok {
		t.Fatalf("no dispatch event logged after %d test.alpha calls", dispatchFlushThreshold)
	}

	if got := int64(alpha.Sums["count"]); got != int64(dispatchFlushThreshold) {
		t.Errorf("test.alpha dispatch count = %d, want %d", got, dispatchFlushThreshold)
	}

	// A second op kind, well under its own threshold, must not have flushed
	// yet — per-op isolation, not a shared global counter.
	for i := 0; i < 3; i++ {
		m.Call([]byte(`{"op":"test.beta"}`))
	}

	m.dispatchMu.Lock()
	betaPending := len(m.dispatchGaps["test.beta"])
	m.dispatchMu.Unlock()

	if betaPending != 2 { // 3 calls => 2 gaps (first call establishes "last" only)
		t.Errorf("test.beta pending gaps = %d, want 2 (no flush yet)", betaPending)
	}
}
