package gokopiafp

// These tests run against the P0 test repository (tools/mkrepo.sh) and skip
// with an instruction when it is absent. Fixture layout and snapshot history:
// tools/README.md.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kopia/kopia/snapshot"
)

const (
	testRepoDir    = "/tmp/kopiabrowser-testrepo"
	testConfig     = testRepoDir + "/config"
	testPassword   = "test-password"
	testSource     = "test@kopiabrowser:/tmp/kopiabrowser-testrepo/source"
	testSourceTree = testRepoDir + "/source"
)

func openTestRepo(t *testing.T) (context.Context, *Repo) {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := context.Background()

	r, err := OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository: %v", err)
	}

	t.Cleanup(func() {
		if err := r.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	return ctx, r
}

func decodeAll(t *testing.T, blobs [][]byte) map[string]*snapshot.DirEntry {
	t.Helper()

	m := make(map[string]*snapshot.DirEntry, len(blobs))

	for _, b := range blobs {
		de, err := DecodeDirEntry(b)
		if err != nil {
			t.Fatalf("DecodeDirEntry: %v", err)
		}

		m[de.Name] = de
	}

	return m
}

// lookup walks slash-separated path from root and returns the entry's JSON.
func lookup(t *testing.T, ctx context.Context, r *Repo, rootJSON []byte, path string) []byte {
	t.Helper()

	cur := rootJSON

	for _, elem := range strings.Split(path, "/") {
		children, err := r.ReadDir(ctx, cur)
		if err != nil {
			t.Fatalf("ReadDir during walk to %q: %v", path, err)
		}

		next := []byte(nil)

		for _, c := range children {
			de, err := DecodeDirEntry(c)
			if err != nil {
				t.Fatalf("DecodeDirEntry: %v", err)
			}

			if de.Name == elem {
				next = c
				break
			}
		}

		if next == nil {
			t.Fatalf("walk %q: element %q not found", path, elem)
		}

		cur = next
	}

	return cur
}

func TestListSnapshotManifests(t *testing.T) {
	ctx, r := openTestRepo(t)

	infos, err := r.ListSnapshotManifests(ctx, testSource)
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}

	if got, want := len(infos), 3; got != want {
		t.Fatalf("manifest count = %d, want %d", got, want)
	}

	for i, m := range infos {
		if m.Source != testSource {
			t.Errorf("manifest %d source = %q, want %q", i, m.Source, testSource)
		}

		if len(m.RootEntry) == 0 {
			t.Errorf("manifest %d has empty root entry", i)
		}

		if i > 0 && m.StartTime.Before(infos[i-1].StartTime) {
			t.Errorf("manifests not oldest-first at index %d", i)
		}
	}

	// empty source lists everything — at least the fixture manifests (write-path
	// tests may add manifests under throwaway sources in the shared repo)
	all, err := r.ListSnapshotManifests(ctx, "")
	if err != nil {
		t.Fatalf("ListSnapshotManifests(all): %v", err)
	}

	allIDs := map[string]bool{}
	for _, m := range all {
		allIDs[m.ID] = true
	}

	for _, m := range infos {
		if !allIDs[m.ID] {
			t.Errorf("all-sources listing missing fixture manifest %s", m.ID)
		}
	}
}

func TestLatestSnapshotAndRootListing(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	children, err := r.ReadDir(ctx, latest.RootEntry)
	if err != nil {
		t.Fatalf("ReadDir(root): %v", err)
	}

	byName := decodeAll(t, children)

	for name, wantType := range map[string]snapshot.EntryType{
		"README.txt":     snapshot.EntryTypeFile,
		"empty.txt":      snapshot.EntryTypeFile,
		"link-to-readme": snapshot.EntryTypeSymlink,
		"media":          snapshot.EntryTypeDirectory,
		"docs":           snapshot.EntryTypeDirectory,
		"code":           snapshot.EntryTypeDirectory,
	} {
		de, ok := byName[name]
		if !ok {
			t.Errorf("root missing %q", name)
			continue
		}

		if de.Type != wantType {
			t.Errorf("%q type = %q, want %q", name, de.Type, wantType)
		}
	}

	if de := byName["empty.txt"]; de != nil && de.FileSize != 0 {
		t.Errorf("empty.txt size = %d, want 0", de.FileSize)
	}
}

func TestSnapshotHistoryReflectsEdits(t *testing.T) {
	ctx, r := openTestRepo(t)

	infos, err := r.ListSnapshotManifests(ctx, testSource)
	if err != nil || len(infos) != 3 {
		t.Fatalf("ListSnapshotManifests: %v (n=%d)", err, len(infos))
	}

	// snapshot 1: docs/report.pdf exists; snapshot 3: renamed + archive/ added (edit B)
	first := decodeAll(t, mustReadDir(t, ctx, r, lookup(t, ctx, r, infos[0].RootEntry, "docs")))
	last := decodeAll(t, mustReadDir(t, ctx, r, lookup(t, ctx, r, infos[2].RootEntry, "docs")))

	if _, ok := first["report.pdf"]; !ok {
		t.Error("snapshot 1 docs/ missing report.pdf")
	}

	if _, ok := last["report.pdf"]; ok {
		t.Error("snapshot 3 docs/ still has report.pdf (rename not visible)")
	}

	if _, ok := last["report-final.pdf"]; !ok {
		t.Error("snapshot 3 docs/ missing report-final.pdf")
	}

	if _, ok := last["archive"]; !ok {
		t.Error("snapshot 3 docs/ missing archive/")
	}

	// edit A: photo-30.jpg deleted between snapshots 1 and 2
	m1 := decodeAll(t, mustReadDir(t, ctx, r, lookup(t, ctx, r, infos[0].RootEntry, "media")))
	m2 := decodeAll(t, mustReadDir(t, ctx, r, lookup(t, ctx, r, infos[1].RootEntry, "media")))

	if _, ok := m1["photo-30.jpg"]; !ok {
		t.Error("snapshot 1 media/ missing photo-30.jpg")
	}

	if _, ok := m2["photo-30.jpg"]; ok {
		t.Error("snapshot 2 media/ still has photo-30.jpg (delete not visible)")
	}
}

