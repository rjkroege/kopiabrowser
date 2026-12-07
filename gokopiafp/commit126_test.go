package gokopiafp

// prompts/126: a commit made against a stale base must keep another
// client's snapshot in the source's latest tree, not only in history.
// Two Repo handles on the P0 fixture act as two clients of one throwaway
// source: client 1 commits, then client 2, still based on the older
// snapshot, commits its own edits.

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// twoClients seeds a throwaway source from the fixture and returns both
// clients' handles, the source, and the seeded manifest.
func twoClients(t *testing.T) (context.Context, *Repo, *Repo, string, ManifestInfo) {
	t.Helper()

	ctx, r1 := openTestRepo(t)
	_, r2 := openTestRepo(t)

	fixture, err := r1.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot(fixture): %v", err)
	}

	src := uniqueSource(t)

	if _, err := r1.CreateSnapshot(ctx, newHydratedStore(t, fixture), src, "seed", nil); err != nil {
		t.Fatalf("seeding %q: %v", src, err)
	}

	seeded, err := r1.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot(seeded): %v", err)
	}

	if err := r2.Refresh(ctx); err != nil {
		t.Fatalf("r2.Refresh: %v", err)
	}

	return ctx, r1, r2, src, seeded
}

func objOf(t *testing.T, tree map[string]string, p string) string {
	t.Helper()

	v, ok := tree[p]
	if !ok {
		t.Fatalf("%q not in tree", p)
	}

	return v
}

func childNames(tree map[string]string, dir string) []string {
	var out []string

	for p := range tree {
		if strings.HasPrefix(p, dir+"/") && !strings.Contains(p[len(dir)+1:], "/") {
			out = append(out, p[len(dir)+1:])
		}
	}

	return out
}

// The Context scenario and the 2026-12-06 all-music shape together: client
// 1 adds a file and deletes a folder; client 2 edits a file's content and
// only the metadata (mtime) of the folder client 1 deleted.
func TestCommitKeepsOtherClientsSnapshot(t *testing.T) {
	ctx, r1, r2, src, seeded := twoClients(t)

	st1 := newHydratedStore(t, seeded)
	st2 := newHydratedStore(t, seeded)

	// Client 2's edits, based on seeded.
	noteID := registerPath(t, ctx, r2, st2, seeded.RootEntry, "docs/notes/meeting-01.md")
	if err := st2.UpdateContent(noteID, strings.NewReader("client 2 edit\n"), time.Now()); err != nil {
		t.Fatalf("client 2 UpdateContent: %v", err)
	}

	buildID2 := registerPath(t, ctx, r2, st2, seeded.RootEntry, "code/build")
	if _, err := st2.SetModTime(buildID2, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("client 2 SetModTime: %v", err)
	}

	// Client 1 commits first: a new file, and code/build deleted.
	if _, err := st1.CreateFile(store.RootID, "from-client-1.txt", strings.NewReader("client 1\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("client 1 CreateFile: %v", err)
	}

	buildID1 := registerPath(t, ctx, r1, st1, seeded.RootEntry, "code/build")
	if err := st1.Delete(buildID1, true); err != nil {
		t.Fatalf("client 1 Delete: %v", err)
	}

	if _, err := r1.CreateSnapshot(ctx, st1, src, "client1", nil); err != nil {
		t.Fatalf("client 1 commit: %v", err)
	}

	res, err := r2.CreateSnapshot(ctx, st2, src, "client2", nil)
	if err != nil {
		t.Fatalf("client 2 commit: %v", err)
	}

	latest, err := r2.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	if latest.ID != res.Manifest.ID {
		t.Fatalf("latest is %s, want client 2's commit %s", latest.ID, res.Manifest.ID)
	}

	tree := flatten(t, ctx, r2, latest.RootEntry)
	seededTree := flatten(t, ctx, r2, seeded.RootEntry)

	if _, ok := tree["from-client-1.txt"]; !ok {
		t.Error("client 1's new file is missing from the latest")
	}

	if _, ok := tree["code/build"]; ok {
		t.Error("code/build, deleted by client 1, is back in the latest (a metadata-only edit must not keep it)")
	}

	if objOf(t, tree, "docs/notes/meeting-01.md") == objOf(t, seededTree, "docs/notes/meeting-01.md") {
		t.Error("client 2's content edit is missing from the latest")
	}

	if _, ok := tree["code/src/file01.go"]; !ok {
		t.Error("code/src, untouched by both, is missing")
	}

	if st2.DirtyCount() != 0 {
		t.Errorf("client 2 store has %d modified records after its commit", st2.DirtyCount())
	}
}

// The all-music incident: the only local change is metadata, and the latest
// has moved. Nothing is saved; the base moves to the latest.
func TestCommitMetadataOnlyAfterLatestMovedSavesNothing(t *testing.T) {
	ctx, r1, r2, src, seeded := twoClients(t)

	st1 := newHydratedStore(t, seeded)
	st2 := newHydratedStore(t, seeded)

	buildID2 := registerPath(t, ctx, r2, st2, seeded.RootEntry, "code/build")
	if _, err := st2.SetModTime(buildID2, time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatalf("SetModTime: %v", err)
	}

	buildID1 := registerPath(t, ctx, r1, st1, seeded.RootEntry, "code/build")
	if err := st1.Delete(buildID1, true); err != nil {
		t.Fatalf("client 1 Delete: %v", err)
	}

	c1, err := r1.CreateSnapshot(ctx, st1, src, "client1", nil)
	if err != nil {
		t.Fatalf("client 1 commit: %v", err)
	}

	res, err := r2.CreateSnapshot(ctx, st2, src, "client2", nil)
	if err != nil {
		t.Fatalf("client 2 commit: %v", err)
	}

	if res.Committed {
		t.Error("client 2 saved a snapshot though its only change was metadata on a folder client 1 deleted")
	}

	infos, err := r2.ListSnapshotManifests(ctx, src)
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}

	if got := infos[len(infos)-1].ID; got != c1.Manifest.ID {
		t.Errorf("latest is %s, want client 1's %s", got, c1.Manifest.ID)
	}

	if got := st2.GetMeta("baseManifest"); got != c1.Manifest.ID {
		t.Errorf("client 2 base is %s, want client 1's %s", got, c1.Manifest.ID)
	}

	if st2.DirtyCount() != 0 {
		t.Errorf("client 2 still has %d modified records", st2.DirtyCount())
	}

	if _, ok := st2.Get(buildID2); ok {
		t.Error("code/build is still registered in client 2's store")
	}
}

