package session

// prompts/120 sub-prompt A, invariant I1 ("one item, one answer"), worked in
// prompts/146: for every item, dir.enumerate's entry in its parent's listing
// and item.get must agree on every field. Three Go builders produce those
// answers (itemFromRecordLive for stored records, itemFromDirEntry for a
// base child registered during its first listing, neverIndexSentinelItemFor
// for the synthetic `.metadata_never_index`), so each is compared on a fresh
// store (first listing, itemFromDirEntry), on a second listing and after a
// reopen (records), and for the record states of design.md §5.2.

import (
	"encoding/json"
	"fmt"
	"path"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// itemDiff lists every Item field where a and b differ. Times compare with
// Equal and an empty map equals a nil one, as both reach Swift the same way.
func itemDiff(a, b Item) []string {
	var out []string

	va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
	for i := 0; i < va.NumField(); i++ {
		name := va.Type().Field(i).Name
		x, y := va.Field(i).Interface(), vb.Field(i).Interface()

		switch xv := x.(type) {
		case time.Time:
			if !xv.Equal(y.(time.Time)) {
				out = append(out, fmt.Sprintf("%s: %v ≠ %v", name, xv, y))
			}

			continue
		case map[string][]byte:
			if len(xv) == 0 && len(y.(map[string][]byte)) == 0 {
				continue
			}
		}

		if !reflect.DeepEqual(x, y) {
			out = append(out, fmt.Sprintf("%s: %v ≠ %v", name, x, y))
		}
	}

	return out
}

// listDir is dir.enumerate's items for dirID, in the order returned.
func listDir(t *testing.T, m *Manager, handle uint64, dirID string) []Item {
	t.Helper()

	var out struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(call(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle, "args": map[string]any{"itemID": dirID},
	}), &out); err != nil {
		t.Fatal(err)
	}

	return out.Items
}

// walkConsistent lists every directory reachable from root (not descending
// into packages, which fileproviderd never sees inside) and checks each
// child against item.get. It returns the listed items by path.
func walkConsistent(t *testing.T, label string, m *Manager, handle uint64) map[string]Item {
	t.Helper()

	all := map[string]Item{}

	var walk func(dirID, dirPath string)
	walk = func(dirID, dirPath string) {
		seen := map[string]bool{}

		for _, kid := range listDir(t, m, handle, dirID) {
			p := path.Join(dirPath, kid.Name)

			if seen[kid.Name] {
				t.Errorf("%s: %s listed twice", label, p)
			}

			seen[kid.Name] = true

			if kid.Parent != dirID {
				t.Errorf("%s: %s listed under %q but has parent %q", label, p, dirID, kid.Parent)
			}

			if d := itemDiff(kid, itemGet(t, m, handle, kid.ID)); len(d) > 0 {
				t.Errorf("%s: %s (id %s): dir.enumerate and item.get disagree: %s", label, p, kid.ID, strings.Join(d, "; "))
			}

			all[p] = kid

			if kid.Type == "d" && kid.PackageType == "" {
				walk(kid.ID, p)
			}
		}
	}

	walk(store.RootID, "")

	if len(all) == 0 {
		t.Fatalf("%s: walk listed nothing", label)
	}

	return all
}

// sameListing checks that two walks listed the same paths with the same items.
func sameListing(t *testing.T, label string, want, got map[string]Item) {
	t.Helper()

	var paths []string
	for p := range want {
		paths = append(paths, p)
	}

	for p := range got {
		if _, ok := want[p]; !ok {
			paths = append(paths, p)
		}
	}

	sort.Strings(paths)

	for _, p := range paths {
		w, okW := want[p]
		g, okG := got[p]

		switch {
		case !okG:
			t.Errorf("%s: %s missing", label, p)
		case !okW:
			t.Errorf("%s: %s appeared", label, p)
		default:
			if d := itemDiff(w, g); len(d) > 0 {
				t.Errorf("%s: %s changed: %s", label, p, strings.Join(d, "; "))
			}
		}
	}
}

// openStateDir opens source on stateDir with the auto-snapshot debounce
// neutralized, like openSession. The caller closes it.
func openStateDir(t *testing.T, m *Manager, source, stateDir string) uint64 {
	t.Helper()

	var out struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": source, "stateDir": stateDir,
		},
	}), &out); err != nil {
		t.Fatal(err)
	}

	if s, ok := m.session(out.Handle); ok {
		s.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))
	}

	return out.Handle
}

