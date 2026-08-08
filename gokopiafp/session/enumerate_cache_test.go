package session

// Regression coverage for documents/kopia-repo-backed-index.md: opDirEnumerate must not
// re-pay a live repo.ReadDir for a directory it has already fully listed at
// the same Base ObjectID — the fix for the reconciliation-storm round-trip
// cost documented in documents/fileproviderd-runs-forever.md.

import (
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// TestDirEnumerateSkipsRepoReadOnUnchangedBase is the core regression guard:
// enumerating the same unchanged directory twice must hit the repo exactly
// once, not twice — a reconciliation replay of already-known content should
// cost zero additional repo round trips.
func TestDirEnumerateSkipsRepoReadOnUnchangedBase(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("session not found")
	}

	rootRec, ok := s.st.Get(store.RootID)
	if !ok {
		t.Fatal("root record missing")
	}

	rootObjID := decodeObjID(t, rootRec.Base)

	if n := fake.readDirCallCount(rootObjID); n != 0 {
		t.Fatalf("readDirCallCount before any enumerate = %d, want 0", n)
	}

	enumerate(t, m, handle, store.RootID)

	if n := fake.readDirCallCount(rootObjID); n != 1 {
		t.Fatalf("readDirCallCount after first enumerate = %d, want 1", n)
	}

	rec, ok := s.st.Get(store.RootID)
	if !ok || rec.EnumeratedObjectID != rootObjID {
		t.Fatalf("EnumeratedObjectID after first enumerate = %q, ok=%v; want %q", rec.EnumeratedObjectID, ok, rootObjID)
	}

	// Replay: same directory, same Base ObjectID, no repo round trip.
	enumerate(t, m, handle, store.RootID)
	enumerate(t, m, handle, store.RootID)

	if n := fake.readDirCallCount(rootObjID); n != 1 {
		t.Errorf("readDirCallCount after two more enumerates = %d, want still 1 (cache hit)", n)
	}
}

// TestDirEnumerateRecordsOpEvents backs Step 0/4 of the plan: the stats log
// must distinguish a real repo read from a cache hit, so a reconciliation
// replay's cost can be verified after the fact instead of assumed.
func TestDirEnumerateRecordsOpEvents(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)

	buf := captureStatsLog(t)

	enumerate(t, m, handle, store.RootID) // repo (first time)
	enumerate(t, m, handle, store.RootID) // cache (replay)

	log := buf.Snapshot().String()

	if got := strings.Count(log, `"op":"dir.enumerate","source":"repo"`); got != 1 {
		t.Errorf("repo-source dir.enumerate events = %d, want 1; log:\n%s", got, log)
	}

	if got := strings.Count(log, `"op":"dir.enumerate","source":"cache"`); got != 1 {
		t.Errorf("cache-source dir.enumerate events = %d, want 1; log:\n%s", got, log)
	}
}

func decodeObjID(t *testing.T, baseJSON []byte) string {
	t.Helper()

	de, err := gokopiafp.DecodeDirEntry(baseJSON)
	if err != nil {
		t.Fatalf("decoding base for obj id: %v", err)
	}

	return de.ObjectID.String()
}
