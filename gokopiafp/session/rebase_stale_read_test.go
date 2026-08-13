package session

// Regression test for prompts/034-rebase-resurrects-deleted-item-after-upload-commit.md:
// store.CommitSnapshot purges a deleted item's tombstone the instant our OWN
// upload commits the deletion, synchronously with advancing baseManifest.
// rebaseToLatest fetches "latest" through what is, in production, a
// logically separate read handle (design Q4 / gokopiafp/kopiafp.go Refresh)
// that can still lag behind that same commit. This pins the fake's read
// visibility to the pre-delete manifest — modeling that lag — and checks
// that rebaseToLatest's manifest-recency guard refuses to reconcile against
// it, rather than resurrecting the just-deleted item
// (gokopiafp.TestRebaseResurrectsTombstoneAlreadyPurgedByOwnCommit proves
// the underlying primitive has no such awareness on its own).

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestRebaseToLatestDoesNotResurrectAcrossStaleReadHandle(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	ctx := contextForTest()

	mkdir := func(path, name string) {
		call(t, m, map[string]any{"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": resolvePath(t, m, handle, path), "name": name, "type": "d"}})
	}
	rm := func(path string, recursive bool) {
		call(t, m, map[string]any{"op": "item.delete", "handle": handle,
			"args": map[string]any{"itemID": resolvePath(t, m, handle, path), "recursive": recursive}})
	}
	snapshot := func() manifestOut {
		res := call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
			"args": map[string]any{"trigger": "test"}})

		var out struct {
			Manifest manifestOut `json:"manifest"`
		}

		mustUnmarshal(t, res, &out)

		return out.Manifest
	}

	mkdir("", "foo")

	manWithFoo := snapshot()

	// Pin the fake's read-handle visibility at the manifest that still has
	// foo — models a read handle that hasn't Refresh()ed past this point.
	fake.pinReadCeiling(len(fake.snaps))

	rm("foo", true)

	manWithoutFoo := snapshot() // CommitSnapshot purges foo's tombstone here.

	if manWithoutFoo.ID == manWithFoo.ID {
		t.Fatal("delete did not produce a new manifest")
	}

	if _, ok := s.st.ChildID(store.RootID, "foo"); ok {
		t.Fatal("foo still resolves locally right after its own delete commit")
	}

	// A poll now lands in the window: the store's baseManifest already
	// advanced past manWithFoo (CommitSnapshot ran synchronously), but the
	// pinned read handle still reports manWithFoo as latest.
	if err := s.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}

	if _, ok := s.st.ChildID(store.RootID, "foo"); ok {
		t.Error("foo was resurrected by rebaseToLatest reconciling against a stale (pre-delete) manifest")
	}

	if got := s.st.GetMeta("baseManifest"); got != manWithoutFoo.ID {
		t.Errorf("baseManifest = %q after the guarded no-op rebase; want it left at %q (the real latest)", got, manWithoutFoo.ID)
	}

	// Once the read handle catches up, a real external change should still
	// rebase normally (the guard must not wedge rebaseToLatest forever).
	fake.unpinReadCeiling()

	if err := s.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest after unpin: %v", err)
	}

	if _, ok := s.st.ChildID(store.RootID, "foo"); ok {
		t.Error("foo reappeared after the read handle caught up")
	}
}
