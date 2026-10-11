package gokopiafp

// Integration tests for the write path (P2): overlay + uploader
// short-circuit + store commit, against the P0 test repository. Snapshots
// are uploaded under unique throwaway sources so the shared fixture source
// (and the P1 tests) stay untouched.

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"os"
	"path"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

func uniqueSource(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("test@kopiabrowser:/p2/%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
}

func newHydratedStore(t *testing.T, latest ManifestInfo) *store.Store {
	t.Helper()

	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}

	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(latest.RootEntry, "", latest.ID, latest.StartTime); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	return st
}

// registerPath walks base-tree path elements from the root, registering each
// in the store, and returns the final element's item ID.
func registerPath(t *testing.T, ctx context.Context, r *Repo, st *store.Store, rootJSON []byte, p string) string {
	t.Helper()

	parentID := store.RootID
	cur := rootJSON

	for _, elem := range strings.Split(p, "/") {
		children, err := r.ReadDir(ctx, cur)
		if err != nil {
			t.Fatalf("ReadDir during register of %q: %v", p, err)
		}

		var childJSON []byte

		for _, c := range children {
			de, err := DecodeDirEntry(c)
			if err != nil {
				t.Fatal(err)
			}

			if de.Name == elem {
				childJSON = c
				break
			}
		}

		if childJSON == nil {
			t.Fatalf("register %q: element %q not found", p, elem)
		}

		id, err := st.Register(parentID, childJSON)
		if err != nil {
			t.Fatalf("Register(%q): %v", elem, err)
		}

		parentID = id
		cur = childJSON
	}

	return parentID
}

// flatten maps every path in a snapshot tree to "type obj size".
func flatten(t *testing.T, ctx context.Context, r *Repo, rootJSON []byte) map[string]string {
	t.Helper()

	out := map[string]string{}

	var walk func(prefix string, dirJSON []byte)

	walk = func(prefix string, dirJSON []byte) {
		children, err := r.ReadDir(ctx, dirJSON)
		if err != nil {
			t.Fatalf("ReadDir(%q): %v", prefix, err)
		}

		for _, c := range children {
			de, err := DecodeDirEntry(c)
			if err != nil {
				t.Fatal(err)
			}

			p := path.Join(prefix, de.Name)
			out[p] = fmt.Sprintf("%s %s %d", de.Type, de.ObjectID, de.FileSize)

			if de.Type == snapshot.EntryTypeDirectory {
				walk(p, c)
			}
		}
	}

	walk("", rootJSON)

	return out
}

// diffTrees returns the sets of changed, added, and removed paths.
func diffTrees(before, after map[string]string) (changed, added, removed []string) {
	for p, v := range after {
		if bv, ok := before[p]; !ok {
			added = append(added, p)
		} else if bv != v {
			changed = append(changed, p)
		}
	}

	for p := range before {
		if _, ok := after[p]; !ok {
			removed = append(removed, p)
		}
	}

	return changed, added, removed
}

func sortedEqual(got []string, want ...string) bool {
	if len(got) != len(want) {
		return false
	}

	m := map[string]bool{}
	for _, g := range got {
		m[g] = true
	}

	for _, w := range want {
		if !m[w] {
			return false
		}
	}

	return true
}

