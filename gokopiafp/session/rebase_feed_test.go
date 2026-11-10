package session

// prompts/147 (121 item 4): what made 044's live check pass. 044 signalled
// each directory whose listing a rebase changed (signalEnumerator(<dir>)),
// but NSFileProviderManager.h says: "When using
// NSFileProviderReplicatedExtension, only call this method with
// NSFileProviderWorkingSetContainerItemIdentifier. Other container
// identifiers are ignored. The system will automatically propagate working
// set changes to the UI, without explicitly signaling the containers
// currently being viewed in the UI." 044's live log has
// "workingSet.changes: +3 -0" before the container signals: the new file and
// its two changed ancestors, each a didUpdate carrying its parent. That is
// what made the file appear. This test pins that the feed alone carries a
// changed child for every container 044 used to signal, through the exact
// "workingset.changes" JSON Swift decodes, so the container list (removed
// in 147) carried nothing the feed didn't.
//
// Runs against the real P0 test repository (tools/mkrepo.sh) so which
// directories actually changed between the fixture's oldest and newest
// snapshot (tools/README.md's documented edits A and B) comes from a real
// kopia diff, not a hand-picked fixture: docs/notes (meeting-01.md edited),
// code/src (newfeature.go added), media (photo-30.jpg deleted, photo-05.jpg
// rewritten), and docs itself (report.pdf renamed, archive/ added) should all
// have a changed child in the feed, with the change cascading to their own
// parents (code, and root); code/build, which nothing under the fixture's
// edits ever touches, should not.

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// registerTreeForTest registers every entry of dirJSON, recursively, under
// parentID — exactly what a prior Finder enumeration would have left behind.
// Rebase only reconciles what's already registered, so without this every
// child would appear "new" (added), never "updated", and the interesting
// cases (an edit deep in an already-known tree) would never be exercised.
func registerTreeForTest(t *testing.T, r *gokopiafp.Repo, st *store.Store, parentID string, dirJSON []byte) {
	t.Helper()

	ctx := contextForTest()

	children, err := r.ReadDir(ctx, dirJSON)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	for _, c := range children {
		de, derr := gokopiafp.DecodeDirEntry(c)
		if derr != nil {
			t.Fatal(derr)
		}

		id, rerr := st.Register(parentID, c)
		if rerr != nil {
			t.Fatalf("Register %q: %v", de.Name, rerr)
		}

		if de.Type == snapshot.EntryTypeDirectory {
			registerTreeForTest(t, r, st, id, c)
		}
	}
}

// childIDPath walks a slash-separated path from the store root through the
// child index, failing the test if any element is missing.
func childIDPath(t *testing.T, st *store.Store, path string) string {
	t.Helper()

	cur := store.RootID

	for _, name := range strings.Split(path, "/") {
		id, ok := st.ChildID(cur, name)
		if !ok {
			t.Fatalf("path %q: no child %q under %q", path, name, cur)
		}

		cur = id
	}

	return cur
}

func TestRebaseFeedCarriesAChangedChildOfEveryChangedContainer(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := contextForTest()

	r, err := gokopiafp.OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository: %v", err)
	}
	t.Cleanup(func() {
		if err := r.Close(ctx); err != nil {
			t.Errorf("Close: %v", err)
		}
	})

	infos, err := r.ListSnapshotManifests(ctx, testSource)
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}
	if len(infos) < 2 {
		t.Skipf("need >= 2 fixture snapshots, got %d", len(infos))
	}

	older, newer := infos[0], infos[len(infos)-1]
	if older.ID == newer.ID {
		t.Skip("fixture has only one distinct snapshot")
	}

	// A store that only knows the OLDEST snapshot, fully registered — as if
	// Finder had already enumerated everything — so rebaseToLatest has real
	// records to reconcile against the newest snapshot.
	rec := stats.New()

	st, err := store.Open(t.TempDir(), rec)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(older.RootEntry, "", older.ID, older.StartTime); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	registerTreeForTest(t, r, st, store.RootID, older.RootEntry)

	// Build the session directly (as fakerepo_test.go's openOnFake does),
	// register it with a Manager, and drive it through the real op-dispatch
	// surface so the test also exercises the exact JSON boundary Swift's
	// DomainSession.SnapshotChanges decodes.
	s := &Session{repo: r, st: st, rec: rec, source: testSource}
	s.emit = func(string, map[string]any) {}

	m := NewManager()
	m.mu.Lock()
	m.next++
	handle := m.next
	m.sessions[handle] = s
	m.mu.Unlock()

	result := call(t, m, map[string]any{"op": "workingset.changes", "handle": handle})

	var decoded struct {
		Added   []Item   `json:"added"`
		Removed []string `json:"removed"`
	}
	if err := json.Unmarshal(result, &decoded); err != nil {
		t.Fatalf("decoding workingset.changes result: %v", err)
	}

	if len(decoded.Added) == 0 {
		t.Fatal("the feed is empty; want the fixture's changed items " +
			"(if this fails, check whether tools/README.md's documented edits A/B still hold for this build)")
	}

	// fileproviderd updates a container from its children's didUpdate.
	parents := map[string]bool{}
	for _, it := range decoded.Added {
		parents[it.Parent] = true
	}

	// Leaves whose own children changed, and every ancestor up to root:
	// kopia's content-addressed directory hashing changes every ancestor's
	// ObjectID too, so each ancestor is itself a changed child of its parent.
	wantParents := []string{"", "media", "docs", "docs/notes", "code", "code/src"}

	for _, path := range wantParents {
		id := store.RootID
		label := "root"

		if path != "" {
			id = childIDPath(t, st, path)
			label = path
		}

		if !parents[id] {
			t.Errorf("no changed child of %s (id %s) in the feed; added = %+v", label, id, decoded.Added)
		}
	}

	// Negative case: nothing under code/build changes between the fixture's
	// oldest and newest snapshot.
	if id := childIDPath(t, st, "code/build"); parents[id] {
		t.Errorf("code/build has a changed child in the feed, but the fixture never edits under it; added = %+v", decoded.Added)
	}

	if len(decoded.Removed) == 0 {
		t.Error("no removals in the feed; want media/photo-30.jpg's")
	}
}
