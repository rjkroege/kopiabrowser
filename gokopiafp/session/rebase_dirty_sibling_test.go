package session

// Empirically checks a hypothesis raised while verifying
// prompts/044-rebase-does-not-signal-live-enumerator.md's fix against the live
// domain: does an uncommitted (dirty, not-yet-snapshotted) local edit inside a
// directory block rebaseToLatest from picking up an unrelated external
// addition to a SIBLING item in the SAME directory, made by another kopia
// client that already committed a snapshot? If true, mutating something in
// Finder while a background snapshot lands elsewhere would silently freeze
// reconciliation for that whole directory — a much narrower, and different,
// failure mode than 044's (which happened with no local mutations in flight
// at all).

import (
	"encoding/json"
	"testing"
)

// createItemForTest issues item.create and returns the new item's ID.
func createItemForTest(t *testing.T, m *Manager, handle uint64, parentID, name, kind, contentPath string) string {
	t.Helper()

	args := map[string]any{"parentID": parentID, "name": name, "type": kind}
	if contentPath != "" {
		args["contentPath"] = contentPath
	}

	resp := call(t, m, map[string]any{"op": "item.create", "handle": handle, "args": args})

	var created struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(resp, &created); err != nil {
		t.Fatalf("decode item.create: %v", err)
	}

	return created.Item.ID
}

func TestExternalAdditionSurvivesLocalDirtySiblingInSameDirectory(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)

	sA, ok := m.session(handleA)
	if !ok {
		t.Fatal("no session")
	}

	source := sA.source
	ctx := contextForTest()

	// _people/ with one existing child, snapshotted as the shared baseline
	// both "clients" start from.
	peopleID := createItemForTest(t, m, handleA, "root", "_people", "d", "")
	createItemForTest(t, m, handleA, peopleID, "bob.txt", "f", writeTemp(t, "bob"))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

	// Locally, in Finder, mutate _people: create a new file that is NOT yet
	// snapshotted — it sits dirty in store.bbolt, exactly like an edit
	// in-flight when a poll happens.
	createItemForTest(t, m, handleA, peopleID, "mynote.txt", "f", writeTemp(t, "local edit"))

	mynoteID, ok := sA.st.ChildID(peopleID, "mynote.txt")
	if !ok {
		t.Fatal("mynote.txt not registered locally")
	}
	if rec, _ := sA.st.Get(mynoteID); !rec.Dirty {
		t.Fatal("test setup invalid: mynote.txt should be dirty (unsnapshotted)")
	}
	if peopleRec, _ := sA.st.Get(peopleID); peopleRec.Dirty {
		t.Fatal("test setup invalid: _people's own record should not be dirty merely because a child inside it is dirty")
	}

	// Another client (B) opens the same source at the baseline (bob.txt
	// only — B never sees mynote.txt, which A never snapshotted) and adds a
	// new file to the SAME directory, then commits a snapshot.
	handleB := openOnFake(t, m, fake, source)

	bPeople, ok := enumerate(t, m, handleB, "root")["_people"]
	if !ok {
		t.Fatal("client B: _people not visible at its own baseline")
	}

	createItemForTest(t, m, handleB, bPeople.ID, "alice.txt", "f", writeTemp(t, "external"))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "external"}})

	// A's working-set feed rebases while mynote.txt is still dirty and
	// unsnapshotted.
	ch, err := sA.workingSetChanges(ctx)
	if err != nil {
		t.Fatalf("workingSetChanges: %v", err)
	}

	// The external addition must still be picked up despite the dirty sibling.
	if _, ok := sA.st.ChildID(peopleID, "alice.txt"); !ok {
		t.Error("external addition (alice.txt) was NOT picked up while a sibling (mynote.txt) was locally dirty " +
			"— confirms the hypothesis: a local mutation in flight blocks reconciliation of the rest of the directory")
	}

	// The local dirty edit must survive untouched (last-writer-wins) — proves
	// the fix isn't achieved by discarding local edits.
	if rec, ok := sA.st.Get(mynoteID); !ok {
		t.Error("local dirty edit (mynote.txt) was lost during rebase")
	} else if !rec.Dirty {
		t.Error("local dirty edit (mynote.txt) should still be dirty/unsnapshotted after rebase")
	}

	// And the feed must carry the addition, with _people as its parent
	// (prompts/147: fileproviderd updates _people from it; 044's container
	// signal is gone) — otherwise store.bbolt would be correct but Finder
	// would never see alice.txt.
	aliceID, _ := sA.st.ChildID(peopleID, "alice.txt")

	found := false
	for _, it := range ch.Added {
		if it.ID == aliceID && it.Parent == peopleID {
			found = true
		}
	}
	if !found {
		t.Errorf("alice.txt (%s) under _people missing from the feed despite a genuine external addition, merely because a sibling was locally dirty; added = %+v", aliceID, ch.Added)
	}
}