func mustReadDir(t *testing.T, ctx context.Context, r *Repo, entryJSON []byte) [][]byte {
	t.Helper()

	children, err := r.ReadDir(ctx, entryJSON)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	return children
}

func TestReadFileWhole(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, latest.RootEntry, "docs/notes/meeting-01.md")
	want := "meeting notes 01\nline two of note 01\nappended after snapshot 1\n"

	buf := make([]byte, len(want)+16)

	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}

	if got := string(buf[:n]); got != want {
		t.Errorf("content = %q, want %q", got, want)
	}
}

func TestReadFileRanged(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, latest.RootEntry, "media/bigasset.bin")

	de, err := DecodeDirEntry(entry)
	if err != nil {
		t.Fatalf("DecodeDirEntry: %v", err)
	}

	const wantSize = 64 * 1024 * 1024
	if de.FileSize != wantSize {
		t.Fatalf("bigasset.bin size = %d, want %d", de.FileSize, wantSize)
	}

	// bigasset.bin was not modified after snapshot 1, so the on-disk fixture
	// copy is the reference content.
	ref, err := os.ReadFile(filepath.Join(testSourceTree, "media", "bigasset.bin"))
	if err != nil {
		t.Fatalf("reading fixture reference: %v", err)
	}

	for _, tc := range []struct {
		name   string
		offset int64
		length int
		wantN  int
	}{
		{"head", 0, 64, 64},
		{"interior-unaligned", 1<<20 + 7, 64 * 1024, 64 * 1024},
		{"deep-interior", 48 << 20, 1 << 20, 1 << 20},
		{"crossing-eof", wantSize - 100, 4096, 100},
		{"at-eof", wantSize, 4096, 0},
	} {
		buf := make([]byte, tc.length)

		n, err := r.ReadFile(ctx, entry, tc.offset, buf)
		if err != nil {
			t.Fatalf("%s: ReadFile: %v", tc.name, err)
		}

		if n != tc.wantN {
			t.Errorf("%s: n = %d, want %d", tc.name, n, tc.wantN)
		}

		want := ref[tc.offset:min(tc.offset+int64(tc.wantN), wantSize)]
		if !bytes.Equal(buf[:n], want) {
			t.Errorf("%s: content mismatch at offset %d", tc.name, tc.offset)
		}
	}
}

func TestReadDirRejectsFile(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, latest.RootEntry, "README.txt")

	if _, err := r.ReadDir(ctx, entry); err == nil {
		t.Error("ReadDir on a file succeeded, want error")
	}

	dir := lookup(t, ctx, r, latest.RootEntry, "docs")
	if _, err := r.ReadFile(ctx, dir, 0, make([]byte, 8)); err == nil {
		t.Error("ReadFile on a directory succeeded, want error")
	}
}

// TestReadSymlinkTarget covers prompts/065: Item.swift's
// symlinkTargetPath needs this method to serve any .symbolicLink-typed
// item, or fileproviderd bounces fetch-content with
// NSFeatureUnsupportedError before ever calling into the extension.
func TestReadSymlinkTarget(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, latest.RootEntry, "link-to-readme")

	target, err := r.ReadSymlink(ctx, entry)
	if err != nil {
		t.Fatalf("ReadSymlink: %v", err)
	}

	const want = "README.txt"
	if target != want {
		t.Errorf("target = %q, want %q", target, want)
	}
}

func TestReadSymlinkRejectsFile(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, latest.RootEntry, "README.txt")

	if _, err := r.ReadSymlink(ctx, entry); err == nil {
		t.Error("ReadSymlink on a file succeeded, want error")
	}
}

func TestUniqueIDStableAndNonEmpty(t *testing.T) {
	_, r := openTestRepo(t)

	id1, err := r.UniqueID()
	if err != nil {
		t.Fatalf("UniqueID: %v", err)
	}

	if len(id1) == 0 {
		t.Fatal("UniqueID returned an empty slice")
	}

	id2, err := r.UniqueID()
	if err != nil {
		t.Fatalf("UniqueID (second call): %v", err)
	}

	if !bytes.Equal(id1, id2) {
		t.Errorf("UniqueID not stable within one open handle: %x != %x", id1, id2)
	}
}

func TestUniqueIDStableAcrossReopen(t *testing.T) {
	ctx := context.Background()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	r1, err := OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository (1): %v", err)
	}

	id1, err := r1.UniqueID()
	if err != nil {
		t.Fatalf("UniqueID (1): %v", err)
	}

	if err := r1.Close(ctx); err != nil {
		t.Fatalf("Close (1): %v", err)
	}

	r2, err := OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository (2): %v", err)
	}
	defer r2.Close(ctx) //nolint:errcheck

	id2, err := r2.UniqueID()
	if err != nil {
		t.Fatalf("UniqueID (2): %v", err)
	}

	if !bytes.Equal(id1, id2) {
		t.Errorf("UniqueID changed across reopen of the same repository: %x != %x", id1, id2)
	}
}
