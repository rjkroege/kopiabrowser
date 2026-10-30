package session

// Tests for prompts/076's opHierarchyEvictable: the recursive-descendant
// listing behind the org.liqui.kopiabrowser.action.EvictHierarchy custom
// action. Coverage focuses on the classification split (clean file =>
// candidate, dirty file => skippedDirty, tombstoned/directory/symlink =>
// neither) since that split is exactly what keeps a bulk-eviction sweep
// from ever attempting (or Swift from ever wasting an evictItem round trip
// on) content the OS's own isUploaded-driven refusal already protects —
// see EvictionSafetyTests.swift and eviction_test.go for that invariant's
// other two pins.

import (
	"encoding/json"
	"testing"
	"time"
)

type hierarchyEvictableResp struct {
	Candidates   []string `json:"candidates"`
	SkippedDirty []string `json:"skippedDirty"`
}

func hierarchyEvictable(t *testing.T, m *Manager, handle uint64, itemID string) hierarchyEvictableResp {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "hierarchy.evictable", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	})

	var out hierarchyEvictableResp
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatalf("decode hierarchy.evictable: %v", err)
	}

	return out
}

func createFile(t *testing.T, m *Manager, handle uint64, parentID, name, content string) Item {
	t.Helper()

	tmp := writeTemp(t, content)

	return putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": parentID, "name": name, "type": "f", "contentPath": tmp},
	}))
}

func createDir(t *testing.T, m *Manager, handle uint64, parentID, name string) Item {
	t.Helper()

	return putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": parentID, "name": name, "type": "d"},
	}))
}

func containsID(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}

	return false
}

// TestHierarchyEvictableClassifiesDescendants builds a small tree with
// every case opHierarchyEvictable needs to distinguish — a clean file, a
// dirty (un-snapshotted) file, a clean file nested under a subdirectory
// (proving the walk actually recurses), and a deleted (tombstoned) file
// that must appear in neither list — and checks the split against all of
// them in one pass.
func TestHierarchyEvictableClassifiesDescendants(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // no automatic snapshot; forceSnapshot drives timing explicitly

	evictRoot := createDir(t, m, handle, "root", "evictroot")

	clean := createFile(t, m, handle, evictRoot.ID, "clean.txt", "already snapshotted\n")

	nested := createDir(t, m, handle, evictRoot.ID, "nested")
	nestedClean := createFile(t, m, handle, nested.ID, "nested-clean.txt", "also snapshotted, one level deeper\n")

	deleted := createFile(t, m, handle, evictRoot.ID, "to-delete.txt", "snapshotted then removed\n")

	// Snapshot now, before dirty.txt exists, so clean/nestedClean/deleted
	// are captured but dirty.txt is genuinely never snapshotted — a single
	// snapshot.create captures every currently-dirty record, so creating
	// dirty.txt beforehand would defeat this test's own premise.
	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	dirty := createFile(t, m, handle, evictRoot.ID, "dirty.txt", "never snapshotted\n")

	if it := getItem(t, m, handle, dirty.ID); !it.Dirty {
		t.Fatalf("dirty.txt fixture is unexpectedly clean — test no longer exercises the skippedDirty path")
	}

	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": deleted.ID},
	})

	got := hierarchyEvictable(t, m, handle, evictRoot.ID)

	if len(got.Candidates) != 2 || !containsID(got.Candidates, clean.ID) || !containsID(got.Candidates, nestedClean.ID) {
		t.Errorf("candidates = %v, want exactly [%s, %s] (order-independent)", got.Candidates, clean.ID, nestedClean.ID)
	}

	if len(got.SkippedDirty) != 1 || !containsID(got.SkippedDirty, dirty.ID) {
		t.Errorf("skippedDirty = %v, want exactly [%s]", got.SkippedDirty, dirty.ID)
	}

	if containsID(got.Candidates, deleted.ID) || containsID(got.SkippedDirty, deleted.ID) {
		t.Errorf("deleted (tombstoned) item %s appeared in the result %+v; a deleted item has nothing to evict", deleted.ID, got)
	}

	if containsID(got.Candidates, evictRoot.ID) || containsID(got.Candidates, nested.ID) {
		t.Errorf("a directory appeared in candidates: %+v; directories are never individually evictable", got)
	}
}

// TestHierarchyEvictableSingleFileRoot covers the custom action's
// TRUEPREDICATE activation rule degenerating to "evict this one file" when
// invoked directly on a plain file rather than a directory.
func TestHierarchyEvictableSingleFileRoot(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	clean := createFile(t, m, handle, "root", "single-clean.txt", "snapshotted\n")

	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	got := hierarchyEvictable(t, m, handle, clean.ID)
	if len(got.Candidates) != 1 || got.Candidates[0] != clean.ID || len(got.SkippedDirty) != 0 {
		t.Errorf("clean single-file root: got %+v, want candidates=[%s] skippedDirty=[]", got, clean.ID)
	}

	dirty := createFile(t, m, handle, "root", "single-dirty.txt", "never snapshotted\n")

	got = hierarchyEvictable(t, m, handle, dirty.ID)
	if len(got.SkippedDirty) != 1 || got.SkippedDirty[0] != dirty.ID || len(got.Candidates) != 0 {
		t.Errorf("dirty single-file root: got %+v, want candidates=[] skippedDirty=[%s]", got, dirty.ID)
	}
}

func TestHierarchyEvictableUnknownItemNotFound(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	callExpectError(t, m, map[string]any{
		"op": "hierarchy.evictable", "handle": handle,
		"args": map[string]any{"itemID": "no-such-item"},
	}, CodeNotFound)
}

