package gokopiafp

// prompts/126 merge rules for rebaseDir, on the in-memory reader:
// metadata-only edits give way, decision 2 (they deleted a folder, we
// changed something inside) and decision 3 (we deleted a folder, they
// changed something inside).

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestRebaseMetadataOnlyEditGivesWayToUpstreamChange(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("a.txt", snapshot.EntryTypeFile, "aaaaaaaa01"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.SetModTime(id, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("a.txt", snapshot.EntryTypeFile, "aaaaaaaa02"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	rec, _ := st.Get(id)
	if rec.Modified() || rec.MetaModified {
		t.Errorf("metadata-only edit survived an upstream change: modified=%v metaModified=%v", rec.Modified(), rec.MetaModified)
	}

	if !strings.Contains(string(rec.Base), "aaaaaaaa02") {
		t.Errorf("base not advanced to upstream: %s", rec.Base)
	}

	if len(res.Conflicts) != 0 {
		t.Errorf("conflicts %v; a metadata-only edit giving way is not a conflict", res.Conflicts)
	}
}

func TestRebaseMetadataOnlyDirForgottenWhenDeletedUpstream(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	dirID, err := st.Register(store.RootID, entryJSON("music-imported", snapshot.EntryTypeDirectory, "dddddddd01"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err := st.SetModTime(dirID, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("imported", snapshot.EntryTypeDirectory, "dddddddd02"))

	if _, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now()); err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if _, ok := st.Get(dirID); ok {
		t.Error("a folder whose only local change was its date survived its deletion upstream")
	}

	// The fake store's root counts as modified on its own (hydrated with an
	// empty name), so look only below it.
	for _, rec := range st.ModifiedRecords() {
		if rec.ID != store.RootID {
			t.Errorf("modified record left: %+v", rec)
		}
	}
}

// Decision 2: docs/ was deleted upstream; we created notes.txt in it and
// have a clean other.txt registered there. Only notes.txt comes back, in a
// local docs/.
func TestRebaseKeepsOnlyOurEditsUnderUpstreamDelete(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "8888888888"))
	if err != nil {
		t.Fatal(err)
	}

	subID, err := st.Register(docsID, entryJSON("sub", snapshot.EntryTypeDirectory, "8888888801"))
	if err != nil {
		t.Fatal(err)
	}

	otherID, err := st.Register(docsID, entryJSON("other.txt", snapshot.EntryTypeFile, "8888888802"))
	if err != nil {
		t.Fatal(err)
	}

	notesID, err := st.CreateFile(subID, "notes.txt", strings.NewReader("ours"), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("elsewhere.txt", snapshot.EntryTypeFile, "9999999999"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	for _, id := range []string{docsID, subID} {
		rec, ok := st.Get(id)
		if !ok {
			t.Fatalf("folder %s on the path to our edit was forgotten", id)
		}

		if rec.Base != nil {
			t.Errorf("folder %s still base-backed; its other base children would come back", id)
		}
	}

	if _, ok := st.Get(notesID); !ok {
		t.Error("our new file was forgotten")
	}

	if _, ok := st.Get(otherID); ok {
		t.Error("clean other.txt in the deleted folder survived")
	}

	if !contains(res.Removed, otherID) || !contains(res.Conflicts, docsID) {
		t.Errorf("result: removed %v conflicts %v; want other.txt removed and docs a conflict", res.Removed, res.Conflicts)
	}
}

// Decision 3: we deleted docs/ (not committed); upstream changed one file
// in it and added another. Only those two come back, in a local docs/.
func TestRebaseBringsBackOnlyUpstreamEditsUnderOurDelete(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	docsID, err := st.Register(store.RootID, entryJSON("docs", snapshot.EntryTypeDirectory, "8888888800"))
	if err != nil {
		t.Fatal(err)
	}

	if err := st.Delete(docsID, true); err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	// Base docs/: a.txt, b.txt, sub/ (unchanged), deep/ (x.txt changed upstream)
	r.set("8888888800",
		entryJSON("a.txt", snapshot.EntryTypeFile, "a000000001"),
		entryJSON("b.txt", snapshot.EntryTypeFile, "b000000001"),
		entryJSON("sub", snapshot.EntryTypeDirectory, "5000000001"),
		entryJSON("deep", snapshot.EntryTypeDirectory, "d000000001"))
	r.set("d000000001", entryJSON("x.txt", snapshot.EntryTypeFile, "e000000001"), entryJSON("y.txt", snapshot.EntryTypeFile, "f000000001"))
	// Upstream docs/: a.txt changed, b.txt same, new.txt added, sub/ same, deep/x.txt changed.
	r.set("8888888899",
		entryJSON("a.txt", snapshot.EntryTypeFile, "a000000002"),
		entryJSON("b.txt", snapshot.EntryTypeFile, "b000000001"),
		entryJSON("deep", snapshot.EntryTypeDirectory, "d000000002"),
		entryJSON("new.txt", snapshot.EntryTypeFile, "c000000001"),
		entryJSON("sub", snapshot.EntryTypeDirectory, "5000000001"))
	r.set("d000000002", entryJSON("x.txt", snapshot.EntryTypeFile, "e000000002"), entryJSON("y.txt", snapshot.EntryTypeFile, "f000000001"))
	r.set("2222222222", entryJSON("docs", snapshot.EntryTypeDirectory, "8888888899"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	got := map[string]bool{}

	var walk func(id, prefix string)
	walk = func(id, prefix string) {
		for _, c := range st.ChildrenOf(id) {
			got[prefix+c.Name] = c.Base == nil

			if c.Type == string(snapshot.EntryTypeDirectory) {
				walk(c.ID, prefix+c.Name+"/")
			}
		}
	}
	walk(store.RootID, "")

	want := []string{"docs", "docs/a.txt", "docs/new.txt", "docs/deep", "docs/deep/x.txt"}
	if len(got) != len(want) {
		t.Errorf("store holds %v; want exactly %v", got, want)
	}

	for _, p := range want {
		if _, ok := got[p]; !ok {
			t.Errorf("%s missing; store holds %v", p, got)
		}
	}

	if !got["docs"] || !got["docs/deep"] {
		t.Errorf("revived folders must be local (no Base): %v", got)
	}

	if !contains(res.Conflicts, docsID) {
		t.Errorf("conflicts %v; want docs", res.Conflicts)
	}

	if _, _, tomb := st.TombstoneManifestFor(store.RootID, "docs"); tomb {
		t.Error("docs is still tombstoned")
	}
}

// A pending delete of something upstream didn't change stands, and is no
// conflict.
func TestRebasePendingDeleteStandsWhenUpstreamUnchanged(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("gone.txt", snapshot.EntryTypeFile, "aaaaaaaa01"))
	if err != nil {
		t.Fatal(err)
	}

	if err := st.Delete(id, false); err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	r.set("2222222222",
		entryJSON("gone.txt", snapshot.EntryTypeFile, "aaaaaaaa01"),
		entryJSON("other.txt", snapshot.EntryTypeFile, "bbbbbbbb01"))

	res, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now())
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if len(res.Conflicts) != 0 {
		t.Errorf("conflicts %v; want none", res.Conflicts)
	}

	if _, _, tomb := st.TombstoneManifestFor(store.RootID, "gone.txt"); !tomb {
		t.Error("our pending delete was undone")
	}
}

// Decision 3 for a file: they changed it, we deleted it; theirs comes back.
func TestRebasePendingFileDeleteGivesWayToUpstreamEdit(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore(t, "1111111111")

	id, err := st.Register(store.RootID, entryJSON("f.txt", snapshot.EntryTypeFile, "aaaaaaaa01"))
	if err != nil {
		t.Fatal(err)
	}

	if err := st.Delete(id, false); err != nil {
		t.Fatal(err)
	}

	r := newFakeDirReader()
	r.set("2222222222", entryJSON("f.txt", snapshot.EntryTypeFile, "aaaaaaaa02"))

	if _, err := Rebase(ctx, r, st, entryJSON("", snapshot.EntryTypeDirectory, "2222222222"), "manifest-2", time.Now()); err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	newID, ok := st.ChildID(store.RootID, "f.txt")
	if !ok {
		t.Fatal("their edited f.txt didn't come back")
	}

	rec, _ := st.Get(newID)
	if !strings.Contains(string(rec.Base), "aaaaaaaa02") {
		t.Errorf("f.txt is not their version: %s", rec.Base)
	}
}
