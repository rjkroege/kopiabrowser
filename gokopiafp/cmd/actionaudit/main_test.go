package main

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// TestLoadItemsReturnsPromptlyAgainstALiveWriteLock reproduces the actual
// live-run hang this session hit: store.bbolt was open read-write by the
// running extension (an exclusive flock held for the process's whole
// lifetime, store/store.go's own bolt.Open), and loadItems had no Timeout —
// bbolt's flock retry loop (bolt_unix.go) only gives up when Timeout is
// nonzero, so the Open blocked forever instead of erroring. Simulates the
// live writer with a second, concurrently-held read-write *bolt.DB handle on
// the same file.
func TestLoadItemsReturnsPromptlyAgainstALiveWriteLock(t *testing.T) {
	path := filepath.Join(t.TempDir(), "store.bbolt")

	writer, err := bolt.Open(path, 0o600, nil) // read-write, exclusive flock — models the live extension
	if err != nil {
		t.Fatalf("opening writer: %v", err)
	}
	defer writer.Close() //nolint:errcheck

	done := make(chan struct{})

	go func() {
		defer close(done)
		loadItems(path) //nolint:errcheck
	}()

	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("loadItems did not return within 5s against a held write lock — Timeout regression")
	}
}

// fakeReader is a minimal gokopiafp.ManifestRootReader for exercising
// auditBatch/auditRebase directly, same spirit as
// gokopiafp/rebase_fake_test.go's fakeDirReader and cmd/childaudit's fakes,
// but local since those test-only helpers aren't exported across packages.
type fakeReader struct {
	roots    map[string][]byte
	children map[string][][]byte
}

func newFakeReader() *fakeReader {
	return &fakeReader{roots: map[string][]byte{}, children: map[string][][]byte{}}
}

func (f *fakeReader) ManifestRoot(_ context.Context, manifestID string) ([]byte, error) {
	root, ok := f.roots[manifestID]
	if !ok {
		return nil, fmt.Errorf("fakeReader: unknown manifest %q", manifestID)
	}

	return root, nil
}

func (f *fakeReader) ReadDir(_ context.Context, dirEntryJSON []byte) ([][]byte, error) {
	de, err := gokopiafp.DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return nil, err
	}

	return f.children[de.ObjectID.String()], nil
}

// LoadManifestInfo satisfies gokopiafp.DirReader (the lineage descent check
// rebase.go now depends on); actionaudit's own logic never exercises it.
func (f *fakeReader) LoadManifestInfo(_ context.Context, manifestID string) (gokopiafp.ManifestInfo, error) {
	return gokopiafp.ManifestInfo{}, fmt.Errorf("fakeReader: LoadManifestInfo not modeled")
}

func entryJSON(name string, typ snapshot.EntryType, objID string) []byte {
	return []byte(fmt.Sprintf(`{"name":%q,"type":%q,"obj":%q}`, name, typ, objID))
}

func fakeHistory() (*fakeReader, []gokopiafp.ManifestInfo, map[string]int) {
	r := newFakeReader()
	r.roots["m0"] = entryJSON("", snapshot.EntryTypeDirectory, "1111111110")
	r.roots["m1"] = entryJSON("", snapshot.EntryTypeDirectory, "1111111111")
	r.children["1111111110"] = nil
	r.children["1111111111"] = [][]byte{entryJSON("added.txt", snapshot.EntryTypeFile, "2222222222")}

	history := []gokopiafp.ManifestInfo{
		{ID: "m0", StartTime: time.Now().Add(-time.Hour)},
		{ID: "m1", StartTime: time.Now()},
	}
	pos := map[string]int{"m0": 0, "m1": 1}

	return r, history, pos
}

func TestAuditBatchFullyExplainedProducesNoFindings(t *testing.T) {
	r, history, pos := fakeHistory()

	b := uploadBatch{
		Trigger:  "manual",
		Manifest: "m1",
		Modified: []modifiedEntry{{ID: "i1", Type: "f", ParentID: "", Name: "added.txt", Dirty: true, Tombstone: false}},
		skipped:  map[string]bool{},
	}

	got := auditBatch(context.Background(), r, history, pos, b, nil, "")
	if len(got) != 0 {
		t.Errorf("findings = %+v; want none — the logged create matches the diff exactly", got)
	}
}

