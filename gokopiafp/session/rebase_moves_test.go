package session

// prompts/155: an uncommitted move or rename must survive a rebase onto
// another writer's snapshot, the same way an uncommitted content edit does
// (design.md §5.2 "Moved / renamed", Q8 LWW). A moved record is not Dirty,
// and rebaseDir used to pair store children with the new listing by their
// current name, so:
//
//   - vanish: an external commit that changes the move's destination
//     directory forgot the moved item (its new name isn't upstream), while
//     its old placement already held a tombstone: gone everywhere;
//   - swap: delete X, rename Y to X, then an external commit in which X still
//     exists. Y matched X by name and took X's Base, losing Y's content.

import (
	"testing"
)

// moveBase sets up A with a committed base tree and a second client B on the
// same fake repository, at that base.
func moveBase(t *testing.T, files map[string]string, dirs ...string) (m *Manager, a, b uint64, s *Session, fake *fakeRepo) {
	t.Helper()

	m = NewManager()
	a, fake = newFakeSession(t, m)
	s, _ = m.session(a)

	ids := map[string]string{"": "root"}

	for _, d := range dirs {
		parent, name := splitParent(d)
		ids[d] = createDir(t, m, a, ids[parent], name).ID
	}

	for path, content := range files {
		parent, name := splitParent(path)
		createFile(t, m, a, ids[parent], name, content)
	}

	commit(t, m, a)

	b = openOnFake(t, m, fake, s.source)

	return m, a, b, s, fake
}

func splitParent(path string) (string, string) {
	for i := len(path) - 1; i >= 0; i-- {
		if path[i] == '/' {
			return path[:i], path[i+1:]
		}
	}

	return "", path
}

// externalAdd has B create a file and commit.
func externalAdd(t *testing.T, m *Manager, b uint64, dirPath, name string) {
	t.Helper()

	createFile(t, m, b, resolvePath(t, m, b, dirPath), name, "external "+name)
	commit(t, m, b)
}

// latestContent reads path from the repository's latest snapshot through a
// fresh client.
func latestContent(t *testing.T, m *Manager, fake *fakeRepo, source, path string) string {
	t.Helper()

	c := openOnFake(t, m, fake, source)

	return readAll(t, m, c, path)
}

func latestHas(t *testing.T, m *Manager, fake *fakeRepo, source, dirPath, name string) bool {
	t.Helper()

	c := openOnFake(t, m, fake, source)
	_, ok := enumerate(t, m, c, resolvePath(t, m, c, dirPath))[name]

	return ok
}

func modify(t *testing.T, m *Manager, handle uint64, args map[string]any) {
	t.Helper()

	call(t, m, map[string]any{"op": "item.modify", "handle": handle, "args": args})
}

// TestRebaseKeepsUncommittedReparent: the vanish shape, by reparent.
func TestRebaseKeepsUncommittedReparent(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"f": "f content"}, "d0")

	fID := resolvePath(t, m, a, "f")
	d0 := resolvePath(t, m, a, "d0")
	modify(t, m, a, map[string]any{"itemID": fID, "newParentID": d0})

	externalAdd(t, m, b, "d0", "b-1")
	rebase(t, m, a)

	rec, ok := s.st.Get(fID)
	if !ok || rec.Tombstone {
		t.Fatalf("the moved file %s was forgotten by the rebase (ok=%v tombstone=%v)", fID, ok, rec.Tombstone)
	}

	if rec.ParentID != d0 || rec.Name != "f" {
		t.Fatalf("moved file at (%s, %q), want (%s, %q)", rec.ParentID, rec.Name, d0, "f")
	}

	if got := enumerate(t, m, a, d0); got["f"].ID != fID || got["b-1"].ID == "" {
		t.Fatalf("d0 lists %+v, want f (%s) and b-1", got, fID)
	}

	commit(t, m, a)

	if got := latestContent(t, m, fake, s.source, "d0/f"); got != "f content" {
		t.Fatalf("latest d0/f = %q, want %q", got, "f content")
	}

	if latestHas(t, m, fake, s.source, "", "f") {
		t.Fatal("latest still has f at its old placement")
	}

	if got := latestContent(t, m, fake, s.source, "d0/b-1"); got != "external b-1" {
		t.Fatalf("latest d0/b-1 = %q", got)
	}
}

// TestRebaseKeepsUncommittedRename: the vanish shape, by rename in place.
func TestRebaseKeepsUncommittedRename(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"f": "f content"})

	fID := resolvePath(t, m, a, "f")
	modify(t, m, a, map[string]any{"itemID": fID, "newName": "g"})

	externalAdd(t, m, b, "", "b-1")
	rebase(t, m, a)

	if rec, ok := s.st.Get(fID); !ok || rec.Tombstone || rec.Name != "g" {
		t.Fatalf("the renamed file %s was lost by the rebase: %+v ok=%v", fID, rec, ok)
	}

	got := enumerate(t, m, a, "root")
	if got["g"].ID != fID {
		t.Fatalf("root lists %+v, want g = %s", got, fID)
	}

	if _, ok := got["f"]; ok {
		t.Fatalf("root lists the old name f again: %+v", got)
	}

	commit(t, m, a)

	if got := latestContent(t, m, fake, s.source, "g"); got != "f content" {
		t.Fatalf("latest g = %q, want %q", got, "f content")
	}

	if latestHas(t, m, fake, s.source, "", "f") {
		t.Fatal("latest still has f")
	}
}

