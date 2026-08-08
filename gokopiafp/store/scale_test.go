package store

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

// TestScaleLazyOpen registers ~100k clean items (simulating a large reified
// archive), then asserts the documents/design.md §5.1 lazy-store contract: reopening
// the store must NOT hydrate the items — open time and heap growth stay flat
// regardless of store size, because memory holds only the pending overlay
// and the (empty here) modified set.
func TestScaleLazyOpen(t *testing.T) {
	if testing.Short() {
		t.Skip("scale test skipped in -short mode")
	}

	const n = 100_000

	dir := t.TempDir()
	s := hydrated(t, dir)

	for i := 0; i < n; i++ {
		entry := fmt.Sprintf(`{"name":"f%06d.jpg","type":"f","size":1,"obj":"k%08x"}`, i, i)

		if _, err := s.Register(RootID, []byte(entry)); err != nil {
			t.Fatalf("Register #%d: %v", i, err)
		}
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	runtime.GC()

	var before runtime.MemStats

	runtime.ReadMemStats(&before)

	start := time.Now()

	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	elapsed := time.Since(start)

	runtime.GC()

	var after runtime.MemStats

	runtime.ReadMemStats(&after)

	// generous bounds: a hydrating implementation blows through both by an
	// order of magnitude (100k records ≈ tens of MB and a full bucket scan)
	if elapsed > 2*time.Second {
		t.Errorf("open took %v with %d records, want flat (< 2s)", elapsed, n)
	}

	if growth := int64(after.HeapAlloc) - int64(before.HeapAlloc); growth > 8<<20 {
		t.Errorf("open grew heap by %d bytes with %d records, want flat (< 8 MiB)", growth, n)
	}

	// lazy reads still work: point lookups against the cold store
	if got := s2.DirtyCount(); got != 0 {
		t.Errorf("DirtyCount = %d, want 0", got)
	}

	id, ok := s2.ChildID(RootID, "f050000.jpg")
	if !ok {
		t.Fatal("ChildID(f050000.jpg) not found after reopen")
	}

	rec, ok := s2.Get(id)
	if !ok || rec.Name != "f050000.jpg" || rec.Modified() {
		t.Errorf("Get(%s) = %+v, %v; want clean f050000.jpg", id, rec, ok)
	}

	// and the modified set stays O(delta): dirty one item, reopen, only it
	// is loaded eagerly
	if err := s2.Rename(id, RootID, "renamed.jpg"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	if got := s2.DirtyCount(); got != 2 { // moved record + tombstone at old name
		t.Errorf("DirtyCount after rename = %d, want 2", got)
	}
}