// Decision 2: client 1 deleted docs/notes; client 2 edited one file in it.
// Only that file, and its folders, come back.
func TestCommitBringsBackOnlyOurEditsUnderTheirDelete(t *testing.T) {
	ctx, r1, r2, src, seeded := twoClients(t)

	st1 := newHydratedStore(t, seeded)
	st2 := newHydratedStore(t, seeded)

	noteID := registerPath(t, ctx, r2, st2, seeded.RootEntry, "docs/notes/meeting-01.md")
	if err := st2.UpdateContent(noteID, strings.NewReader("client 2 edit\n"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	// Another registered, clean sibling in client 2's store.
	registerPath(t, ctx, r2, st2, seeded.RootEntry, "docs/notes/meeting-02.md")

	notesID1 := registerPath(t, ctx, r1, st1, seeded.RootEntry, "docs/notes")
	if err := st1.Delete(notesID1, true); err != nil {
		t.Fatalf("client 1 Delete: %v", err)
	}

	if _, err := r1.CreateSnapshot(ctx, st1, src, "client1", nil); err != nil {
		t.Fatalf("client 1 commit: %v", err)
	}

	if _, err := r2.CreateSnapshot(ctx, st2, src, "client2", nil); err != nil {
		t.Fatalf("client 2 commit: %v", err)
	}

	latest, err := r2.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	tree := flatten(t, ctx, r2, latest.RootEntry)

	if got := childNames(tree, "docs/notes"); len(got) != 1 || got[0] != "meeting-01.md" {
		t.Errorf("docs/notes holds %v, want only client 2's edited meeting-01.md", got)
	}

	if _, ok := tree["docs/report-final.pdf"]; !ok {
		t.Error("docs/report-final.pdf, outside the deleted folder, is missing")
	}
}

// Decision 3: client 2 deleted docs/notes (not yet committed); client 1
// edited one file in it. Only client 1's edited file, and its folders, come
// back.
func TestCommitBringsBackOnlyTheirEditsUnderOurDelete(t *testing.T) {
	ctx, r1, r2, src, seeded := twoClients(t)

	st1 := newHydratedStore(t, seeded)
	st2 := newHydratedStore(t, seeded)

	noteID := registerPath(t, ctx, r1, st1, seeded.RootEntry, "docs/notes/meeting-02.md")
	if err := st1.UpdateContent(noteID, strings.NewReader("client 1 edit\n"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	c1, err := r1.CreateSnapshot(ctx, st1, src, "client1", nil)
	if err != nil {
		t.Fatalf("client 1 commit: %v", err)
	}

	notesID2 := registerPath(t, ctx, r2, st2, seeded.RootEntry, "docs/notes")
	if err := st2.Delete(notesID2, true); err != nil {
		t.Fatalf("client 2 Delete: %v", err)
	}

	// A second, unrelated edit so the commit carries more than the delete.
	if _, err := st2.CreateFile(store.RootID, "from-client-2.txt", strings.NewReader("client 2\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if _, err := r2.CreateSnapshot(ctx, st2, src, "client2", nil); err != nil {
		t.Fatalf("client 2 commit: %v", err)
	}

	latest, err := r2.LatestSnapshot(ctx, src)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	tree := flatten(t, ctx, r2, latest.RootEntry)
	c1Tree := flatten(t, ctx, r2, c1.Manifest.RootEntry)

	if got := childNames(tree, "docs/notes"); len(got) != 1 || got[0] != "meeting-02.md" {
		t.Errorf("docs/notes holds %v, want only client 1's edited meeting-02.md", got)
	}

	if tree["docs/notes/meeting-02.md"] != c1Tree["docs/notes/meeting-02.md"] {
		t.Error("meeting-02.md is not client 1's version")
	}

	if _, ok := tree["from-client-2.txt"]; !ok {
		t.Error("client 2's new file is missing")
	}
}
