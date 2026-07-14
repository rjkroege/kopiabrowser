package session

// Followup: after a snapshot the mutable-top items that went clean must be
// re-reported through the working-set change feed (snapshotsChanges → Swift
// didUpdate), or Finder's "waiting to upload" badge never clears even though
// the upload succeeded. The bug: the .workingSet signal on snapshot.completed
// reached an enumerateChanges that only diffed the .snapshots manifest set.

import (
	"encoding/json"
	"testing"
	"time"
)

func TestSnapshotReportsCleanedItemsToWorkingSet(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	// Long debounce: drive the snapshot synchronously so the assertions aren't
	// racing an auto-fire.
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	ctx := contextForTest()

	// Establish a base snapshot + reported set for the throwaway source, so the
	// working-set feed has a baseline to diff against.
	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}
	if _, err := s.snapshotsBaseline(ctx); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	// Create a new local file: it starts dirty ("not uploaded yet").
	tmp := writeTemp(t, "freshly added\n")
	resp := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "added.txt", "type": "f", "contentPath": tmp},
	})

	var created struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(resp, &created); err != nil {
		t.Fatal(err)
	}

	id := created.Item.ID
	if !created.Item.Dirty {
		t.Fatalf("freshly created item not dirty: %+v", created.Item)
	}

	// Snapshot it (this is what the debounce would have done).
	s.doSnapshot("manual")

	if s.st.DirtyCount() != 0 {
		t.Fatalf("store still dirty after snapshot: %d", s.st.DirtyCount())
	}

	// The working-set change feed must now re-report the item as clean so the
	// badge clears.
	ch, err := s.snapshotsChanges(ctx)
	if err != nil {
		t.Fatalf("snapshotsChanges: %v", err)
	}

	var found *Item
	for i := range ch.Added {
		if ch.Added[i].ID == id {
			found = &ch.Added[i]
		}
	}

	if found == nil {
		t.Fatalf("cleaned item %q not reported to the working set; added=%+v", id, ch.Added)
	}

	if found.Dirty || found.Uploading {
		t.Errorf("reported item dirty=%v uploading=%v; want both false (isUploaded=true)",
			found.Dirty, found.Uploading)
	}
}
