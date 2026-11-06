package gokopiafp

// prompts/124 action A1: two r/w subdomains of one kTLD, each with its own
// Repo handle pair and store, committing at overlapping times in one
// process (the KopiaWriter process hosts every r/w subdomain on a Mac).
// The test tries to force the bad interleaving with afterLatestHook:
//
//  1. B starts its commit, reads X, and parks in the hook.
//  2. A starts its commit.
//  3. B is released, then both finish.
//
// Before the fix A completed during step 2 (X+A), B then saved X+B on its
// stale X, and both checks below failed (2026-11-06). With the per-kTLD
// commit lock (createsnapshot.go lockSourceCommit), A can't start its read
// until B has saved, so A splices onto X+B.
//
// Correct behavior: the kTLD's latest has both edits, and A's store, after
// rebasing onto the latest, still has A's edit.

import (
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSubpathConcurrentCommitsKeepBothEdits(t *testing.T) {
	ctx, rA := openTestRepo(t) // subdomain A's process
	_, rB := openTestRepo(t)   // subdomain B's process: separate handles and index cache

	fixtureLatest, err := rA.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot(fixture): %v", err)
	}

	// A throwaway kTLD seeded with the fixture tree (code/docs/media/meta).
	src := uniqueSource(t)

	if _, err := rA.CreateSnapshot(ctx, newHydratedStore(t, fixtureLatest), src, "seed", nil); err != nil {
		t.Fatalf("seeding %q: %v", src, err)
	}

	seeded, err := rA.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot(seeded): %v", err)
	}

	// B's handles opened before the seed; let them see it, as a real Provider
	// would after its poll.
	if err := rB.Refresh(ctx); err != nil {
		t.Fatalf("rB.Refresh: %v", err)
	}

	stA := hydrateSubpath(t, ctx, rA, src, "docs")
	stB := hydrateSubpath(t, ctx, rB, src, "code")

	const (
		pathA = "notes/meeting-01.md"
		pathB = "src/file01.go"
	)

	idA := registerPath(t, ctx, rA, stA, lookup(t, ctx, rA, seeded.RootEntry, "docs"), pathA)
	if err := stA.UpdateContent(idA, strings.NewReader("edited by subdomain A\n"), fixtureLatest.StartTime); err != nil {
		t.Fatalf("A: UpdateContent: %v", err)
	}

	idB := registerPath(t, ctx, rB, stB, lookup(t, ctx, rB, seeded.RootEntry, "code"), pathB)
	if err := stB.UpdateContent(idB, strings.NewReader("edited by subdomain B\n"), fixtureLatest.StartTime); err != nil {
		t.Fatalf("B: UpdateContent: %v", err)
	}

	parked := make(chan struct{})
	release := make(chan struct{})

	afterLatestHook = func(subpath string) {
		if subpath == "code" {
			close(parked)
			<-release
		}
	}

	defer func() { afterLatestHook = nil }()

	var (
		wg   sync.WaitGroup
		errB error
	)

	wg.Add(1)

	go func() {
		defer wg.Done()

		_, errB = rB.CreateSnapshot(ctx, stB, src, "subdomainB-edit", nil)
	}()

	select {
	case <-parked:
	case <-time.After(2 * time.Minute):
		t.Fatal("B never reached afterLatestHook")
	}

	var resA SnapshotResult

	doneA := make(chan struct{})

	go func() {
		defer close(doneA)

		resA, err = rA.CreateSnapshot(ctx, stA, src, "subdomainA-edit", nil)
	}()

	// A must not get through while B is between its read of the latest and
	// its save: that's the lost update.
	select {
	case <-doneA:
		t.Errorf("A's commit completed while B was parked between reading the latest and saving")
	case <-time.After(2 * time.Second):
	}

	close(release)
	wg.Wait()
	<-doneA

	if err != nil {
		t.Fatalf("A: CreateSnapshot: %v", err)
	}

	if errB != nil {
		t.Fatalf("B: CreateSnapshot: %v", errB)
	}

	afterLatestHook = nil

	// (a) The kTLD's latest snapshot holds both edits.
	if err := rA.Refresh(ctx); err != nil {
		t.Fatalf("rA.Refresh: %v", err)
	}

	latest, err := rA.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot(final): %v", err)
	}

	seededDocs := flatten(t, ctx, rA, lookup(t, ctx, rA, seeded.RootEntry, "docs"))
	docsLatest := flatten(t, ctx, rA, lookup(t, ctx, rA, latest.RootEntry, "docs"))
	codeLatest := flatten(t, ctx, rA, lookup(t, ctx, rA, latest.RootEntry, "code"))
	docsA := flatten(t, ctx, rA, resA.Manifest.RootEntry)

	t.Logf("latest=%s (A saved %s); docs/%s seeded=%q A=%q latest=%q",
		latest.ID, resA.Manifest.ID, pathA, seededDocs[pathA], docsA[pathA], docsLatest[pathA])

	if docsA[pathA] == seededDocs[pathA] {
		t.Fatalf("A's own snapshot doesn't carry A's edit (test setup broken)")
	}

	if docsLatest[pathA] != docsA[pathA] {
		t.Errorf("(a) latest snapshot lost A's edit: docs/%s is %q, A committed %q",
			pathA, docsLatest[pathA], docsA[pathA])
	}

	seededCode := flatten(t, ctx, rA, lookup(t, ctx, rA, seeded.RootEntry, "code"))
	if codeLatest[pathB] == seededCode[pathB] {
		t.Errorf("(a) latest snapshot lacks B's edit: code/%s unchanged", pathB)
	}

	// (b) A rebases onto the latest, as its next poll would
	// (session.rebaseToLatest): A's store must still have A's edit.
	newRoot, err := DescendVia(ctx, rA, latest.RootEntry, "docs")
	if err != nil {
		t.Fatalf("DescendVia(docs): %v", err)
	}

	if _, err := Rebase(ctx, rA, stA, newRoot, latest.ID, latest.StartTime); err != nil {
		t.Fatalf("A: Rebase: %v", err)
	}

	rec, ok := stA.Get(idA)
	if !ok {
		t.Fatalf("(b) A's edited item %q vanished from A's store after rebase", idA)
	}

	de, err := DecodeDirEntry(rec.Base)
	if err != nil {
		t.Fatalf("decoding A's record: %v", err)
	}

	if got := de.ObjectID.String(); !strings.Contains(docsA[pathA], got) {
		t.Errorf("(b) A's store reverted A's own edit after rebase: docs/%s object %s, A committed %q",
			pathA, got, docsA[pathA])
	}
}
