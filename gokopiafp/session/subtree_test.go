package session

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"
)

type subtreeResp struct {
	RootPath  string        `json:"rootPath"`
	Items     []SubtreeItem `json:"items"`
	Truncated bool          `json:"truncated"`
}

func debugSubtree(t *testing.T, m *Manager, handle uint64, itemID string) subtreeResp {
	t.Helper()

	var out subtreeResp
	if err := json.Unmarshal(call(t, m, map[string]any{
		"op": "debug.subtree", "handle": handle, "args": map[string]any{"itemID": itemID},
	}), &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// TestDebugSubtreeMatchesItemGet (prompts/151): the Audit Subtree listing
// holds every live item under the root, with the path fileproviderd shows
// and exactly the item item.get answers; no tombstone, no package
// descendant; a .git directory's sentinel is there, as in dir.enumerate.
func TestDebugSubtreeMatchesItemGet(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	top := createDir(t, m, handle, "root", "fp120")
	small := createFile(t, m, handle, top.ID, "small.txt", "hello\n")
	nested := createDir(t, m, handle, top.ID, "nested")
	createFile(t, m, handle, nested.ID, "deep.txt", "deep\n")
	git := createDir(t, m, handle, top.ID, ".git")
	gone := createFile(t, m, handle, top.ID, "gone.txt", "x\n")
	link := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": top.ID, "name": "link", "type": "s", "symlinkTarget": "small.txt"},
	}))
	pkg := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	// Move the package under the subtree.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": pkg.ID, "newParentID": top.ID},
	})

	if id := forceSnapshot(t, m, handle); id == "" {
		t.Fatal("snapshot did not complete")
	}

	call(t, m, map[string]any{"op": "item.delete", "handle": handle, "args": map[string]any{"itemID": gone.ID}})

	// One dirty edit after the snapshot.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": small.ID, "contentPath": writeTemp(t, "hello again\n")},
	})

	got := debugSubtree(t, m, handle, top.ID)

	if got.RootPath != "fp120" || got.Truncated {
		t.Errorf("rootPath %q truncated %v", got.RootPath, got.Truncated)
	}

	var paths []string
	for _, si := range got.Items {
		paths = append(paths, si.Path)
	}

	want := []string{".", ".git", ".git/.metadata_never_index", "MainMenu.nib", "link", "nested", "nested/deep.txt", "small.txt"}
	if !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v, want %v", paths, want)
	}

	for _, si := range got.Items {
		if strings.HasPrefix(si.Path, ".git/") {
			if si.Item.ID != neverIndexSentinelIDFor(git.ID) {
				t.Errorf("sentinel id %q", si.Item.ID)
			}

			continue
		}

		if g := getItem(t, m, handle, si.Item.ID); !reflect.DeepEqual(g, si.Item) {
			t.Errorf("%s: debug.subtree %+v != item.get %+v", si.Path, si.Item, g)
		}
	}

	byPath := map[string]Item{}
	for _, si := range got.Items {
		byPath[si.Path] = si.Item
	}

	if it := byPath["small.txt"]; !it.Dirty {
		t.Errorf("small.txt should be dirty: %+v", it)
	}

	if it := byPath["link"]; it.ID != link.ID || it.SymlinkTarget != "small.txt" {
		t.Errorf("link = %+v", it)
	}

	if it := byPath["MainMenu.nib"]; it.PackageType != nibType {
		t.Errorf("package = %+v", it)
	}

	// Inside a package: the package itself is listed.
	var inside string
	for _, kid := range s.st.ChildrenOf(pkg.ID) {
		inside = kid.ID
	}

	if inside == "" {
		t.Fatal("package has no children in the store")
	}

	if p := debugSubtree(t, m, handle, inside); len(p.Items) != 1 || p.Items[0].Item.ID != pkg.ID || p.RootPath != "fp120/MainMenu.nib" {
		t.Errorf("debug.subtree inside a package = %+v", p)
	}

	// A nested directory lists itself and its child.
	if f := debugSubtree(t, m, handle, nested.ID); len(f.Items) != 2 || f.RootPath != "fp120/nested" {
		t.Errorf("nested = %+v", f)
	}

	// The root of the domain.
	if r := debugSubtree(t, m, handle, "root"); r.RootPath != "." || r.Items[0].Path != "." {
		t.Errorf("root = %+v", r.Items[:1])
	}
}

func TestDebugSubtreeErrors(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	callExpectError(t, m, map[string]any{"op": "debug.subtree", "handle": handle, "args": map[string]any{"itemID": "nope"}}, CodeNotFound)
	callExpectError(t, m, map[string]any{"op": "debug.subtree", "handle": handle, "args": map[string]any{}}, CodeInvalidRequest)
}
