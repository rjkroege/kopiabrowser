package gokopiafp

import (
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// prompts/158, decision 23: an item parked under a temporary name (its own
// rename hasn't arrived yet) is excluded from snapshots. A commit that runs
// while it is parked leaves it out, and it stays parked and pending for the
// next one.
func TestParkedRecordExcludedFromSnapshot(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	a := registerPath(t, ctx, r, st, latest.RootEntry, "media/photo-01.jpg")
	b := registerPath(t, ctx, r, st, latest.RootEntry, "media/photo-02.jpg")

	mediaID, _ := st.ChildID(store.RootID, "media")

	parked, err := st.RenameParking(a, mediaID, "photo-02.jpg")
	if err != nil || parked != b {
		t.Fatalf("RenameParking = %q, %v; want %q parked", parked, err, b)
	}

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	before := flatten(t, ctx, r, latest.RootEntry)
	after := flatten(t, ctx, r, res.Manifest.RootEntry)

	for p := range after {
		if strings.Contains(p, store.ParkedNamePrefix) {
			t.Errorf("snapshot holds the parked item at %q", p)
		}
	}

	if _, ok := after["media/photo-01.jpg"]; ok {
		t.Error("photo-01.jpg still in the snapshot after a was renamed away")
	}

	if after["media/photo-02.jpg"] != before["media/photo-01.jpg"] {
		t.Errorf("photo-02.jpg = %q, want a's entry %q", after["media/photo-02.jpg"], before["media/photo-01.jpg"])
	}

	rb, _ := st.Get(b)
	if rb.ParkedFrom == "" || !rb.Modified() {
		t.Errorf("b after the commit: parkedFrom=%q modified=%v, want still parked and pending", rb.ParkedFrom, rb.Modified())
	}
}
