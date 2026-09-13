package store

// Tests for the store.Store.mu wait-time instrumentation
// (prompts/090-attribution-logging-fileproviderd-vs-kopiabrowser-latency.md),
// which closes prompts/006-item-get-dominates-storm-call-volume's long-open
// "profile store.Store.mu contention" task: rather than needing a live
// `sample` session against a real storm, Get/ChildrenOf now self-report how
// long callers actually waited to acquire the lock.

import (
	"bytes"
	"log"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()

	var buf bytes.Buffer

	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)

	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	return &buf
}

// TestRecordLockWaitFlushSummarizesCorrectly pins the percentile math against
// known synthetic wait times, independent of any real lock contention: feed
// recordLockWait exactly lockWaitFlushThreshold durations 1ms..N (repeating),
// and confirm the flushed LockEvent's min/p50/p99/max match hand-computed
// expectations for that known distribution.
func TestRecordLockWaitFlushSummarizesCorrectly(t *testing.T) {
	s, err := Open(t.TempDir(), stats.New())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close() //nolint:errcheck

	buf := captureLog(t)

	// Durations 1ms, 2ms, ..., lockWaitFlushThreshold ms — sorted order is
	// already known, so min/p50/p99/max are exactly computable by hand.
	for i := 1; i <= lockWaitFlushThreshold; i++ {
		s.recordLockWait(time.Duration(i) * time.Millisecond)
	}

	aggs := statstest.Aggregates(buf)

	lockAgg, ok := aggs["lock"]
	if !ok {
		t.Fatalf("no lock event logged; log:\n%s", buf.String())
	}

	if lockAgg.Count != 1 {
		t.Fatalf("lock events logged = %d, want exactly 1 (one flush at threshold)", lockAgg.Count)
	}

	n := lockWaitFlushThreshold
	wantMinUs := int64(1 * time.Millisecond / time.Microsecond)
	wantP50Us := int64(int64(n/2+1) * int64(time.Millisecond/time.Microsecond))
	wantP99Us := int64(int64(int(float64(n-1)*0.99)+1) * int64(time.Millisecond/time.Microsecond))
	wantMaxUs := int64(n) * int64(time.Millisecond/time.Microsecond)

	if got := int64(lockAgg.Sums["min_us"]); got != wantMinUs {
		t.Errorf("min_us = %d, want %d", got, wantMinUs)
	}
	if got := int64(lockAgg.Sums["p50_us"]); got != wantP50Us {
		t.Errorf("p50_us = %d, want %d", got, wantP50Us)
	}
	if got := int64(lockAgg.Sums["p99_us"]); got != wantP99Us {
		t.Errorf("p99_us = %d, want %d", got, wantP99Us)
	}
	if got := int64(lockAgg.Sums["max_us"]); got != wantMaxUs {
		t.Errorf("max_us = %d, want %d", got, wantMaxUs)
	}

	// The buffer must reset: one more sample must not immediately re-flush.
	s.recordLockWait(1 * time.Millisecond)

	if aggs2 := statstest.Aggregates(buf); aggs2["lock"].Count != 1 {
		t.Errorf("lock events after one post-flush sample = %d, want still 1", aggs2["lock"].Count)
	}
}

// TestStoreGetAndChildrenOfRecordLockWait confirms the actual wiring — that
// Get and ChildrenOf, the hot paths a live reconciliation storm drives
// (opItemGet/opDirEnumerate), really do feed recordLockWait and not just the
// direct-call path exercised above.
func TestStoreGetAndChildrenOfRecordLockWait(t *testing.T) {
	s, err := Open(t.TempDir(), stats.New())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer s.Close() //nolint:errcheck

	buf := captureLog(t)

	half := lockWaitFlushThreshold / 2
	for i := 0; i < half; i++ {
		s.Get("no-such-item")
	}
	for i := 0; i < lockWaitFlushThreshold-half; i++ {
		s.ChildrenOf("no-such-parent")
	}

	lockAgg, ok := statstest.Aggregates(buf)["lock"]
	if !ok {
		t.Fatalf("no lock event logged after %d Get/ChildrenOf calls; log:\n%s", lockWaitFlushThreshold, buf.String())
	}

	if lockAgg.Count != 1 {
		t.Errorf("lock events logged = %d, want exactly 1", lockAgg.Count)
	}

	if got := int64(lockAgg.Sums["count"]); got != int64(lockWaitFlushThreshold) {
		t.Errorf("lock event count field = %d, want %d", got, lockWaitFlushThreshold)
	}
}
