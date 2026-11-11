package gokopiafp

// perf-improvement #3: a file mutated locally while its snapshot is uploading
// must not be corrupted or lost. BuildOverlay freezes the dirty content (a hard
// link into a staging dir) so the uploader reads the pre-edit bytes even after
// the concurrent edit unlinks/replaces the delta file, and CommitSnapshot keeps
// the item dirty so the newer content lands in the following snapshot. The edit
// is injected through afterOverlayHook, which fires after the overlay is frozen
// and before the upload — deterministically modelling the race.

import (
	"os"
	"strings"
	"testing"
	"time"
)

func TestSnapshotFreezesContentAgainstConcurrentEdit(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")

	const pre = "PRE-edit content\n"
	if err := st.UpdateContent(id, strings.NewReader(pre), time.Now()); err != nil {
		t.Fatalf("UpdateContent(pre): %v", err)
	}

	rec0, _ := st.Get(id)
	capturedGen := rec0.Generation

	const post = "POST-edit content, deliberately longer than the pre-edit bytes\n"

	afterOverlayHook = func() {
		// The overlay is frozen; this edit unlinks the captured delta file and
		// writes a newer generation. The upload must still see the frozen bytes.
		if err := st.UpdateContent(id, strings.NewReader(post), time.Now()); err != nil {
			t.Errorf("concurrent UpdateContent(post): %v", err)
		}
	}
	defer func() { afterOverlayHook = nil }()

	src := uniqueSource(t)

	res, err := r.CreateSnapshot(ctx, st, src, "race", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	afterOverlayHook = nil // the race is modelled; the follow-up snapshot is clean

	// (a) the completed snapshot contains the frozen pre-edit content.
	entry := lookup(t, ctx, r, res.Manifest.RootEntry, "docs/notes/meeting-02.md")

	buf := make([]byte, len(post)+16)
	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != pre {
		t.Errorf("snapshot content = %q, %v; want frozen pre-edit %q", buf[:n], err, pre)
	}

	// (b) the record is still dirty with the newer generation.
	rec, _ := st.Get(id)
	if !rec.Dirty {
		t.Error("record not dirty after the racing edit — the post-edit content would be lost")
	}
	if rec.Generation <= capturedGen {
		t.Errorf("generation = %d, want newer than captured %d", rec.Generation, capturedGen)
	}
	if st.DirtyCount() == 0 {
		t.Error("item left the modified set — post-edit content would not be re-snapshotted")
	}

	// (c) the newer delta generation was not deleted by the snapshot's GC.
	if p := st.ContentPath(&rec); p == "" {
		t.Error("no content path for the dirty record")
	} else if data, rerr := os.ReadFile(p); rerr != nil || string(data) != post {
		t.Errorf("newer delta content = %q, %v; want %q", data, rerr, post)
	}

	// (d) a following snapshot captures the post-edit content.
	res2, err := r.CreateSnapshot(ctx, st, src, "followup", nil)
	if err != nil {
		t.Fatalf("second CreateSnapshot: %v", err)
	}

	entry2 := lookup(t, ctx, r, res2.Manifest.RootEntry, "docs/notes/meeting-02.md")
	buf2 := make([]byte, len(post)+16)
	n2, err := r.ReadFile(ctx, entry2, 0, buf2)
	if err != nil || string(buf2[:n2]) != post {
		t.Errorf("second snapshot content = %q, %v; want post-edit %q", buf2[:n2], err, post)
	}
	if st.DirtyCount() != 0 {
		t.Errorf("store still dirty after capturing the newest content: %d", st.DirtyCount())
	}
}

// prompts/166: an edit landing between BuildOverlay's ModifiedRecords and its
// hard link unlinks the generation the overlay was about to freeze. The
// snapshot must hold the edited file (the newer content), never an error
// entry, and the item is clean afterwards: what was uploaded is what the
// store holds. freezeLinkHook fires at exactly that point.
func TestSnapshotFreezeSurvivesEditBeforeTheLink(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")

	if err := st.UpdateContent(id, strings.NewReader("first\n"), time.Now()); err != nil {
		t.Fatalf("UpdateContent(first): %v", err)
	}

	const post = "edited while the snapshot was freezing\n"

	fired := false
	freezeLinkHook = func(hid string) {
		if hid != id || fired {
			return
		}
		fired = true
		if err := st.UpdateContent(id, strings.NewReader(post), time.Now()); err != nil {
			t.Errorf("racing UpdateContent: %v", err)
		}
	}
	defer func() { freezeLinkHook = nil }()

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "race166", nil)
	freezeLinkHook = nil
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if !fired {
		t.Fatal("freezeLinkHook never fired for the dirty file")
	}

	entry := lookup(t, ctx, r, res.Manifest.RootEntry, "docs/notes/meeting-02.md")

	buf := make([]byte, len(post)+16)
	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != post {
		t.Errorf("snapshot content = %q, %v; want the edited %q", buf[:n], err, post)
	}

	if st.DirtyCount() != 0 {
		t.Errorf("DirtyCount = %d after the snapshot uploaded the newest content, want 0", st.DirtyCount())
	}
}