func TestSnapshotOneDirtyFile(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")

	newContent := "modified by P2 test\n"
	if err := st.UpdateContent(id, strings.NewReader(newContent), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	src := uniqueSource(t)

	res, err := r.CreateSnapshot(ctx, st, src, "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	// the short-circuit, asserted: nothing clean was opened, exactly the one
	// dirty file was read, and clean reuse actually happened
	if res.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d, want 0", res.Counters.CleanFileOpens)
	}

	if res.Counters.DirtyFileOpens != 1 {
		t.Errorf("DirtyFileOpens = %d, want 1", res.Counters.DirtyFileOpens)
	}

	if res.Counters.CleanReuses == 0 {
		t.Error("CleanReuses = 0, want > 0")
	}

	// the diff is exactly the edit (plus the ancestor directories)
	changed, added, removed := diffTrees(
		flatten(t, ctx, r, latest.RootEntry),
		flatten(t, ctx, r, res.Manifest.RootEntry))

	if !sortedEqual(changed, "docs", "docs/notes", "docs/notes/meeting-02.md") {
		t.Errorf("changed = %v, want exactly [docs docs/notes docs/notes/meeting-02.md]", changed)
	}

	if len(added)+len(removed) != 0 {
		t.Errorf("added = %v, removed = %v, want none", added, removed)
	}

	// content round-trips through the new snapshot
	entry := lookup(t, ctx, r, res.Manifest.RootEntry, "docs/notes/meeting-02.md")
	buf := make([]byte, len(newContent)+8)

	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != newContent {
		t.Errorf("new content = %q, %v; want %q", buf[:n], err, newContent)
	}

	// store committed: clean, base advanced, delta released
	if got := st.DirtyCount(); got != 0 {
		t.Errorf("DirtyCount after commit = %d, want 0", got)
	}

	rec, _ := st.Get(id)
	newDE, err := DecodeDirEntry(rec.Base)
	if err != nil {
		t.Fatal(err)
	}

	treeDE, err := DecodeDirEntry(entry)
	if err != nil {
		t.Fatal(err)
	}

	if newDE.ObjectID != treeDE.ObjectID {
		t.Errorf("committed base ObjectID %v != tree ObjectID %v", newDE.ObjectID, treeDE.ObjectID)
	}

	if entries, _ := os.ReadDir(st.DeltaDir()); len(entries) != 0 {
		t.Errorf("delta dir not empty after commit: %v", entries)
	}

	if got := st.GetMeta("baseManifest"); got != res.Manifest.ID {
		t.Errorf("baseManifest = %q, want %q", got, res.Manifest.ID)
	}

	if infos, err := r.ListSnapshotManifests(ctx, src); err != nil || len(infos) != 1 {
		t.Errorf("manifests for %q = %d, %v; want 1", src, len(infos), err)
	}
}

// TestRenameCleanFileKeepsObjectID is the sharpest short-circuit proof: a
// pure rename must produce a snapshot whose renamed entry carries the *same*
// object ID without any content being opened.
func TestRenameCleanFileKeepsObjectID(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "media/photo-01.jpg")

	mediaID, _ := st.ChildID(store.RootID, "media")
	if err := st.Rename(id, mediaID, "photo-renamed.jpg"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	if res.Counters.CleanFileOpens != 0 || res.Counters.DirtyFileOpens != 0 {
		t.Errorf("opens = %d clean / %d dirty, want 0 / 0",
			res.Counters.CleanFileOpens, res.Counters.DirtyFileOpens)
	}

	before := flatten(t, ctx, r, latest.RootEntry)
	after := flatten(t, ctx, r, res.Manifest.RootEntry)

	if _, ok := after["media/photo-01.jpg"]; ok {
		t.Error("old name still present after rename")
	}

	oldDesc, newDesc := before["media/photo-01.jpg"], after["media/photo-renamed.jpg"]
	if newDesc == "" || oldDesc != newDesc {
		t.Errorf("renamed entry = %q, want same type/obj/size as original %q", newDesc, oldDesc)
	}
}

// TestDeleteSurvivesSubsequentUnrelatedCommit answers prompts/047's Part A
// finding: commitSnapshotToStore only refreshes the Base of records literally
// in the modified set, never their ancestor directories. A directory that is
// never itself directly modified is served by BuildOverlay as a cleanDir
// (its stored Base DirEntry reused verbatim, unhashed) the moment nothing
// currently dirty lives under it — so once a delete's own tombstone leaves
// the modified set (today: purged unconditionally on commit), any LATER,
// wholly unrelated commit reuses the ancestor's stale, never-refreshed Base,
// which still contains the deleted child. This resurrects the delete in the
// repository's own manifest tree with no race and no second writer at all —
// purely sequential, single-session use. Confirmed to fail against pre-fix
// code (see prompts/047's Part A) before the commitSnapshotToStore ancestor
// refresh was added.
func TestDeleteSurvivesSubsequentUnrelatedCommit(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)

	// Delete a file whose parent directory ("docs/notes") is not touched by
	// anything else in either commit below.
	delID := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")
	if err := st.Delete(delID, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	src := uniqueSource(t)

	first, err := r.CreateSnapshot(ctx, st, src, "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot (delete): %v", err)
	}

	if _, ok := flatten(t, ctx, r, first.Manifest.RootEntry)["docs/notes/meeting-02.md"]; ok {
		t.Fatal("meeting-02.md still present in the delete's own manifest")
	}

	// Second, wholly unrelated commit: edit a file elsewhere in the tree.
	// Nothing under docs/ or docs/notes/ is touched.
	editID := registerPath(t, ctx, r, st, latest.RootEntry, "media/photo-01.jpg")
	if err := st.UpdateContent(editID, strings.NewReader("unrelated edit"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	second, err := r.CreateSnapshot(ctx, st, src, "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot (unrelated edit): %v", err)
	}

	if _, ok := flatten(t, ctx, r, second.Manifest.RootEntry)["docs/notes/meeting-02.md"]; ok {
		t.Error("BUG: meeting-02.md resurfaced in the repository's own manifest tree after a later, wholly unrelated commit — no second writer or race involved")
	}
}

// TestManifestLineageTagRoundTrips is a focused check, ahead of the rest of
// prompts/047's Part B, that snapshot.Manifest.Tags actually persists through
// SaveSnapshot/LoadSnapshot (unlike e.g. RetentionReasons, which is explicitly
// json:"-") — the lineage descent check rebaseDir needs depends entirely on
// this round-tripping correctly.
func TestManifestLineageTagRoundTrips(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	src := uniqueSource(t)

	// First snapshot: base is whatever Hydrate recorded (latest.ID).
	first, err := r.CreateSnapshot(ctx, st, src, "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot (first): %v", err)
	}

	infos, err := r.ListSnapshotManifests(ctx, src)
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}

	if len(infos) != 1 || infos[0].ID != first.Manifest.ID {
		t.Fatalf("infos = %+v, want exactly the first manifest", infos)
	}

	if infos[0].Parent != latest.ID {
		t.Errorf("first manifest Parent = %q, want %q (the store's base at commit time)", infos[0].Parent, latest.ID)
	}

	// Second snapshot: base should now be the first manifest's own ID.
	editID := registerPath(t, ctx, r, st, latest.RootEntry, "media/photo-01.jpg")
	if err := st.UpdateContent(editID, strings.NewReader("second edit"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	second, err := r.CreateSnapshot(ctx, st, src, "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot (second): %v", err)
	}

	loaded, err := r.LoadManifestInfo(ctx, second.Manifest.ID)
	if err != nil {
		t.Fatalf("LoadManifestInfo: %v", err)
	}

	if loaded.Parent != first.Manifest.ID {
		t.Errorf("second manifest Parent = %q, want %q (the first manifest's own ID)", loaded.Parent, first.Manifest.ID)
	}
}

