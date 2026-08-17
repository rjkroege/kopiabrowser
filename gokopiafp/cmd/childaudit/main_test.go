package main

// Unit tests for the audit logic driven by an in-memory DirReader (same
// pattern as gokopiafp/rebase_fake_test.go's fakeDirReader), so they run
// without a real store.bbolt or repository and can construct the exact
// "registered children incomplete relative to Base's true children" shape
// described in prompts/042-kopia-paths-diff-pim-divergence-not-staleness.md.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// entryJSON builds placeholder-compatible DirEntry JSON, mirroring
// gokopiafp's own test helper of the same name.
func entryJSON(name string, typ snapshot.EntryType, objID string) []byte {
	return []byte(fmt.Sprintf(`{"name":%q,"type":%q,"obj":%q}`, name, typ, objID))
}

type fakeDirReader struct {
	children map[string][][]byte
}

func (f *fakeDirReader) ReadDir(_ context.Context, dirEntryJSON []byte) ([][]byte, error) {
	var de struct {
		Obj string `json:"obj"`
	}
	if err := json.Unmarshal(dirEntryJSON, &de); err != nil {
		return nil, err
	}

	children, ok := f.children[de.Obj]
	if !ok {
		return nil, errors.New("fakeDirReader: unexpected ReadDir")
	}

	return children, nil
}

// LoadManifestInfo satisfies gokopiafp.DirReader (needed for the lineage
// descent check rebase.go now depends on); childaudit never exercises it.
func (f *fakeDirReader) LoadManifestInfo(_ context.Context, manifestID string) (gokopiafp.ManifestInfo, error) {
	return gokopiafp.ManifestInfo{}, errors.New("fakeDirReader: LoadManifestInfo not modeled")
}

func TestAuditOneFindsMissingRegistrationGap(t *testing.T) {
	// Reproduces 042's exact shape: _people's Base already points at the
	// current ObjectID (8 real children), but only 5 were ever registered —
	// alice/carol/random-contacts were dropped by an interrupted rebaseDir.
	rd := &fakeDirReader{children: map[string][][]byte{
		"peopleObj": {
			entryJSON("bob", snapshot.EntryTypeDirectory, "c1"),
			entryJSON("imessages", snapshot.EntryTypeDirectory, "c2"),
			entryJSON("oscar", snapshot.EntryTypeDirectory, "c3"),
			entryJSON("parents", snapshot.EntryTypeDirectory, "c4"),
			entryJSON("sybil", snapshot.EntryTypeDirectory, "c5"),
			entryJSON("alice", snapshot.EntryTypeDirectory, "c6"),
			entryJSON("carol", snapshot.EntryTypeDirectory, "c7"),
			entryJSON("random-contacts", snapshot.EntryTypeDirectory, "c8"),
		},
	}}

	d := dirNode{
		id:   "i3616",
		path: "pim/_people",
		rec:  store.Record{ID: "i3616", Base: entryJSON("_people", snapshot.EntryTypeDirectory, "peopleObj")},
	}

	children := map[string][]string{
		"i3616": {"c1", "c2", "c3", "c4", "c5"}, // only the 5 known-registered children
	}
	items := map[string]store.Record{
		"c1": {Name: "bob"},
		"c2": {Name: "imessages"},
		"c3": {Name: "oscar"},
		"c4": {Name: "parents"},
		"c5": {Name: "sybil"},
	}

	f, err := auditOne(context.Background(), rd, d, children, items, nil)
	if err != nil {
		t.Fatalf("auditOne: %v", err)
	}
	if f == nil {
		t.Fatal("auditOne returned no finding; want the 3-child gap flagged")
	}

	want := []string{"alice", "carol", "random-contacts"}
	if !equalStrings(f.Missing, want) {
		t.Errorf("Missing = %v, want %v", f.Missing, want)
	}
	if len(f.Extra) != 0 {
		t.Errorf("Extra = %v, want none", f.Extra)
	}
}

