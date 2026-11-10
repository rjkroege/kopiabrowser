package session

// prompts/158, decision 23 (prompts/164): a name swap through a temporary
// name (`mv A tmp; mv B A; mv tmp B`) reaches us coalesced, as "rename A to
// B's name" while B still holds it. modifyItem's header lets the provider
// "resolve the collision by moving one of the items away": the occupant is
// parked under a hidden temporary name until its own rename arrives.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// manifestRootSizes maps each name in manifestID's root to its size.
func manifestRootSizes(t *testing.T, s *Session, manifestID string) map[string]int64 {
	t.Helper()

	ctx := context.Background()

	root, err := s.repo.ManifestRoot(ctx, manifestID)
	if err != nil {
		t.Fatalf("ManifestRoot(%q): %v", manifestID, err)
	}

	children, err := s.repo.ReadDir(ctx, root)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	out := map[string]int64{}

	for _, c := range children {
		var de struct {
			Name string `json:"name"`
			Size int64  `json:"size"`
		}

		if err := json.Unmarshal(c, &de); err != nil {
			t.Fatalf("decoding child DirEntry: %v", err)
		}

		out[de.Name] = de.Size
	}

	return out
}

// manualCommits is retargetSession with a debounce that never fires during a
// test: commits happen only through snapshotNow, so a parked item can't be
// released by a stray debounced commit between two renames.
func manualCommits(t *testing.T, m *Manager, handle uint64) *Session {
	t.Helper()

	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	return s
}

// snapshotNow runs snapshot.create and returns the new manifest's ID.
func snapshotNow(t *testing.T, m *Manager, handle uint64) string {
	t.Helper()

	var out struct {
		Manifest struct {
			ID string `json:"id"`
		} `json:"manifest"`
	}

	mustUnmarshal(t, call(t, m, map[string]any{"op": "snapshot.create", "handle": handle}), &out)

	if out.Manifest.ID == "" {
		t.Fatal("snapshot.create returned no manifest")
	}

	return out.Manifest.ID
}

// swapPair creates swapA.txt ("A\n") and swapB.txt ("BB\n") and commits
// them, so both are base-backed records as on the guest (prompts/158).
func swapPair(t *testing.T, m *Manager, handle uint64) (a, b Item) {
	t.Helper()

	create := func(name, content string) Item {
		return itemFrom(t, call(t, m, map[string]any{
			"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": "root", "name": name, "type": "f", "contentPath": writeTemp(t, content)},
		}))
	}

	a = create("swapA.txt", "A\n")
	b = create("swapB.txt", "BB\n")

	snapshotNow(t, m, handle)

	return a, b
}

func renameReq(handle uint64, id, name string) map[string]any {
	return map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": id, "newName": name},
	}
}

func hasParkedName(names map[string]int64) []string {
	var out []string

	for n := range names {
		if strings.HasPrefix(n, store.ParkedNamePrefix) {
			out = append(out, n)
		}
	}

	return out
}

// The guest repro: fileproviderd sends "rename a to swapB.txt" while b still
// holds it, then b's own rename. Both must succeed, and the store and the
// next snapshot must agree with the disk: the contents follow their items.
func TestNameSwapThroughTempName(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := manualCommits(t, m, handle)

	a, b := swapPair(t, m, handle)

	moved := itemFrom(t, call(t, m, renameReq(handle, a.ID, "swapB.txt")))
	if moved.ID != a.ID || moved.Name != "swapB.txt" {
		t.Fatalf("rename a: answered %q %q, want %q swapB.txt", moved.ID, moved.Name, a.ID)
	}

	// b is parked, not gone.
	parked := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": b.ID}}))
	if !strings.HasPrefix(parked.Name, store.ParkedNamePrefix) || parked.Parent != "root" {
		t.Errorf("b while parked = %q under %q, want a %q name under root", parked.Name, parked.Parent, store.ParkedNamePrefix)
	}

	moved = itemFrom(t, call(t, m, renameReq(handle, b.ID, "swapA.txt")))
	if moved.ID != b.ID || moved.Name != "swapA.txt" {
		t.Fatalf("rename b: answered %q %q, want %q swapA.txt", moved.ID, moved.Name, b.ID)
	}

	root := enumerate(t, m, handle, "root")

	if root["swapA.txt"].ID != b.ID || root["swapB.txt"].ID != a.ID {
		t.Errorf("listing: swapA.txt=%q swapB.txt=%q, want %q %q", root["swapA.txt"].ID, root["swapB.txt"].ID, b.ID, a.ID)
	}

	for name := range root {
		if strings.HasPrefix(name, store.ParkedNamePrefix) {
			t.Errorf("listing still holds the parked name %q", name)
		}
	}

	sizes := manifestRootSizes(t, s, snapshotNow(t, m, handle))

	if sizes["swapA.txt"] != 3 || sizes["swapB.txt"] != 2 {
		t.Errorf("snapshot sizes: swapA.txt=%d swapB.txt=%d, want 3 2 (contents swapped relative to the disk)", sizes["swapA.txt"], sizes["swapB.txt"])
	}

	if p := hasParkedName(sizes); len(p) > 0 {
		t.Errorf("snapshot holds parked names %v", p)
	}

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount after the commit = %d, want 0 (items left waiting to upload)", n)
	}
}

