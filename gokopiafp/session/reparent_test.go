package session

// The honest counterpart to TestSnapshotReusesGraftedSubtreeByObjectID: a move
// WITHIN a single domain (a reparent) genuinely needs no materialization, and it
// travels the real op path Finder uses — item.modify with a newParentID — not a
// hand-built store graft. Moving a clean, never-materialized directory subtree
// under a new parent reads and hashes no file content: kfp_read (fetchContents)
// is never called, the snapshot reuses the subtree by ObjectID, and the moved
// files keep their original object identities.
//
// (Moving ACROSS domains is a different path entirely: the system transfers by
// value via fetchContents and DOES materialize — see the grafted-subtree test's
// note. This test is the one place the no-materialization property is real.)

import (
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

// fileVersion walks name-path from startDir via the enumerate op (directory
// metadata only — never content) and returns the leaf item's Version (ObjectID).
func fileVersion(t *testing.T, m *Manager, handle uint64, startDir string, path ...string) string {
	t.Helper()

	cur := startDir
	for i, name := range path {
		kids := enumerate(t, m, handle, cur)

		it, ok := kids[name]
		if !ok {
			t.Fatalf("path element %q not found under %q", name, cur)
		}

		if i == len(path)-1 {
			return it.Version
		}

		cur = it.ID
	}

	return ""
}

func TestIntraDomainReparentNeedsNoMaterialization(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	// Snapshot explicitly (below) to read the reuse counters; keep the debounce
	// from firing on its own.
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	statsLog := captureStatsLog(t)

	root := enumerate(t, m, handle, "root")

	docsID := root["docs"].ID
	codeID := root["code"].ID
	if docsID == "" || codeID == "" {
		t.Fatalf("fixture missing docs/code dirs: %+v", root)
	}

	// The original identity of a file deep inside the subtree, resolved from
	// directory metadata only — its content is never materialized.
	origVer := fileVersion(t, m, handle, docsID, "notes", "meeting-02.md")
	if origVer == "" {
		t.Fatal("could not resolve docs/notes/meeting-02.md")
	}

	// The move Finder performs for an in-domain reparent: item.modify with a
	// newParentID. No content crosses the FFI.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": docsID, "newParentID": codeID},
	})

	// The reparented directory is a placement change, not a materialization.
	if rec, _ := s.st.Get(docsID); rec.Dirty || rec.ContentFile != "" {
		t.Fatalf("reparented dir became dirty/materialized: %+v", rec)
	}

	res, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// No materialization: kfp_read (fetchContents) was never invoked ...
	if agg := statstest.Aggregates(statsLog.Snapshot())["fetch"]; agg.Count != 0 {
		t.Errorf("fetch events = %d; an in-domain reparent must materialize nothing", agg.Count)
	}
	// ... and the snapshot opened/hashed no file content, reusing by reference.
	if res.Counters.DirtyFileOpens != 0 {
		t.Errorf("DirtyFileOpens = %d; want 0 (nothing hashed)", res.Counters.DirtyFileOpens)
	}
	if res.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; want 0 (nothing materialized)", res.Counters.CleanFileOpens)
	}
	if res.Counters.CleanReuses == 0 {
		t.Error("CleanReuses = 0; the subtree should have been reused by reference")
	}

	// The moved file kept its original ObjectID — referenced, not rebuilt.
	movedVer := fileVersion(t, m, handle, codeID, "docs", "notes", "meeting-02.md")
	if movedVer != origVer {
		t.Errorf("moved file version = %q; want original %q", movedVer, origVer)
	}
}