func TestDeleteAndCreate(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)

	// delete a base file
	delID := registerPath(t, ctx, r, st, latest.RootEntry, "empty.txt")
	if err := st.Delete(delID, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	// create a directory with a file in it
	dirID, err := st.CreateDir(store.RootID, "p2new", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}

	created := "hello from p2\n"
	if _, err := st.CreateFile(dirID, "hello.txt", strings.NewReader(created), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	if res.Counters.CleanFileOpens != 0 || res.Counters.DirtyFileOpens != 1 {
		t.Errorf("opens = %d clean / %d dirty, want 0 / 1",
			res.Counters.CleanFileOpens, res.Counters.DirtyFileOpens)
	}

	changed, added, removed := diffTrees(
		flatten(t, ctx, r, latest.RootEntry),
		flatten(t, ctx, r, res.Manifest.RootEntry))

	if !sortedEqual(added, "p2new", "p2new/hello.txt") {
		t.Errorf("added = %v, want [p2new p2new/hello.txt]", added)
	}

	if !sortedEqual(removed, "empty.txt") {
		t.Errorf("removed = %v, want [empty.txt]", removed)
	}

	if len(changed) != 0 {
		t.Errorf("changed = %v, want none (all edits are adds/removes at the root)", changed)
	}

	entry := lookup(t, ctx, r, res.Manifest.RootEntry, "p2new/hello.txt")
	buf := make([]byte, 64)

	n, err := r.ReadFile(ctx, entry, 0, buf)
	if err != nil || string(buf[:n]) != created {
		t.Errorf("created content = %q, %v; want %q", buf[:n], err, created)
	}

	if got := st.DirtyCount(); got != 0 {
		t.Errorf("DirtyCount after commit = %d, want 0", got)
	}
}

// TestSnapshotObeysKopiaignore answers prompts/011-kopiaignore-obeyed.md: does a
// .kopiaignore file get obeyed while snapshotting? CreateSnapshot does
// nothing special for this — it Just Works because kopia's own
// snapshotfs.Uploader wraps whatever root it's given in ignorefs.New, driven
// by the source's policy tree (default DotIgnoreFiles = [".kopiaignore"]),
// and BuildOverlay's synthetic tree serves ".kopiaignore" like any other
// file, so the wrapper can read it.
func TestSnapshotObeysKopiaignore(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)

	dirID, err := st.CreateDir(store.RootID, "p2ignore", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}

	if _, err := st.CreateFile(dirID, ".kopiaignore", strings.NewReader("ignored.txt\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile(.kopiaignore): %v", err)
	}

	if _, err := st.CreateFile(dirID, "ignored.txt", strings.NewReader("should not be snapshotted\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile(ignored.txt): %v", err)
	}

	if _, err := st.CreateFile(dirID, "kept.txt", strings.NewReader("should be snapshotted\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile(kept.txt): %v", err)
	}

	res, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "test", nil)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	tree := flatten(t, ctx, r, res.Manifest.RootEntry)

	if _, ok := tree["p2ignore/ignored.txt"]; ok {
		t.Errorf("p2ignore/ignored.txt present in uploaded tree, want excluded by .kopiaignore")
	}

	if _, ok := tree["p2ignore/.kopiaignore"]; !ok {
		t.Errorf("p2ignore/.kopiaignore missing from uploaded tree")
	}

	if _, ok := tree["p2ignore/kept.txt"]; !ok {
		t.Errorf("p2ignore/kept.txt missing from uploaded tree, want present (not matched by .kopiaignore)")
	}

	// The ignored file was never captured in the manifest, so
	// commitSnapshotToStore can't resolve it against the new tree and leaves
	// it dirty: it stays visible/editable locally, it just never leaves the
	// domain inside a snapshot.
	if got := st.DirtyCount(); got != 1 {
		t.Errorf("DirtyCount after commit = %d, want 1 (ignored.txt stays dirty forever)", got)
	}
}