// TestRebaseKeepsRenameOntoDeletedName: the swap shape. Delete X, rename Y to
// X, and an external commit in which X (and Y) still exist.
func TestRebaseKeepsRenameOntoDeletedName(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"X": "x content", "Y": "y content"})

	xID := resolvePath(t, m, a, "X")
	yID := resolvePath(t, m, a, "Y")

	call(t, m, map[string]any{"op": "item.delete", "handle": a, "args": map[string]any{"itemID": xID}})
	modify(t, m, a, map[string]any{"itemID": yID, "newName": "X"})

	externalAdd(t, m, b, "", "b-1")
	rebase(t, m, a)

	got := enumerate(t, m, a, "root")
	if got["X"].ID != yID {
		t.Fatalf("root lists X as %q, want Y's ID %s: %+v", got["X"].ID, yID, got)
	}

	if _, ok := got["Y"]; ok {
		t.Fatalf("root lists Y again: %+v", got)
	}

	if c := readAll(t, m, a, "X"); c != "y content" {
		t.Fatalf("A reads X = %q, want Y's content", c)
	}

	commit(t, m, a)

	if c := latestContent(t, m, fake, s.source, "X"); c != "y content" {
		t.Fatalf("latest X = %q, want %q", c, "y content")
	}

	if latestHas(t, m, fake, s.source, "", "Y") {
		t.Fatal("latest still has Y")
	}
}

// TestRebaseMovedDirectoryTakesUpstreamEdits: a clean directory moved
// locally, edited inside by another client. The move is kept and the
// directory's base advances, so the next commit doesn't revert the other
// client's edit (the moved record is matched by its base identity).
func TestRebaseMovedDirectoryTakesUpstreamEdits(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"d/in": "old"}, "d", "e")

	dID := resolvePath(t, m, a, "d")
	inID := resolvePath(t, m, a, "d/in")
	eID := resolvePath(t, m, a, "e")
	modify(t, m, a, map[string]any{"itemID": dID, "newParentID": eID})

	modify(t, m, b, map[string]any{"itemID": resolvePath(t, m, b, "d/in"), "contentPath": writeTemp(t, "new")})
	commit(t, m, b)
	rebase(t, m, a)

	if rec, ok := s.st.Get(dID); !ok || rec.ParentID != eID || rec.Name != "d" {
		t.Fatalf("moved directory lost: %+v ok=%v", rec, ok)
	}

	if c := readAll(t, m, a, "e/d/in"); c != "new" {
		t.Fatalf("A reads e/d/in = %q, want the upstream edit", c)
	}

	if id := resolvePath(t, m, a, "e/d/in"); id != inID {
		t.Fatalf("e/d/in is %s, want the stable ID %s", id, inID)
	}

	commit(t, m, a)

	if c := latestContent(t, m, fake, s.source, "e/d/in"); c != "new" {
		t.Fatalf("latest e/d/in = %q, want %q", c, "new")
	}

	if latestHas(t, m, fake, s.source, "", "d") {
		t.Fatal("latest still has d at its old placement")
	}
}

// TestRebaseKeepsMoveIntoUpstreamDeletedDir: a file moved into a directory
// that another client deleted. The local move wins (LWW) and the directory
// is kept, with a conflict, instead of forgetting the moved file with it.
func TestRebaseKeepsMoveIntoUpstreamDeletedDir(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"f": "f content", "d/g": "g"}, "d")

	fID := resolvePath(t, m, a, "f")
	d := resolvePath(t, m, a, "d")
	modify(t, m, a, map[string]any{"itemID": fID, "newParentID": d})

	call(t, m, map[string]any{"op": "item.delete", "handle": b,
		"args": map[string]any{"itemID": resolvePath(t, m, b, "d"), "recursive": true}})
	commit(t, m, b)
	rebase(t, m, a)

	if rec, ok := s.st.Get(fID); !ok || rec.Tombstone || rec.ParentID != d {
		t.Fatalf("file moved into an upstream-deleted directory was lost: %+v ok=%v", rec, ok)
	}

	commit(t, m, a)

	if c := latestContent(t, m, fake, s.source, "d/f"); c != "f content" {
		t.Fatalf("latest d/f = %q", c)
	}
}

// TestRebaseNewDirOverDeletedNameStaysEmpty: delete directory d, create a
// new, empty d, and an external commit in which the old d still exists. The
// new d is local-only; the upstream d is the one deleted locally, so its
// children must not reappear under the new one (found by
// TestDirEnumerateProperty with uncommitted moves, prompts/155).
func TestRebaseNewDirOverDeletedNameStaysEmpty(t *testing.T) {
	m, a, b, s, fake := moveBase(t, map[string]string{"d/old": "old"}, "d")

	call(t, m, map[string]any{"op": "item.delete", "handle": a,
		"args": map[string]any{"itemID": resolvePath(t, m, a, "d"), "recursive": true}})
	newD := createDir(t, m, a, "root", "d").ID

	externalAdd(t, m, b, "", "b-1")
	rebase(t, m, a)

	if got := enumerate(t, m, a, newD); len(got) != 0 {
		t.Fatalf("the new d lists %+v; want it empty", got)
	}

	if rec, _ := s.st.Get(newD); rec.Base != nil {
		t.Fatalf("the new d took the deleted d's Base: %s", rec.Base)
	}

	commit(t, m, a)

	if latestHas(t, m, fake, s.source, "d", "old") {
		t.Fatal("latest has the deleted d/old again")
	}
}
