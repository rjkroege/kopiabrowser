package gokopiafp

// Stuck-badge fix: a file created while a snapshot is uploading is legitimately
// absent from that snapshot's (frozen) tree. commitSnapshotToStore must skip it
// (leave it dirty for the next snapshot) rather than aborting the whole commit —
// otherwise one file added as the snapshot starts leaves every pending item
// dirty forever and no badge ever clears.
//
// The straggler is created under a directory that was NOT dirty when the overlay
// was frozen (so it is short-circuited as a clean subtree and deterministically
// omitted from the upload), via afterOverlayHook.

import (
	"strings"
	"testing"
	"time"
)

func TestCommitSkipsItemsCreatedDuringUpload(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)

	// The file we edit before the snapshot — this one must commit clean.
	editID := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")
	if err := st.UpdateContent(editID, strings.NewReader("edited before the snapshot\n"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	// A different, untouched directory to drop the straggler into. It is clean at
	// overlay-build time, so the overlay short-circuits it and the straggler is
	// never uploaded.
	codeID := registerPath(t, ctx, r, st, latest.RootEntry, "code")

	const straggler = "created-mid-upload.txt"

	var createdID string

	afterOverlayHook = func() {
		id, cerr := st.CreateFile(codeID, straggler, strings.NewReader("added while uploading\n"), 0o644, time.Now())
		if cerr != nil {
			t.Errorf("CreateFile during upload: %v", cerr)
			return
		}

		createdID = id
	}
	defer func() { afterOverlayHook = nil }()

	src := uniqueSource(t)

	res, err := r.CreateSnapshot(ctx, st, src, "race-create", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot must not fail when an item is created during upload: %v", err)
	}

	afterOverlayHook = nil

	// The pre-edit file committed clean.
	if rec, _ := st.Get(editID); rec.Dirty {
		t.Error("the edited file was not committed clean")
	}

	// The straggler stayed dirty and is absent from the first snapshot.
	rec, ok := st.Get(createdID)
	if !ok || !rec.Dirty {
		t.Errorf("straggler should still be dirty: rec=%+v ok=%v", rec, ok)
	}

	tree := flatten(t, ctx, r, res.Manifest.RootEntry)
	if _, present := tree["code/"+straggler]; present {
		t.Error("straggler should NOT be in the first snapshot")
	}

	if st.DirtyCount() != 1 {
		t.Errorf("DirtyCount = %d after commit; want 1 (only the straggler)", st.DirtyCount())
	}

	// The next snapshot captures the straggler and goes fully clean.
	res2, err := r.CreateSnapshot(ctx, st, src, "followup", nil)
	if err != nil {
		t.Fatalf("second CreateSnapshot: %v", err)
	}

	entry := lookup(t, ctx, r, res2.Manifest.RootEntry, "code/"+straggler)
	buf := make([]byte, 64)
	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != "added while uploading\n" {
		t.Errorf("straggler content in follow-up snapshot = %q, %v; want the added content", buf[:n], err)
	}

	if st.DirtyCount() != 0 {
		t.Errorf("DirtyCount = %d after follow-up; want 0", st.DirtyCount())
	}
}
