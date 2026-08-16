package gokopiafp

// Unit tests for snapshotdiff.go, driven by an in-memory fake — same style as
// rebase_fake_test.go's fakeDirReader (entryJSON, ReadDir keyed by ObjectID,
// a ReadDir on an unconfigured id fails the test so pruning is verifiable).

import (
	"context"
	"testing"

	"github.com/kopia/kopia/snapshot"
)

// fakeManifestReader adds manifest-id resolution on top of fakeDirReader, for
// SnapshotDiff's ManifestRootReader.
type fakeManifestReader struct {
	*fakeDirReader
	roots map[string][]byte
}

func newFakeManifestReader() *fakeManifestReader {
	return &fakeManifestReader{fakeDirReader: newFakeDirReader(), roots: map[string][]byte{}}
}

func (f *fakeManifestReader) setRoot(manifestID string, rootJSON []byte) {
	f.roots[manifestID] = rootJSON
}

func (f *fakeManifestReader) ManifestRoot(_ context.Context, manifestID string) ([]byte, error) {
	root, ok := f.roots[manifestID]
	if !ok {
		return nil, errNotFoundManifest(manifestID)
	}

	return root, nil
}

type errNotFoundManifest string

func (e errNotFoundManifest) Error() string { return "fakeManifestReader: unknown manifest " + string(e) }

func diffPaths(t *testing.T, entries []DiffEntry) map[string]DiffEntry {
	t.Helper()

	out := make(map[string]DiffEntry, len(entries))
	for _, e := range entries {
		out[e.Path+"#"+e.Kind] = e
	}

	return out
}

func TestSnapshotDiffNoOpWhenRootObjectIDUnchanged(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader() // deliberately empty: any ReadDir call fails the test

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	if len(entries) != 0 {
		t.Errorf("unchanged root produced entries: %+v", entries)
	}
}

func TestSnapshotDiffAddedRemovedModified(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader()

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "2222222222"))

	r.set("1111111111",
		entryJSON("stays.txt", snapshot.EntryTypeFile, "aaaaaaaaaa"),
		entryJSON("gone.txt", snapshot.EntryTypeFile, "bbbbbbbbbb"),
		entryJSON("edited.txt", snapshot.EntryTypeFile, "cccccccccc"),
	)
	r.set("2222222222",
		entryJSON("stays.txt", snapshot.EntryTypeFile, "aaaaaaaaaa"),
		entryJSON("edited.txt", snapshot.EntryTypeFile, "dddddddddd"),
		entryJSON("new.txt", snapshot.EntryTypeFile, "eeeeeeeeee"),
	)

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	got := diffPaths(t, entries)

	if _, ok := got["gone.txt#removed"]; !ok {
		t.Errorf("missing gone.txt#removed: %+v", entries)
	}

	if _, ok := got["new.txt#added"]; !ok {
		t.Errorf("missing new.txt#added: %+v", entries)
	}

	if _, ok := got["edited.txt#modified"]; !ok {
		t.Errorf("missing edited.txt#modified: %+v", entries)
	}

	if _, ok := got["stays.txt#modified"]; ok {
		t.Errorf("unchanged stays.txt reported as a diff entry: %+v", entries)
	}

	if len(entries) != 3 {
		t.Errorf("entries = %+v; want exactly 3", entries)
	}
}

func TestSnapshotDiffPrunesUnchangedNestedDirectory(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader()

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "2222222222"))

	r.set("1111111111",
		entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"),
		entryJSON("a.txt", snapshot.EntryTypeFile, "4444444444"),
	)
	r.set("2222222222",
		entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"), // unchanged ObjectID
		entryJSON("a.txt", snapshot.EntryTypeFile, "5555555555"),
	)
	// "3333333333" deliberately not configured: SnapshotDiff must not recurse
	// into it since its ObjectID didn't change between m1 and m2.

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	got := diffPaths(t, entries)
	if _, ok := got["a.txt#modified"]; !ok {
		t.Errorf("missing a.txt#modified: %+v", entries)
	}

	for _, e := range entries {
		if e.Path == "docs" {
			t.Errorf("unchanged docs directory reported as a diff entry: %+v", entries)
		}
	}

	if n := r.reads["3333333333"]; n != 0 {
		t.Errorf("unchanged nested directory was recursed into (%d ReadDir calls)", n)
	}
}

func TestSnapshotDiffAddedDirectoryNotRecursed(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader()

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "2222222222"))

	r.set("1111111111")
	r.set("2222222222", entryJSON("newdir", snapshot.EntryTypeDirectory, "6666666666"))
	// "6666666666" deliberately not configured: a wholly new subtree is
	// reported as one "added" entry at its own path, never recursed into.

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	if len(entries) != 1 || entries[0].Path != "newdir" || entries[0].Kind != "added" || entries[0].Type != "d" {
		t.Errorf("entries = %+v; want exactly one newdir#added(d)", entries)
	}

	if n := r.reads["6666666666"]; n != 0 {
		t.Errorf("newly added subtree was recursed into (%d ReadDir calls)", n)
	}
}

func TestSnapshotDiffNestedModificationReportsSubPath(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader()

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "2222222222"))

	r.set("1111111111", entryJSON("docs", snapshot.EntryTypeDirectory, "3333333333"))
	r.set("2222222222", entryJSON("docs", snapshot.EntryTypeDirectory, "4444444444"))
	r.set("3333333333", entryJSON("note.txt", snapshot.EntryTypeFile, "5555555555"))
	r.set("4444444444", entryJSON("note.txt", snapshot.EntryTypeFile, "6666666666"))

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	if len(entries) != 1 || entries[0].Path != "docs/note.txt" || entries[0].Kind != "modified" {
		t.Errorf("entries = %+v; want exactly one docs/note.txt#modified", entries)
	}
}

func TestSnapshotDiffKindChangeIsRemoveAndAdd(t *testing.T) {
	ctx := context.Background()
	r := newFakeManifestReader()

	r.setRoot("m1", entryJSON("", snapshot.EntryTypeDirectory, "1111111111"))
	r.setRoot("m2", entryJSON("", snapshot.EntryTypeDirectory, "2222222222"))

	r.set("1111111111", entryJSON("thing", snapshot.EntryTypeFile, "aaaaaaaaaa"))
	r.set("2222222222", entryJSON("thing", snapshot.EntryTypeDirectory, "bbbbbbbbbb"))
	// "bbbbbbbbbb" deliberately not configured: the new directory is reported,
	// not recursed into.

	entries, err := SnapshotDiff(ctx, r, "m1", "m2")
	if err != nil {
		t.Fatalf("SnapshotDiff: %v", err)
	}

	got := diffPaths(t, entries)

	removed, ok := got["thing#removed"]
	if !ok || removed.Type != "f" {
		t.Errorf("missing/wrong thing#removed(f): %+v", entries)
	}

	added, ok := got["thing#added"]
	if !ok || added.Type != "d" {
		t.Errorf("missing/wrong thing#added(d): %+v", entries)
	}
}