// TestSnapshotStatsLogged wires a real stats.Recorder through CreateSnapshot
// and checks the §9.1 contract: a queryable aggregate plus a pretty-printed
// snapshot event on the standard logger.
func TestSnapshotStatsLogged(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "README.txt")

	if err := st.UpdateContent(id, strings.NewReader("stats test\n"), time.Now()); err != nil {
		t.Fatal(err)
	}

	// Route the durable log at a buffer, as the FFI does with a log path set.
	var buf bytes.Buffer

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)

	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	rec := stats.New()

	if _, err := r.CreateSnapshot(ctx, st, uniqueSource(t), "unit-test", rec); err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}

	agg := statstest.Aggregates(&buf)
	if agg["snapshot"].Count != 1 {
		t.Errorf("snapshot aggregate count = %d, want 1", agg["snapshot"].Count)
	}

	if agg["snapshot"].Sums["files_hashed"] != 1 {
		t.Errorf("files_hashed sum = %v, want 1", agg["snapshot"].Sums["files_hashed"])
	}

	out := buf.String()
	if !strings.Contains(out, "stats snapshot") || !strings.Contains(out, `"trigger":"unit-test"`) {
		t.Errorf("log missing snapshot event line: %q", out)
	}
}

// setKeepLatest installs a retention policy on src that keeps only the n most
// recent snapshots, the same way `kopia policy set --keep-latest=n` would.
func setKeepLatest(t *testing.T, ctx context.Context, r *Repo, src string, n int) {
	t.Helper()

	si, err := snapshot.ParseSourceInfo(src, "", "")
	if err != nil {
		t.Fatalf("ParseSourceInfo: %v", err)
	}

	keep := policy.OptionalInt(n)
	pol := &policy.Policy{RetentionPolicy: policy.RetentionPolicy{KeepLatest: &keep}}

	err = repo.WriteSession(ctx, r.upload, repo.WriteSessionOptions{Purpose: "test set policy"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			return policy.SetPolicy(ctx, w, si, pol)
		})
	if err != nil {
		t.Fatalf("SetPolicy: %v", err)
	}
}