// TestPrefetchEvictDropsResidentCacheEntry backs the fix for a live gap
// found 2026-09-14: EvictHierarchy freeing an item at the FileProvider
// level did nothing to gokopiafp's own prefetch cache (prompts/018), which
// can independently hold a large resident copy of that same content — a
// bulk eviction reclaimed far less disk than expected because of it. This
// pins the wiring: content.ensure makes an item resident, prefetch.evict
// (called by Extension.swift after a successful evictItem) must actually
// drop it.
func TestPrefetchEvictDropsResidentCacheEntry(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	media := enumerate(t, m, handle, enumerate(t, m, handle, "root")["media"].ID)
	big := media["bigasset.bin"]

	contentEnsure(t, m, handle, big.ID, 0, 100)

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	if s.prefetch.ResidentCount() == 0 {
		t.Fatal("content.ensure did not make bigasset.bin resident in the prefetch cache — fixture assumption broken")
	}

	call(t, m, map[string]any{
		"op": "prefetch.evict", "handle": handle,
		"args": map[string]any{"itemIDs": []string{big.ID}},
	})

	if s.prefetch.ResidentCount() != 0 {
		t.Errorf("prefetch.evict left %d resident entries, want 0", s.prefetch.ResidentCount())
	}
}

// TestPrefetchEvictIgnoresUnknownItemIDs confirms a batch containing IDs
// that were never made resident (the common case in a large hierarchy
// sweep — most candidates were never range-read) doesn't error the whole
// call.
func TestPrefetchEvictIgnoresUnknownItemIDs(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	call(t, m, map[string]any{
		"op": "prefetch.evict", "handle": handle,
		"args": map[string]any{"itemIDs": []string{"never-touched-1", "never-touched-2"}},
	})
}

// createPackageIn creates a nib package under parentID (prompts/074).
func createPackageIn(t *testing.T, m *Manager, handle uint64, parentID string) Item {
	t.Helper()

	return decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": parentID, "name": "MainMenu.nib", "type": "d",
			"contentPath": writeBundle(t, nibFiles), "packageType": nibType,
		},
	}))
}

// packageDescendants lists every live record under a package, at any depth.
func packageDescendants(t *testing.T, s *Session, pkgID string) []string {
	t.Helper()

	var out []string

	work := []string{pkgID}
	for len(work) > 0 {
		id := work[len(work)-1]
		work = work[:len(work)-1]

		for _, kid := range s.st.ChildrenOf(id) {
			out = append(out, kid.ID)
			work = append(work, kid.ID)
		}
	}

	if len(out) == 0 {
		t.Fatal("package has no stored descendants — fixture assumption broken")
	}

	return out
}

// TestHierarchyEvictablePackageIsOneItem pins prompts/115 problem 1, found
// live 2026-10-30: a whole-clone Remove Download "evicted" the 9 files
// inside three .nib packages (fileproviderd does not know them, so
// evictItem did nothing) and never offered the packages themselves. A
// package root is one candidate, and nothing inside it is listed.
func TestHierarchyEvictablePackageIsOneItem(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	top := createDir(t, m, handle, "root", "clone")
	plain := createFile(t, m, handle, top.ID, "README", "plain file\n")
	sub := createDir(t, m, handle, top.ID, "English.lproj")
	pkg := createPackageIn(t, m, handle, sub.ID)

	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	inside := packageDescendants(t, s, pkg.ID)

	got := hierarchyEvictable(t, m, handle, top.ID)

	if len(got.Candidates) != 2 || !containsID(got.Candidates, plain.ID) || !containsID(got.Candidates, pkg.ID) {
		t.Errorf("candidates = %v, want exactly [%s %s] (plain file and package root)", got.Candidates, plain.ID, pkg.ID)
	}

	if len(got.SkippedDirty) != 0 {
		t.Errorf("skippedDirty = %v, want none", got.SkippedDirty)
	}

	for _, id := range inside {
		if containsID(got.Candidates, id) || containsID(got.SkippedDirty, id) {
			t.Errorf("item %s inside the package was listed: %+v", id, got)
		}
	}

	// Invoked on the package itself, or on anything inside it, the action
	// applies to the package.
	for _, target := range append([]string{pkg.ID}, inside...) {
		got := hierarchyEvictable(t, m, handle, target)
		if len(got.Candidates) != 1 || got.Candidates[0] != pkg.ID || len(got.SkippedDirty) != 0 {
			t.Errorf("target %s: got %+v, want candidates=[%s]", target, got, pkg.ID)
		}
	}
}

// TestHierarchyEvictableDirtyPackageSkipped: a package with un-snapshotted
// content anywhere inside it goes in skippedDirty, as one item.
func TestHierarchyEvictableDirtyPackageSkipped(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	top := createDir(t, m, handle, "root", "clone")

	// Never snapshotted: the whole package is dirty.
	pkg := createPackageIn(t, m, handle, top.ID)

	got := hierarchyEvictable(t, m, handle, top.ID)
	if len(got.SkippedDirty) != 1 || got.SkippedDirty[0] != pkg.ID || len(got.Candidates) != 0 {
		t.Errorf("new package: got %+v, want skippedDirty=[%s] only", got, pkg.ID)
	}

	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	// Snapshotted, then edited inside: the root record itself is clean, but
	// a file under it is not.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{
			"itemID": pkg.ID, "contentPath": writeBundle(t, map[string]string{"classes.nib": "classes v2\n"}),
		},
	})

	if rec, _ := s.st.Get(pkg.ID); rec.Dirty {
		t.Fatal("package root is dirty itself — test no longer exercises a dirty descendant")
	}

	got = hierarchyEvictable(t, m, handle, top.ID)
	if len(got.SkippedDirty) != 1 || got.SkippedDirty[0] != pkg.ID || len(got.Candidates) != 0 {
		t.Errorf("edited package: got %+v, want skippedDirty=[%s] only", got, pkg.ID)
	}
}