// A three-way rotation, also through renames onto held names: each rename
// parks the current holder, and the last rename takes the first parked
// name back. Nothing is left parked.
func TestNameRotationOfThree(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := manualCommits(t, m, handle)

	create := func(name, content string) Item {
		return itemFrom(t, call(t, m, map[string]any{
			"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": "root", "name": name, "type": "f", "contentPath": writeTemp(t, content)},
		}))
	}

	x := create("rotX.txt", "x")
	y := create("rotY.txt", "yy")
	z := create("rotZ.txt", "zzz")

	snapshotNow(t, m, handle)

	call(t, m, renameReq(handle, x.ID, "rotY.txt")) // parks y
	call(t, m, renameReq(handle, y.ID, "rotZ.txt")) // parks z
	call(t, m, renameReq(handle, z.ID, "rotX.txt"))

	sizes := manifestRootSizes(t, s, snapshotNow(t, m, handle))

	if sizes["rotX.txt"] != 3 || sizes["rotY.txt"] != 1 || sizes["rotZ.txt"] != 2 {
		t.Errorf("snapshot sizes X=%d Y=%d Z=%d, want 3 1 2", sizes["rotX.txt"], sizes["rotY.txt"], sizes["rotZ.txt"])
	}

	if p := hasParkedName(sizes); len(p) > 0 {
		t.Errorf("snapshot holds parked names %v", p)
	}
}

// Decision 23: a parked item whose own rename never comes (here b, as if it
// had really been deleted on disk without telling us) is not lost. At the
// next commit it is reported to fileproviderd under its temporary name, an
// event tells Swift to log it at .error, and the snapshot keeps its bytes.
func TestParkedItemNeverRenamedIsReportedAtCommit(t *testing.T) {
	m := NewManager()

	events := make(chan string, 64)
	m.SetEventSink(func(j string) {
		select {
		case events <- j:
		default:
		}
	})

	handle := openSession(t, m, false)
	s := manualCommits(t, m, handle)

	a, b := swapPair(t, m, handle)

	call(t, m, renameReq(handle, a.ID, "swapB.txt"))

	// While parked, the feed doesn't report b: its own rename may still come.
	s.markItemsChanged(b.ID)

	for _, it := range feedOf(t, m, handle).Added {
		if it.ID == b.ID {
			t.Errorf("feed reported b (%q) while it was parked", it.Name)
		}
	}

	manifest := snapshotNow(t, m, handle)

	got := itemFrom(t, call(t, m, map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": b.ID}}))
	if !strings.HasPrefix(got.Name, store.ParkedNamePrefix) {
		t.Fatalf("b after the commit = %q, want its temporary %q name", got.Name, store.ParkedNamePrefix)
	}

	if !waitForEvent(t, events, `"kind":"rename.parked.unresolved"`, 3*time.Second) {
		t.Error("no rename.parked.unresolved event")
	}

	reported := false

	for _, it := range feedOf(t, m, handle).Added {
		if it.ID == b.ID && it.Name == got.Name {
			reported = true
		}
	}

	if !reported {
		t.Errorf("the feed after the commit did not report b under %q", got.Name)
	}

	sizes := manifestRootSizes(t, s, manifest)

	if sizes[got.Name] != 3 || sizes["swapB.txt"] != 2 {
		t.Errorf("snapshot: %s=%d swapB.txt=%d, want 3 2 (b's bytes lost)", got.Name, sizes[got.Name], sizes["swapB.txt"])
	}

	if _, ok := sizes["swapA.txt"]; ok {
		t.Error("snapshot still holds swapA.txt, which a renamed away")
	}

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("DirtyCount after the commit = %d, want 0", n)
	}

	// A later rename of b still works and gives it a real name.
	call(t, m, renameReq(handle, b.ID, "swapA.txt"))

	if r := enumerate(t, m, handle, "root"); r["swapA.txt"].ID != b.ID {
		t.Errorf("after b's late rename swapA.txt = %q, want %q", r["swapA.txt"].ID, b.ID)
	}
}
