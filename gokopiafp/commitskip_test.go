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

// TestCommitSkipMarksAndClearsFirstCommitSkipAt is the end-to-end companion
// to store.TestMarkCommitSkippedAndDirtyCountExcludingStuck: it drives the
// real commitSnapshotToStore skip path (not a direct store call) through one
// cycle where a record is skipped, then a follow-up cycle where it commits
// cleanly, and checks Record.FirstCommitSkipAt is wired up correctly at both
// ends — set on the real "not found among siblings" skip
// (prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md),
// cleared once the record actually lands in the tree.
func TestCommitSkipMarksAndClearsFirstCommitSkipAt(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)

	codeID := registerPath(t, ctx, r, st, latest.RootEntry, "code")

	const straggler = "stuck-mid-upload.txt"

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

	if _, err := r.CreateSnapshot(ctx, st, src, "race-create", nil); err != nil {
		t.Fatalf("first CreateSnapshot: %v", err)
	}

	afterOverlayHook = nil

	rec, ok := st.Get(createdID)
	if !ok || !rec.Dirty {
		t.Fatalf("straggler should still be dirty: rec=%+v ok=%v", rec, ok)
	}

	if rec.FirstCommitSkipAt.IsZero() {
		t.Error("FirstCommitSkipAt should be set after a real commit-time skip")
	}

	// A permanently-stuck record (per the threshold) must not be counted by
	// the session-recovery variant, even though it's still genuinely dirty.
	if got := st.DirtyCountExcludingStuck(StuckRecordThreshold, rec.FirstCommitSkipAt.Add(StuckRecordThreshold+time.Minute)); got != 0 {
		t.Errorf("DirtyCountExcludingStuck once past threshold = %d; want 0", got)
	}

	// The follow-up snapshot captures the straggler and lands it in the tree
	// — FirstCommitSkipAt must clear, not just Dirty.
	if _, err := r.CreateSnapshot(ctx, st, src, "followup", nil); err != nil {
		t.Fatalf("second CreateSnapshot: %v", err)
	}

	rec2, ok := st.Get(createdID)
	if !ok {
		t.Fatalf("straggler record vanished after follow-up commit")
	}

	if rec2.Dirty {
		t.Error("straggler should be clean after the follow-up snapshot commits it")
	}

	if !rec2.FirstCommitSkipAt.IsZero() {
		t.Errorf("FirstCommitSkipAt = %v after the straggler committed cleanly; want zero", rec2.FirstCommitSkipAt)
	}
}