func closeHandle(t *testing.T, m *Manager, handle uint64) {
	t.Helper()
	call(t, m, map[string]any{"op": "repo.close", "handle": handle})
}

// TestConsistencyFixtureEnumerateMatchesItemGet: the P0 fixture on a fresh
// store, where every child is first answered by itemFromDirEntry; again on
// the same store, now from records; and after a reopen.
func TestConsistencyFixtureEnumerateMatchesItemGet(t *testing.T) {
	requireTestRepo(t)

	m := NewManager()
	stateDir := t.TempDir()

	h := openStateDir(t, m, testSource, stateDir)
	fresh := walkConsistent(t, "fresh store", m, h)
	sameListing(t, "second listing", fresh, walkConsistent(t, "second listing", m, h))
	closeHandle(t, m, h)

	h = openStateDir(t, m, testSource, stateDir)
	defer closeHandle(t, m, h)

	sameListing(t, "after reopen", fresh, walkConsistent(t, "after reopen", m, h))

	for _, p := range []string{"README.txt", "link-to-readme", "meta/xattr.txt", "meta/run.sh", "media/bigasset.bin"} {
		if _, ok := fresh[p]; !ok {
			t.Errorf("fixture walk is missing %s", p)
		}
	}
}

// TestConsistencyRecordStatesEnumerateMatchesItemGet covers the record
// states (design.md §5.2) and the special items: created file, directory and
// symlink, content-modified, renamed, reparented, metadata-modified,
// tombstoned, a package, and a file under `.git` (UnderGit, with the
// `.metadata_never_index` sentinel). It compares while dirty, after a
// commit, after a reopen, and on a fresh store built from that commit,
// where every child goes through itemFromDirEntry again.
func TestConsistencyRecordStatesEnumerateMatchesItemGet(t *testing.T) {
	requireTestRepo(t)

	m := NewManager()
	stateDir := t.TempDir()
	h := openStateDir(t, m, testSource, stateDir)
	s := retargetSession(t, m, h)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	source := s.source

	create := func(args map[string]any) Item {
		t.Helper()
		return decodeItem(t, call(t, m, map[string]any{"op": "item.create", "handle": h, "args": args}))
	}

	modify := func(args map[string]any) {
		t.Helper()
		call(t, m, map[string]any{"op": "item.modify", "handle": h, "args": args})
	}

	root := enumerateByID(t, m, h, store.RootID)
	meta := enumerateByID(t, m, h, root["meta"].ID)
	src := enumerateByID(t, m, h, enumerateByID(t, m, h, root["code"].ID)["src"].ID)
	media := enumerateByID(t, m, h, root["media"].ID)

	modify(map[string]any{"itemID": root["README.txt"].ID, "contentPath": writeTemp(t, "edited for 146\n")})
	create(map[string]any{"parentID": store.RootID, "name": "new.txt", "type": "f", "contentPath": writeTemp(t, "new\n")})
	dir := create(map[string]any{"parentID": store.RootID, "name": "newdir", "type": "d"})
	create(map[string]any{"parentID": dir.ID, "name": "inner.txt", "type": "f", "contentPath": writeTemp(t, "inner\n")})
	create(map[string]any{"parentID": store.RootID, "name": "newlink", "type": "s", "symlinkTarget": "README.txt"})

	git := create(map[string]any{"parentID": store.RootID, "name": ".git", "type": "d"})
	create(map[string]any{"parentID": git.ID, "name": "annex.mp4", "type": "f", "contentPath": writeTemp(t, "annex\n")})

	createPackageItem(t, m, h, writeBundle(t, nibFiles))

	modify(map[string]any{"itemID": meta["run.sh"].ID, "newName": "run2.sh"})
	modify(map[string]any{"itemID": src["file01.go"].ID, "newParentID": store.RootID})
	modify(map[string]any{
		"itemID": meta["xattr.txt"].ID, "userMode": 0o600,
		"xattrs": map[string][]byte{"org.example.fixture": []byte("changed for 146")},
	})

	gone := media["photo-01.jpg"].ID
	call(t, m, map[string]any{"op": "item.delete", "handle": h, "args": map[string]any{"itemID": gone}})

	dirty := walkConsistent(t, "dirty", m, h)

	for _, p := range []string{"README.txt", "new.txt", "newdir/inner.txt", "newlink", ".git/annex.mp4", "MainMenu.nib", "meta/run2.sh", "file01.go", "meta/xattr.txt"} {
		if _, ok := dirty[p]; !ok {
			t.Errorf("dirty walk is missing %s", p)
		}
	}

	if _, ok := dirty["media/photo-01.jpg"]; ok {
		t.Errorf("deleted media/photo-01.jpg is still listed")
	}

	callExpectError(t, m, map[string]any{"op": "item.get", "handle": h, "args": map[string]any{"itemID": gone}}, CodeNotFound)

	if !dirty["README.txt"].Dirty || !dirty[".git/annex.mp4"].UnderGit || dirty["newlink"].SymlinkTarget != "README.txt" {
		t.Errorf("record states not as set up: README dirty=%v, annex underGit=%v, newlink target=%q",
			dirty["README.txt"].Dirty, dirty[".git/annex.mp4"].UnderGit, dirty["newlink"].SymlinkTarget)
	}

	s.doSnapshot("manual")

	if n := s.st.DirtyCount(); n != 0 {
		t.Fatalf("store still has %d modified records after the commit", n)
	}

	committed := walkConsistent(t, "committed", m, h)
	closeHandle(t, m, h)

	h = openStateDir(t, m, source, stateDir)
	sameListing(t, "committed, after reopen", committed, walkConsistent(t, "committed, after reopen", m, h))
	closeHandle(t, m, h)

	// A fresh store on the committed snapshot: what another Mac, or a
	// remount, sees first.
	h2 := openStateDir(t, m, source, t.TempDir())
	defer closeHandle(t, m, h2)

	fresh := walkConsistent(t, "fresh store from the commit", m, h2)

	if a, ok := fresh[".git/annex.mp4"]; !ok || !a.UnderGit {
		t.Errorf("fresh store: .git/annex.mp4 listed=%v underGit=%v, want an UnderGit item (prompts/121 item 8)", ok, a.UnderGit)
	}

	if l := fresh["newlink"]; l.SymlinkTarget != "README.txt" {
		t.Errorf("fresh store: newlink target = %q, want README.txt", l.SymlinkTarget)
	}

	if _, ok := fresh[".git/"+neverIndexSentinelName]; !ok {
		t.Errorf("fresh store: .git has no %s", neverIndexSentinelName)
	}
}