func TestAuditBatchFlagsMissingWrite(t *testing.T) {
	// An empty diff (unlike fakeHistory's, which always has added.txt): the
	// logged write simply never landed, isolating the MISSING case from any
	// accompanying UNEXPLAINED finding.
	r := newFakeReader()
	r.roots["m0"] = entryJSON("", snapshot.EntryTypeDirectory, "1111111110")
	r.roots["m1"] = entryJSON("", snapshot.EntryTypeDirectory, "1111111111")
	r.children["1111111110"] = nil
	r.children["1111111111"] = nil

	history := []gokopiafp.ManifestInfo{{ID: "m0"}, {ID: "m1"}}
	pos := map[string]int{"m0": 0, "m1": 1}

	b := uploadBatch{
		Trigger:  "manual",
		Manifest: "m1",
		Modified: []modifiedEntry{{ID: "i2", Type: "f", ParentID: "", Name: "never-landed.txt", Dirty: true, Tombstone: false}},
		skipped:  map[string]bool{},
	}

	got := auditBatch(context.Background(), r, history, pos, b, nil, "")
	if len(got) != 1 || got[0].Severity != sevMissing || got[0].Path != "never-landed.txt" {
		t.Fatalf("findings = %+v; want exactly one MISSING at never-landed.txt", got)
	}
}

func TestAuditBatchFlagsUnexplainedDiffEntry(t *testing.T) {
	r, history, pos := fakeHistory()

	// Nothing logged as going into this upload, but the diff still shows a
	// change — the 046/047 resurrection shape.
	b := uploadBatch{Trigger: "manual", Manifest: "m1", skipped: map[string]bool{}}

	got := auditBatch(context.Background(), r, history, pos, b, nil, "")
	if len(got) != 1 || got[0].Severity != sevUnexpected || got[0].Path != "added.txt" {
		t.Fatalf("findings = %+v; want exactly one UNEXPLAINED at added.txt", got)
	}
}

func TestAuditBatchSkippedRecordNotExpected(t *testing.T) {
	r, history, pos := fakeHistory()

	b := uploadBatch{
		Trigger:  "manual",
		Manifest: "m1",
		Modified: []modifiedEntry{{ID: "i3", Type: "f", ParentID: "", Name: "skipped.txt", Dirty: true, Tombstone: false}},
		skipped:  map[string]bool{"i3": true},
	}

	// skipped.txt isn't expected (commit-skip'd), and isn't in the diff
	// either, so only the real diff entry (added.txt) is unexplained.
	got := auditBatch(context.Background(), r, history, pos, b, nil, "")
	if len(got) != 1 || got[0].Severity != sevUnexpected || got[0].Path != "added.txt" {
		t.Fatalf("findings = %+v; want exactly one UNEXPLAINED at added.txt (skipped.txt must not be MISSING)", got)
	}
}

func TestAuditBatchIncompleteBatchIsInfoOnly(t *testing.T) {
	r, history, pos := fakeHistory()

	b := uploadBatch{Trigger: "manual", Modified: []modifiedEntry{{ID: "i1", Name: "x"}}, skipped: map[string]bool{}}

	got := auditBatch(context.Background(), r, history, pos, b, nil, "")
	if len(got) != 1 || got[0].Severity != sevInfo {
		t.Fatalf("findings = %+v; want exactly one INFO (no manifest, upload never confirmed)", got)
	}
}

func TestAuditRebaseCountMatch(t *testing.T) {
	r, history, pos := fakeHistory()

	rb := rebaseSample{PrevManifest: "m0", Manifest: "m1", Added: 1}

	got := auditRebase(context.Background(), r, history, pos, rb, "")
	if len(got) != 0 {
		t.Errorf("findings = %+v; want none — logged added=1 matches the single diff entry", got)
	}
}

func TestAuditRebaseCountMismatch(t *testing.T) {
	r, history, pos := fakeHistory()

	rb := rebaseSample{PrevManifest: "m0", Manifest: "m1", Added: 3}

	got := auditRebase(context.Background(), r, history, pos, rb, "")
	if len(got) != 1 || got[0].Severity != sevMismatch {
		t.Fatalf("findings = %+v; want exactly one MISMATCH (logged added=3, diff has 1 entry)", got)
	}
}

func TestResolvePathWithStoreWalksParentChain(t *testing.T) {
	items := map[string]store.Record{
		"docsID": {ID: "docsID", ParentID: store.RootID, Name: "docs"},
	}

	got := resolvePath(items, "docsID", "note.txt")
	if got != "docs/note.txt" {
		t.Errorf("resolvePath = %q; want docs/note.txt", got)
	}
}

func TestResolvePathWithoutStoreFallsBackToRawIDs(t *testing.T) {
	got := resolvePath(nil, "parent123", "note.txt")
	if got != "parent123/note.txt" {
		t.Errorf("resolvePath = %q; want parent123/note.txt", got)
	}

	if got := resolvePath(nil, "", "note.txt"); got != "note.txt" {
		t.Errorf("resolvePath with empty parent = %q; want note.txt", got)
	}
}
