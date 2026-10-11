package gokopiafp

// Integration test for prompts/091's Task 4: two disjoint subpath-scoped
// domains of the *same* source, each committing independently, must land in
// the source's single shared snapshot lineage — not fragment it — so an
// external reader of the bare source (a different kopia client, or the
// sibling FSKit-based kopiaserver project) always sees one complete,
// coherent tree. Mirrors grafted_subtree_test.go's "one repository, two
// domains" pattern, extended to the splice-at-commit-time mechanism
// (overlay.go's splicedDir, createsnapshot.go's subpath handling).

import (
	"context"
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// hydrateSubpath opens a fresh store scoped to subpath within source's
// current latest snapshot — the test-level equivalent of session.go's
// opRepoOpen hydrate path for a subpath-scoped domain (prompts/091).
func hydrateSubpath(t *testing.T, ctx context.Context, r *Repo, source, subpath string) *store.Store {
	t.Helper()

	latest, err := r.LatestSnapshot(ctx, source)
	if err != nil {
		t.Fatalf("LatestSnapshot(%q): %v", source, err)
	}

	descended, err := r.DescendPath(ctx, latest.RootEntry, subpath)
	if err != nil {
		t.Fatalf("DescendPath(%q): %v", subpath, err)
	}

	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(descended, "", latest.ID, latest.StartTime); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	st.SetMeta("subpath", subpath)

	return st
}

func TestSubpathSlicesShareOneLineage(t *testing.T) {
	ctx, r := openTestRepo(t) // one repository, shared by both slice domains

	fixtureLatest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot(fixture): %v", err)
	}

	// Seed a throwaway whole-source manifest carrying the fixture's real
	// tree (media/docs/code) — every slice domain below mounts *this*
	// source, at a subpath, never testSource directly.
	src := uniqueSource(t)
	seedStore := newHydratedStore(t, fixtureLatest)

	if _, err := r.CreateSnapshot(ctx, seedStore, src, "seed", nil); err != nil {
		t.Fatalf("seeding %q: %v", src, err)
	}

	// code/ is never touched by either slice — the unsliced-remainder case.
	seededLatest, err := r.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot(seeded): %v", err)
	}

	codeBefore := flatten(t, ctx, r, lookup(t, ctx, r, seededLatest.RootEntry, "code"))

	// Domain A: scoped to "media". Domain B: scoped to "docs" — disjoint
	// siblings of the same source, per prompts/091's Task 3 requirement.
	stA := hydrateSubpath(t, ctx, r, src, "media")
	stB := hydrateSubpath(t, ctx, r, src, "docs")

	mediaRoot := lookup(t, ctx, r, seededLatest.RootEntry, "media")
	docsRoot := lookup(t, ctx, r, seededLatest.RootEntry, "docs")

	// A edits a file under its own scope and commits first.
	idA := registerPath(t, ctx, r, stA, mediaRoot, "photo-01.jpg")
	if err := stA.UpdateContent(idA, strings.NewReader("edited by domain A\n"), fixtureLatest.StartTime); err != nil {
		t.Fatalf("A: UpdateContent: %v", err)
	}

	resA, err := r.CreateSnapshot(ctx, stA, src, "domainA-edit", nil)
	if err != nil {
		t.Fatalf("A: CreateSnapshot: %v", err)
	}

	// A's own reported root is its *subpath's* subtree, not the whole
	// spliced source root — matching hydrate's convention.
	if got := flatten(t, ctx, r, resA.Manifest.RootEntry)["photo-01.jpg"]; got == "" {
		t.Fatalf("A's own reported root doesn't contain its own edit: %v",
			flatten(t, ctx, r, resA.Manifest.RootEntry))
	}

	// The shared source lineage must now show A's edit under media/ *and*
	// still show docs/ and code/ completely untouched — this is the actual
	// product requirement: an external reader of src sees one coherent
	// whole tree, not a fragment.
	afterA, err := r.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot after A: %v", err)
	}

	if afterA.ID == seededLatest.ID {
		t.Fatal("source lineage did not advance after A's commit")
	}

	mediaAfterA := flatten(t, ctx, r, lookup(t, ctx, r, afterA.RootEntry, "media"))
	if mediaAfterA["photo-01.jpg"] == "" {
		t.Errorf("shared lineage media/ missing A's edit: %v", mediaAfterA)
	}

	docsAfterA := flatten(t, ctx, r, lookup(t, ctx, r, afterA.RootEntry, "docs"))
	docsBefore := flatten(t, ctx, r, lookup(t, ctx, r, seededLatest.RootEntry, "docs"))

	if changed, added, removed := diffTrees(docsBefore, docsAfterA); len(changed)+len(added)+len(removed) != 0 {
		t.Errorf("docs/ changed by A's commit (should be untouched): changed=%v added=%v removed=%v", changed, added, removed)
	}

	codeAfterA := flatten(t, ctx, r, lookup(t, ctx, r, afterA.RootEntry, "code"))
	if changed, added, removed := diffTrees(codeBefore, codeAfterA); len(changed)+len(added)+len(removed) != 0 {
		t.Errorf("code/ changed by A's commit (should be untouched): changed=%v added=%v removed=%v", changed, added, removed)
	}

	// B never rebased against A's commit — stB is still hydrated from
	// seededLatest, *before* A's edit. B's commit must still succeed, must
	// never read A's now-superseded state, and — because CreateSnapshot
	// always re-fetches the *current* latest lineage root at commit time,
	// not a cached view — must still correctly carry A's newer edit
	// forward rather than regressing media/ back to its pre-A state.
	idB := registerPath(t, ctx, r, stB, docsRoot, "notes/meeting-01.md")
	if err := stB.UpdateContent(idB, strings.NewReader("edited by domain B\n"), fixtureLatest.StartTime); err != nil {
		t.Fatalf("B: UpdateContent: %v", err)
	}

	resB, err := r.CreateSnapshot(ctx, stB, src, "domainB-edit", nil)
	if err != nil {
		t.Fatalf("B: CreateSnapshot: %v", err)
	}

	if got := flatten(t, ctx, r, resB.Manifest.RootEntry)["notes/meeting-01.md"]; got == "" {
		t.Fatalf("B's own reported root doesn't contain its own edit: %v",
			flatten(t, ctx, r, resB.Manifest.RootEntry))
	}

	final, err := r.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot after B: %v", err)
	}

	mediaFinal := flatten(t, ctx, r, lookup(t, ctx, r, final.RootEntry, "media"))
	if mediaFinal["photo-01.jpg"] == "" {
		t.Errorf("final shared lineage lost A's edit after B's commit: %v", mediaFinal)
	}

	docsFinal := flatten(t, ctx, r, lookup(t, ctx, r, final.RootEntry, "docs"))
	if docsFinal["notes/meeting-01.md"] == "" {
		t.Errorf("final shared lineage missing B's edit: %v", docsFinal)
	}

	codeFinal := flatten(t, ctx, r, lookup(t, ctx, r, final.RootEntry, "code"))
	if changed, added, removed := diffTrees(codeBefore, codeFinal); len(changed)+len(added)+len(removed) != 0 {
		t.Errorf("code/ (unsliced remainder) changed across both commits: changed=%v added=%v removed=%v", changed, added, removed)
	}
}