func TestAuditOneNoFindingWhenFullyRegistered(t *testing.T) {
	rd := &fakeDirReader{children: map[string][][]byte{
		"obj1": {
			entryJSON("a", snapshot.EntryTypeFile, "fa"),
			entryJSON("b", snapshot.EntryTypeFile, "fb"),
		},
	}}

	d := dirNode{id: "d1", path: "x", rec: store.Record{ID: "d1", Base: entryJSON("x", snapshot.EntryTypeDirectory, "obj1")}}
	children := map[string][]string{"d1": {"c1", "c2"}}
	items := map[string]store.Record{
		"c1": {Name: "a"},
		"c2": {Name: "b"},
	}

	f, err := auditOne(context.Background(), rd, d, children, items, nil)
	if err != nil {
		t.Fatalf("auditOne: %v", err)
	}
	if f != nil {
		t.Errorf("auditOne = %+v, want no finding for a fully-registered directory", f)
	}
}

func TestAuditOneIgnoresTombstonedAndDirtyEntries(t *testing.T) {
	// A tombstoned real child (locally deleted, not yet synced) must not be
	// flagged as missing; a dirty registered child the repo doesn't have yet
	// (locally created, not yet uploaded) must not be flagged as extra.
	rd := &fakeDirReader{children: map[string][][]byte{
		"obj1": {
			entryJSON("deleted-locally", snapshot.EntryTypeFile, "fa"),
		},
	}}

	d := dirNode{id: "d1", path: "x", rec: store.Record{ID: "d1", Base: entryJSON("x", snapshot.EntryTypeDirectory, "obj1")}}
	children := map[string][]string{"d1": {"c1"}}
	items := map[string]store.Record{
		"c1": {Name: "new-local-file", Dirty: true},
	}
	tombstones := map[string]map[string]bool{
		"d1": {"deleted-locally": true},
	}

	f, err := auditOne(context.Background(), rd, d, children, items, tombstones)
	if err != nil {
		t.Fatalf("auditOne: %v", err)
	}
	if f != nil {
		t.Errorf("auditOne = %+v, want no finding (tombstone + dirty both expected, not bugs)", f)
	}
}

func TestFlattenDirsAndResolveRoot(t *testing.T) {
	items := map[string]store.Record{
		store.RootID: {ID: store.RootID, Type: "d", Base: entryJSON("", snapshot.EntryTypeDirectory, "root-obj")},
		"i1":         {ID: "i1", ParentID: store.RootID, Name: "pim", Type: "d", Base: entryJSON("pim", snapshot.EntryTypeDirectory, "pim-obj")},
		"i2":         {ID: "i2", ParentID: "i1", Name: "_people", Type: "d", Base: entryJSON("_people", snapshot.EntryTypeDirectory, "people-obj")},
		"i3":         {ID: "i3", ParentID: "i2", Name: "file.txt", Type: "f"},
		"i4":         {ID: "i4", ParentID: store.RootID, Name: "unrelated", Type: "d", Base: entryJSON("unrelated", snapshot.EntryTypeDirectory, "u-obj")},
	}
	children := buildChildren(items)

	rootID, rootPath, err := resolveRoot(items, children, "pim/_people")
	if err != nil {
		t.Fatalf("resolveRoot: %v", err)
	}
	if rootID != "i2" || rootPath != "pim/_people" {
		t.Errorf("resolveRoot = (%q, %q), want (\"i2\", \"pim/_people\")", rootID, rootPath)
	}

	dirs := flattenDirs(items, children, rootID, rootPath)
	if len(dirs) != 1 || dirs[0].id != "i2" || dirs[0].path != "pim/_people" {
		t.Errorf("flattenDirs(scoped to pim/_people) = %+v, want exactly [i2 pim/_people]", dirs)
	}

	// Unscoped: every directory with a Base, "unrelated" included, "file.txt" excluded.
	allDirs := flattenDirs(items, children, store.RootID, "")
	if len(allDirs) != 4 {
		t.Errorf("flattenDirs(whole store) returned %d dirs, want 4 (root, pim, _people, unrelated)", len(allDirs))
	}
}

func TestResolveRootUnknownPath(t *testing.T) {
	items := map[string]store.Record{store.RootID: {ID: store.RootID}}
	children := buildChildren(items)

	if _, _, err := resolveRoot(items, children, "nope"); err == nil {
		t.Error("resolveRoot(unknown path) = nil error, want an error")
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