// TestDirtySymlinkWithBaseIsUnreachable pins 121 item 7 as refuted:
// itemFromRecordLive reports no target for a dirty symlink with a Base, but
// no such record can exist. Only UpdateContent dirties a record that has a
// Base, and it refuses anything but a file; item.modify with contents goes
// through it. (Reconcile re-marks a record dirty only for a delta file named
// after it, and only file content is ever written there.)
func TestDirtySymlinkWithBaseIsUnreachable(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, noRetry(func(string) {}))

	link := enumerate(t, m, handle, store.RootID)["link-to-readme"]
	if link.Type != "s" || link.SymlinkTarget != "README.txt" {
		t.Fatalf("fixture link-to-readme = %+v, want a symlink to README.txt", link)
	}

	if err := s.st.UpdateContent(link.ID, strings.NewReader("not a link"), time.Now()); err == nil {
		t.Errorf("UpdateContent on a symlink with a Base succeeded")
	}

	data, err := json.Marshal(map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": link.ID, "contentPath": writeTemp(t, "not a link")},
	})
	if err != nil {
		t.Fatal(err)
	}

	var resp response
	if err := json.Unmarshal(m.Call(data), &resp); err != nil {
		t.Fatal(err)
	}

	if resp.Error == nil {
		t.Errorf("item.modify with contents on a symlink succeeded")
	}

	if rec, _ := s.st.Get(link.ID); rec.Dirty || rec.Base == nil {
		t.Fatalf("symlink record after the refused edits: dirty=%v base=%v", rec.Dirty, rec.Base != nil)
	}

	if got := itemGet(t, m, handle, link.ID); got.SymlinkTarget != "README.txt" || got.Dirty {
		t.Errorf("item.get after the refused edits = %+v, want a clean symlink to README.txt", got)
	}
}
