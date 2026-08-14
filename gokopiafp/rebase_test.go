package gokopiafp

// Rebase must fast-forward a store hydrated from an older snapshot onto a newer
// one — surfacing another client's additions/edits/deletions in the mutable top
// — while preserving item IDs. The fixture's three snapshots of testSource carry
// documented edits between them, so rebasing the oldest onto the newest exercises
// updates, additions and removals.

import (
	"context"
	"fmt"
	"path"
	"strings"
	"testing"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// registerAll registers every entry of a snapshot tree into the store (as an
// enumeration would), so rebase has records to reconcile.
func registerAll(t *testing.T, ctx context.Context, r *Repo, st *store.Store, parentID string, dirJSON []byte) {
	t.Helper()

	children, err := r.ReadDir(ctx, dirJSON)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	for _, c := range children {
		de, derr := DecodeDirEntry(c)
		if derr != nil {
			t.Fatal(derr)
		}

		id, rerr := st.Register(parentID, c)
		if rerr != nil {
			t.Fatalf("Register %q: %v", de.Name, rerr)
		}

		if de.Type == snapshot.EntryTypeDirectory {
			registerAll(t, ctx, r, st, id, c)
		}
	}
}

// storeChildID walks a slash path from the root through the store's child index.
func storeChildID(st *store.Store, path string) (string, bool) {
	cur := store.RootID
	for _, name := range strings.Split(path, "/") {
		id, ok := st.ChildID(cur, name)
		if !ok {
			return "", false
		}

		cur = id
	}

	return cur, true
}

func contains(ids []string, want string) bool {
	for _, id := range ids {
		if id == want {
			return true
		}
	}

	return false
}

// storeFlatten enumerates the store the way opDirEnumerate does — registered
// children merged with base children (faulting the latter in) — and returns
// "type objectID size" per path, so it can be compared against flatten() of a
// snapshot. This is what Finder actually sees.
func storeFlatten(t *testing.T, ctx context.Context, r *Repo, st *store.Store, dirID, prefix string, out map[string]string) {
	t.Helper()

	byName := map[string]store.Record{}
	for _, c := range st.ChildrenOf(dirID) {
		byName[c.Name] = c
	}

	rec, _ := st.Get(dirID)
	tomb := st.TombstonesUnder(dirID)

	if rec.Base != nil {
		children, err := r.ReadDir(ctx, rec.Base)
		if err != nil {
			t.Fatalf("ReadDir during storeFlatten of %q: %v", prefix, err)
		}

		for _, c := range children {
			de, _ := DecodeDirEntry(c)
			if _, ok := byName[de.Name]; ok || tomb[de.Name] {
				continue
			}

			id, rerr := st.Register(dirID, c) // fault + register, exactly as enumeration does
			if rerr != nil {
				t.Fatalf("Register %q: %v", de.Name, rerr)
			}

			byName[de.Name], _ = st.Get(id)
		}
	}

	for name, c := range byName {
		p := path.Join(prefix, name)

		de, err := DecodeDirEntry(c.Base)
		if err != nil {
			t.Fatalf("decode base of %q: %v", p, err)
		}

		out[p] = fmt.Sprintf("%s %s %d", de.Type, de.ObjectID, de.FileSize)

		if c.Type == string(snapshot.EntryTypeDirectory) {
			storeFlatten(t, ctx, r, st, c.ID, p, out)
		}
	}
}

func TestRebaseFastForwardsMutableTop(t *testing.T) {
	ctx, r := openTestRepo(t)

	infos, err := r.ListSnapshotManifests(ctx, testSource) // oldest → newest
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}
	if len(infos) < 2 {
		t.Skipf("need >= 2 fixture snapshots, got %d", len(infos))
	}

	older := infos[0]
	newer := infos[len(infos)-1]

	before := flatten(t, ctx, r, older.RootEntry)
	after := flatten(t, ctx, r, newer.RootEntry)
	changed, _, removed := diffTrees(before, after)
	if len(changed) == 0 {
		t.Skip("fixture snapshots are identical")
	}

	// A store that only knows the OLDER snapshot.
	st := newHydratedStore(t, older)
	registerAll(t, ctx, r, st, store.RootID, older.RootEntry)

	// Pick a changed FILE and remember its item ID, to prove IDs are stable.
	var changedFile, changedID string
	for _, p := range changed {
		if de, _ := DecodeDirEntry(lookup(t, ctx, r, newer.RootEntry, p)); de.Type == snapshot.EntryTypeFile {
			if id, ok := storeChildID(st, p); ok {
				changedFile, changedID = p, id
				break
			}
		}
	}

	res, err := Rebase(ctx, r, st, newer.RootEntry, newer.ID, newer.StartTime)
	if err != nil {
		t.Fatalf("Rebase: %v", err)
	}

	if got := st.GetMeta("baseManifest"); got != newer.ID {
		t.Errorf("baseManifest = %q; want %q", got, newer.ID)
	}
	if st.DirtyCount() != 0 {
		t.Errorf("rebase dirtied %d items; want 0 (a fast-forward creates no local edits)", st.DirtyCount())
	}

	// The whole mutable top now matches the newer snapshot: enumerating the store
	// (registered items + lazily-faulted base children, as Finder does) yields
	// exactly the newer snapshot tree.
	got := map[string]string{}
	storeFlatten(t, ctx, r, st, store.RootID, "", got)

	for p, want := range after {
		if got[p] != want {
			t.Errorf("path %q after rebase = %q; want %q", p, got[p], want)
		}
	}
	for p := range got {
		if _, ok := after[p]; !ok {
			t.Errorf("path %q present after rebase but not in the newer snapshot", p)
		}
	}

	// Paths that vanished upstream are gone from the store's child index.
	for _, p := range removed {
		if _, ok := storeChildID(st, p); ok {
			t.Errorf("removed path %q still present after rebase", p)
		}
	}

	// The changed file kept its item ID and was reported as an update.
	if changedFile != "" {
		afterID, ok := storeChildID(st, changedFile)
		if !ok || afterID != changedID {
			t.Errorf("changed file %q id %q→%q; want stable", changedFile, changedID, afterID)
		}
		if !contains(res.Updated, changedID) {
			t.Errorf("changed file %q (%s) not in res.Updated %v", changedFile, changedID, res.Updated)
		}
	}
}
