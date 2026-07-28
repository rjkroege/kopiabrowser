package session

// Rebase surfaces external changes by marking items changed/removed; the
// working-set change feed must carry those to Finder (updates as didUpdate,
// removals as didDeleteItems). This tests that wiring directly; the rebase diff
// itself is covered by gokopiafp.TestRebaseFastForwardsMutableTop. (For the
// fixture source the store is already at the latest manifest, so rebaseToLatest
// is a no-op here and doesn't interfere.)

import (
	"testing"
)

func TestWorkingSetCarriesRebaseChanges(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	ctx := contextForTest()

	// Baseline the reported set so the .snapshots diff is empty and only our
	// marked items show up.
	if _, err := s.snapshotsBaseline(ctx); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	root := enumerate(t, m, handle, "root")

	// Root also carries the synthetic `.snapshots` entry (ops.go), which has no
	// store record; picking it here would make markItemsChanged mark an ID
	// snapshotsChanges can never resolve via s.st.Get, so it'd silently vanish
	// from ch.Added and fail the assertion below through no fault of the code
	// under test. Skip it and mark a real mutable-top item instead.
	var changedID string
	for name, it := range root {
		if name == SnapshotsName {
			continue
		}
		changedID = it.ID
		break
	}
	if changedID == "" {
		t.Fatal("no root items to mark")
	}

	// Model a rebase result: one item advanced, one item removed upstream.
	s.markItemsChanged(changedID)
	s.markItemsRemoved("i-removed-by-rebase")

	ch, err := s.snapshotsChanges(ctx)
	if err != nil {
		t.Fatalf("snapshotsChanges: %v", err)
	}

	updated := false
	for _, it := range ch.Added {
		if it.ID == changedID {
			updated = true
		}
	}
	if !updated {
		t.Errorf("changed item %q not reported as an update: %+v", changedID, ch.Added)
	}

	removed := false
	for _, id := range ch.Removed {
		if id == "i-removed-by-rebase" {
			removed = true
		}
	}
	if !removed {
		t.Errorf("removed item not reported as a deletion: %v", ch.Removed)
	}
}
