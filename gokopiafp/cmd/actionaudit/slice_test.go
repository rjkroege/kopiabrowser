package main

import (
	"context"
	"testing"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// slicedHistory: a source with two slices, media/ and docs/. m0 has both
// empty. m1 adds media/c050-new.bin and docs/other.txt. m2 (from m1) adds
// only docs/second.txt, so its diff has nothing under media/ (prompts/131).
func slicedHistory() (*fakeReader, []gokopiafp.ManifestInfo, map[string]int) {
	r := newFakeReader()
	dir := snapshot.EntryTypeDirectory
	file := snapshot.EntryTypeFile

	r.roots["m0"] = entryJSON("", dir, "a000000000")
	r.children["a000000000"] = [][]byte{entryJSON("docs", dir, "d000000000"), entryJSON("media", dir, "e000000000")}
	r.children["d000000000"] = nil
	r.children["e000000000"] = nil

	r.roots["m1"] = entryJSON("", dir, "a000000001")
	r.children["a000000001"] = [][]byte{entryJSON("docs", dir, "d000000001"), entryJSON("media", dir, "e000000001")}
	r.children["d000000001"] = [][]byte{entryJSON("other.txt", file, "f000000001")}
	r.children["e000000001"] = [][]byte{entryJSON("c050-new.bin", file, "f000000002")}

	r.roots["m2"] = entryJSON("", dir, "a000000002")
	r.children["a000000002"] = [][]byte{entryJSON("docs", dir, "d000000002"), entryJSON("media", dir, "e000000001")}
	r.children["d000000002"] = [][]byte{entryJSON("other.txt", file, "f000000001"), entryJSON("second.txt", file, "f000000003")}

	history := []gokopiafp.ManifestInfo{{ID: "m0"}, {ID: "m1"}, {ID: "m2"}}

	return r, history, map[string]int{"m0": 0, "m1": 1, "m2": 2}
}

func mediaBatch(manifest, name string) uploadBatch {
	return uploadBatch{
		Trigger: "debounce", Manifest: manifest, skipped: map[string]bool{},
		Modified: []modifiedEntry{{ID: "i1", Type: "f", Name: name, Dirty: true}},
	}
}

func countBy(fs []finding) map[severity]int {
	c := map[severity]int{}
	for _, f := range fs {
		c[f.Severity]++
	}

	return c
}

// Without -subpath a slice's commit shows the 131 pair; with it, nothing but
// an INFO for the other slice's entry.
func TestAuditBatchSliceRelativePaths(t *testing.T) {
	r, history, pos := slicedHistory()
	b := mediaBatch("m1", "c050-new.bin")

	if c := countBy(auditBatch(context.Background(), r, history, pos, b, nil, "")); c[sevMissing] != 1 || c[sevUnexpected] != 2 {
		t.Errorf("without subpath: %v, want 1 MISSING and 2 UNEXPLAINED (the 131 shape)", c)
	}

	got := auditBatch(context.Background(), r, history, pos, b, nil, "/media/")
	c := countBy(got)
	if c[sevMissing]+c[sevUnexpected]+c[sevMismatch] != 0 || c[sevInfo] != 1 {
		t.Fatalf("with subpath: %+v, want only one INFO (docs/other.txt outside the slice)", got)
	}
}

// A file logged in the slice but absent from the diff is still MISSING, and
// an unlogged change inside the slice is still UNEXPLAINED.
func TestAuditBatchSliceStillFindsRealProblems(t *testing.T) {
	r, history, pos := slicedHistory()

	got := auditBatch(context.Background(), r, history, pos, mediaBatch("m1", "never-landed.bin"), nil, "media")
	c := countBy(got)
	if c[sevMissing] != 1 || c[sevUnexpected] != 1 {
		t.Fatalf("findings %+v, want 1 MISSING (media/never-landed.bin) and 1 UNEXPLAINED (media/c050-new.bin)", got)
	}
	for _, f := range got {
		if f.Severity == sevMissing && f.Path != "media/never-landed.bin" {
			t.Errorf("MISSING path %q, want media/never-landed.bin", f.Path)
		}
	}
}

// A batch from another slice in a shared log: its diff has nothing under the
// subpath, so it is one INFO, not MISSING.
func TestAuditBatchOtherSliceIsInfo(t *testing.T) {
	r, history, pos := slicedHistory()

	got := auditBatch(context.Background(), r, history, pos, mediaBatch("m2", "second.txt"), nil, "media")
	if len(got) != 1 || got[0].Severity != sevInfo {
		t.Fatalf("findings %+v, want one INFO", got)
	}
}

// A slice's rebase counts its own subtree: 1 logged against a whole-source
// diff of 2 is the 131 MISMATCH; against the slice it matches.
func TestAuditRebaseSliceCountsOwnSubtree(t *testing.T) {
	r, history, pos := slicedHistory()
	rb := rebaseSample{PrevManifest: "m0", Manifest: "m1", Added: 1}

	if c := countBy(auditRebase(context.Background(), r, history, pos, rb, "")); c[sevMismatch] != 1 {
		t.Errorf("without subpath: %v, want 1 MISMATCH", c)
	}
	if got := auditRebase(context.Background(), r, history, pos, rb, "media"); len(got) != 0 {
		t.Errorf("with subpath: %+v, want none", got)
	}

	// Another slice's rebase (m1 -> m2 changed only docs/): INFO.
	other := rebaseSample{PrevManifest: "m1", Manifest: "m2", Added: 1}
	if got := auditRebase(context.Background(), r, history, pos, other, "media"); len(got) != 1 || got[0].Severity != sevInfo {
		t.Errorf("other slice's rebase: %+v, want one INFO", got)
	}
	// A real slice mismatch is still reported.
	wrong := rebaseSample{PrevManifest: "m0", Manifest: "m1", Added: 3}
	if c := countBy(auditRebase(context.Background(), r, history, pos, wrong, "media")); c[sevMismatch] != 1 {
		t.Errorf("wrong count in slice: %v, want 1 MISMATCH", c)
	}
}
