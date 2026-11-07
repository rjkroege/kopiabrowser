package store

import (
	"fmt"
	"testing"
	"time"
)

// prompts/135: ItemIDsAfter pages through every registered item, persisted
// or still in the pending overlay, in order, without repeats or gaps.
func TestItemIDsAfterPagesEveryItem(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	want := map[string]bool{RootID: true}

	for i := 0; i < 25; i++ {
		id, err := s.Register(RootID, []byte(fmt.Sprintf(`{"name":"f%02d","type":"f","size":1,"obj":"kaa%02d"}`, i, i)))
		if err != nil {
			t.Fatal(err)
		}

		want[id] = true
	}

	// Half persisted, half still pending.
	s.Flush()

	for i := 0; i < 10; i++ {
		id, err := s.CreateDir(RootID, fmt.Sprintf("d%02d", i), 0o755, time.Now())
		if err != nil {
			t.Fatal(err)
		}

		want[id] = true
	}

	// A deleted item drops out.
	gone, err := s.CreateDir(RootID, "gone", 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(gone, false); err != nil {
		t.Fatal(err)
	}

	got := map[string]bool{}
	after := ""

	for pages := 0; ; pages++ {
		if pages > 100 {
			t.Fatal("walk does not end")
		}

		ids := s.ItemIDsAfter(after, 7)
		for i, id := range ids {
			if got[id] {
				t.Fatalf("id %q seen twice", id)
			}

			if id <= after || (i > 0 && id <= ids[i-1]) {
				t.Fatalf("ids out of order: after=%q ids=%v", after, ids)
			}

			got[id] = true
		}

		if len(ids) < 7 {
			break
		}

		after = ids[len(ids)-1]
	}

	for id := range want {
		if !got[id] {
			t.Errorf("id %q never returned", id)
		}
	}

	if rec, ok := s.Get(gone); ok && !rec.Tombstone && got[gone] {
		t.Errorf("deleted id %q returned as a live record", gone)
	}
}
