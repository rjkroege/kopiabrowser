package gokopiafp

// This exercises the store + overlay layer only. All KopiaBrowser domains share
// one kopia repository, so a clean subtree carried by its DirEntry (ObjectID)
// into another domain's store is uploaded *by reference*: the snapshot's
// HasDirEntryOrNil short-circuit reuses the object without opening or hashing any
// file content.
//
// NOTE: this is NOT the FileProvider cross-domain move path, and must not be read
// as "a cross-domain move needs no materialization." A real Finder move between
// domains is mediated by the system as a by-value copy — it materializes the
// source via fetchContents and hands the destination the bytes — so it DOES
// materialize (empirically ~GBs of fetch events). This test proves only the
// narrower, true property: given a DirEntry already in hand, the snapshot layer
// reuses it rather than re-hashing.

import (
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func TestSnapshotReusesGraftedSubtreeByObjectID(t *testing.T) {
	ctx, r := openTestRepo(t) // one repository, shared by both domains

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	// Domain A has enumerated "docs/" but never materialized it: the record is
	// clean and carries only the base DirEntry (ObjectID), no local content.
	domainA := newHydratedStore(t, latest)

	docsInA, err := domainA.Register(store.RootID, lookup(t, ctx, r, latest.RootEntry, "docs"))
	if err != nil {
		t.Fatalf("register docs in A: %v", err)
	}

	recA, _ := domainA.Get(docsInA)
	if recA.Dirty || recA.ContentFile != "" || recA.Base == nil {
		t.Fatalf("precondition: docs must be unmaterialized in A (clean, no content): %+v", recA)
	}

	// The move removes it from A — a metadata-only tombstone that never reads
	// content ...
	if err := domainA.Delete(docsInA, false); err != nil {
		t.Fatalf("remove docs from A: %v", err)
	}

	// ... and adds it to a different domain B in the same repository, carried by
	// its DirEntry alone. Grafting it at a new location ("imported") makes it an
	// addition B must upload (a base-backed record whose placement differs from
	// its origin — design §5.2 "Moved/renamed").
	domainB := newHydratedStore(t, latest)

	graftID, err := domainB.Register(store.RootID, recA.Base)
	if err != nil {
		t.Fatalf("graft docs into B: %v", err)
	}

	if err := domainB.Rename(graftID, store.RootID, "imported"); err != nil {
		t.Fatalf("place grafted subtree in B: %v", err)
	}

	// Snapshot B onto its own source (a different domain, same repo).
	res, err := r.CreateSnapshot(ctx, domainB, uniqueSource(t), "cross-domain-move", nil)
	if err != nil {
		t.Fatalf("snapshot B: %v", err)
	}

	// The point: no materialization. Nothing was hashed, and no clean file's
	// content was ever opened — the subtree was reused purely by ObjectID.
	if res.Counters.DirtyFileOpens != 0 {
		t.Errorf("DirtyFileOpens = %d; a moved unmaterialized tree must hash nothing", res.Counters.DirtyFileOpens)
	}
	if res.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; no file content should be materialized", res.Counters.CleanFileOpens)
	}
	if res.Counters.CleanReuses == 0 {
		t.Error("CleanReuses = 0; the moved subtree should have been reused by reference")
	}

	// And the moved files really are the same repository objects — referenced,
	// not rebuilt: a file deep inside carries its original ObjectID.
	origDE, err := DecodeDirEntry(lookup(t, ctx, r, latest.RootEntry, "docs/notes/meeting-02.md"))
	if err != nil {
		t.Fatal(err)
	}

	movedDE, err := DecodeDirEntry(lookup(t, ctx, r, res.Manifest.RootEntry, "imported/notes/meeting-02.md"))
	if err != nil {
		t.Fatal(err)
	}

	if movedDE.ObjectID != origDE.ObjectID {
		t.Errorf("moved file ObjectID = %v; want original %v (referenced, not rematerialized)",
			movedDE.ObjectID, origDE.ObjectID)
	}
}
