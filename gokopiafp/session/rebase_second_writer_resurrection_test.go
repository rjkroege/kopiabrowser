package session

// Follow-up to prompts/034-rebase-resurrects-deleted-item-after-upload-commit.md.
// 034's fix guards against reconciling against a manifest that is OLDER than
// our own already-advanced base (the "our own read handle lags our own
// commit" race). It does not, and structurally cannot, guard against a
// manifest that is genuinely NEWER by wall-clock StartTime but was built by a
// second writer whose own local copy predates our delete — because
// store.CommitSnapshot purges ALL outstanding tombstones store-wide on ANY
// commit (store.go CommitSnapshot, the sortedKeys(s.modified) loop), not just
// the ones the commit itself concerns. Once that purge has happened, nothing
// distinguishes "this name is absent because I deleted it" from "this name
// was simply never registered" — so a later, real, newer manifest that still
// contains the deleted name is indistinguishable from a legitimate external
// addition.
//
// This directly tests the user's live recollection: alice/carol/
// random-contacts were visible under pim/_people in Finder, were deleted
// there, vanished — and the delete was never reflected in the repository
// (they came back). Modeled here as two independent kopia clients (A =
// deletes locally and commits; B = opened before the delete, never sees it,
// makes an unrelated edit to the SAME directory, and commits later).

// Since prompts/126 the guard is structural: client B's commit rebases onto
// A's delete first (stage 1, modeled by fakeRepo.CreateSnapshot), so B's
// manifest no longer has alice/. 047's lineage-tagged tombstones, the
// earlier guard, were removed in stage 3.

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestSecondWriterResurrectsDeleteCommittedByFirstWriter(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)

	sA, ok := m.session(handleA)
	if !ok {
		t.Fatal("no session")
	}

	source := sA.source
	ctx := contextForTest()

	// Shared baseline both clients start from: _people/{bob.txt, alice/note.txt}.
	peopleID := createItemForTest(t, m, handleA, "root", "_people", "d", "")
	createItemForTest(t, m, handleA, peopleID, "bob.txt", "f", writeTemp(t, "bob"))
	aliceID := createItemForTest(t, m, handleA, peopleID, "alice", "d", "")
	createItemForTest(t, m, handleA, aliceID, "note.txt", "f", writeTemp(t, "alice's note"))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

	// Client B opens now, at the baseline — its own store hydrates alice/
	// as a normal base-backed child it has never touched and never deletes.
	handleB := openOnFake(t, m, fake, source)

	// Client A deletes alice/ in Finder (recursive: it has a child file)
	// and commits — this is a real, correctly-propagated delete on A's side.
	call(t, m, map[string]any{"op": "item.delete", "handle": handleA,
		"args": map[string]any{"itemID": aliceID, "recursive": true}})

	if _, ok := sA.st.ChildID(peopleID, "alice"); ok {
		t.Fatal("alice still resolves locally right after its own delete")
	}

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "delete-alice"}})

	if _, ok := sA.st.ChildID(peopleID, "alice"); ok {
		t.Fatal("alice resolves locally right after its own delete's commit")
	}

	// Client B, unaware of A's delete (its own store still has alice/note.txt
	// registered, untouched, from the shared baseline), makes an unrelated
	// edit to the SAME directory and commits — a later, genuinely-newer
	// manifest that still contains alice/ purely because B's local copy
	// never saw the delete.
	bPeople, ok := enumerate(t, m, handleB, "root")["_people"]
	if !ok {
		t.Fatal("client B: _people not visible at its own baseline")
	}

	createItemForTest(t, m, handleB, bPeople.ID, "newfile-from-b.txt", "f", writeTemp(t, "unrelated edit"))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "unrelated-edit"}})

	// Client A polls/rebases through its ordinary (unpinned) read path — no
	// stale-read-handle race needed at all.
	if err := sA.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}

	if _, ok := sA.st.ChildID(peopleID, "alice"); ok {
		t.Error("BUG CONFIRMED: alice/ was resurrected by a later manifest from a second writer " +
			"whose own copy predated the delete — matches the user's live recollection of " +
			"alice/carol/random-contacts reappearing under pim/_people after being deleted in Finder")
	}

	// The unrelated legitimate addition from B must still land correctly —
	// this is not a case for suppressing all of B's manifest, just alice.
	if _, ok := sA.st.ChildID(peopleID, "newfile-from-b.txt"); !ok {
		t.Error("newfile-from-b.txt (a legitimate, unrelated external addition in the same rebase) was not picked up")
	}

	if id, ok := sA.st.ChildID(store.RootID, "_people"); !ok || id != peopleID {
		t.Error("_people's own item ID did not survive rebase")
	}
}