// TestCreateSnapshotAppliesRetentionPolicy proves CreateSnapshot thins old
// manifests per the source's retention policy exactly like the kopia CLI's
// `snapshot create` does (prompts/design.md's Q3 "kopia snapshot thinning" claim,
// which previously never fired for KopiaBrowser-made snapshots because
// nothing called policy.ApplyRetentionPolicy).
func TestCreateSnapshotAppliesRetentionPolicy(t *testing.T) {
	ctx, r := openTestRepo(t)

	latest, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot: %v", err)
	}

	src := uniqueSource(t)
	setKeepLatest(t, ctx, r, src, 1)

	st := newHydratedStore(t, latest)
	id := registerPath(t, ctx, r, st, latest.RootEntry, "docs/notes/meeting-02.md")

	var manifestIDs []string

	for i := 0; i < 3; i++ {
		if err := st.UpdateContent(id, strings.NewReader(fmt.Sprintf("retention test edit %d\n", i)), time.Now()); err != nil {
			t.Fatalf("UpdateContent %d: %v", i, err)
		}

		res, err := r.CreateSnapshot(ctx, st, src, "test", nil)
		if err != nil {
			t.Fatalf("CreateSnapshot %d: %v", i, err)
		}

		manifestIDs = append(manifestIDs, res.Manifest.ID)

		// The first snapshot is also the only (and thus latest) one: nothing to
		// expire. Every snapshot after that pushes the prior one out of a
		// keep-latest=1 policy.
		wantExpired := 0
		if i > 0 {
			wantExpired = 1
		}

		if res.Expired != wantExpired {
			t.Errorf("snapshot %d: Expired = %d, want %d", i, res.Expired, wantExpired)
		}

		infos, err := r.ListSnapshotManifests(ctx, src)
		if err != nil {
			t.Fatalf("ListSnapshotManifests %d: %v", i, err)
		}

		if len(infos) != 1 {
			t.Errorf("snapshot %d: manifests for %q = %d, want 1", i, src, len(infos))
		}

		if len(infos) == 1 && infos[0].ID != res.Manifest.ID {
			t.Errorf("snapshot %d: surviving manifest = %q, want the just-created %q", i, infos[0].ID, res.Manifest.ID)
		}
	}

	// Sanity: the three snapshots really were distinct manifests, not the same
	// one reused, so the thinning actually had something to delete.
	if manifestIDs[0] == manifestIDs[1] || manifestIDs[1] == manifestIDs[2] {
		t.Errorf("manifest IDs not distinct: %v", manifestIDs)
	}
}
