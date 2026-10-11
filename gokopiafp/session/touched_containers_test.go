package session

// End-to-end coverage for prompts/044-rebase-does-not-signal-live-enumerator.md:
// TouchedContainers must survive the whole path from gokopiafp.Rebase's real
// diff of the P0 fixture, through session.rebaseToLatest/workingSetChanges, out
// through the exact "workingset.changes" JSON op Swift's WorkingSetEnumerator
// drives (DomainSession.SnapshotChanges.touchedContainers). Unaffected by
// prompts/054's removal of `.snapshots/<ts>/`: this covers the live-tree
// rebase/touched-container half of the change feed, not the historical
// subtree. This is distinct
// from TestWorkingSetCarriesRebaseChanges (rebase_wiring_test.go), which
// synthesizes its rebase result by hand rather than running a real rebase, and
// predates TouchedContainers entirely.
//
// Runs against the real P0 test repository (tools/mkrepo.sh) so which
// directories actually changed between the fixture's oldest and newest
// snapshot (tools/README.md's documented edits A and B) comes from a real
// kopia diff, not a hand-picked fixture: docs/notes (meeting-01.md edited),
// code/src (newfeature.go added), media (photo-30.jpg deleted, photo-05.jpg
// rewritten), and docs itself (report.pdf renamed, archive/ added) should all
// be touched, with their changes cascading to their own parents (code, and
// root); code/build, which nothing under the fixture's edits ever touches,
// should not be.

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
// TouchedContainers cases (an edit deep in an already-known tree) would never
// be exercised.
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

func TestSnapshotsChangesCarriesTouchedContainersEndToEnd(t *testing.T) {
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
		TouchedContainers []string `json:"touchedContainers"`
	}
	if err := json.Unmarshal(result, &decoded); err != nil {
		t.Fatalf("decoding workingset.changes result: %v", err)
	}

	if len(decoded.TouchedContainers) == 0 {
		t.Fatal("touchedContainers is empty; want at least the fixture's known-changed directories " +
			"(if this fails, check whether tools/README.md's documented edits A/B still hold for this build)")
	}

	touched := map[string]bool{}
	for _, id := range decoded.TouchedContainers {
		touched[id] = true
	}

	// Directories a Finder window open on them should be told to re-list:
	// leaves whose own children changed, and every ancestor up to root, since
	// kopia's content-addressed directory hashing means a changed descendant
	// changes every ancestor's own ObjectID too (reported as an "Updated" item
	// at the ancestor's parent).
	wantTouched := []string{"", "media", "docs", "docs/notes", "code", "code/src"}

	for _, path := range wantTouched {
		id := store.RootID
		label := "root"

		if path != "" {
			id = childIDPath(t, st, path)
			label = path
		}

		if !touched[id] {
			t.Errorf("expected container %s (id %s) to be touched; touchedContainers = %v", label, id, decoded.TouchedContainers)
		}
	}

	// Negative case: nothing under code/build changes between the fixture's
	// oldest and newest snapshot, so it must NOT be signaled — proves
	// TouchedContainers is precise, not "everything registered."
	if id := childIDPath(t, st, "code/build"); touched[id] {
		t.Errorf("code/build should not be touched (fixture never edits anything under it); touchedContainers = %v", decoded.TouchedContainers)
	}

	for i := 1; i < len(decoded.TouchedContainers); i++ {
		if decoded.TouchedContainers[i] <= decoded.TouchedContainers[i-1] {
			t.Errorf("touchedContainers not sorted/deduplicated: %v", decoded.TouchedContainers)
		}
	}
}
