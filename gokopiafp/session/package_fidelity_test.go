package session

// prompts/149 (120 sub-prompt F step 2, invariants I8 and I4): a package's
// fetchContents (package.materialize) must hand fileproviderd the tree that
// belongs to the pkg:<generation> it reports, and one pkg:<generation>
// must never stand for two trees.

import (
	"encoding/json"
	"testing"
	"time"
)

// A modify of the package clears its children, re-imports the bundle, and
// only then bumps the generation. A materialize that runs in that window
// used to return a half-imported tree with the old generation's version.
func TestPackageMaterializeDuringReplaceMatchesItsVersion(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	edited := map[string]string{
		"classes.nib":      "classes v2\n",
		"keyedobjects.nib": "keyed objects v2\n",
	}

	type fetched struct {
		item Item
		tree map[string]string
	}

	done := make(chan fetched, 1)

	afterPackageClearedHook = func() {
		afterPackageClearedHook = nil

		// fileproviderd's fetchContents, arriving mid-modify.
		go func() {
			dest := t.TempDir() + "/out.nib"
			res := call(t, m, map[string]any{
				"op": "package.materialize", "handle": handle,
				"args": map[string]any{"itemID": it.ID, "destPath": dest},
			})
			done <- fetched{decodeItem(t, res), readTree(t, dest)}
		}()

		// Give an unsynchronized materialize time to finish inside the
		// window; a synchronized one waits for the modify instead.
		select {
		case f := <-done:
			done <- f
		case <-time.After(300 * time.Millisecond):
		}
	}
	t.Cleanup(func() { afterPackageClearedHook = nil })

	mod := decodeItem(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": it.ID, "contentPath": writeBundle(t, edited)},
	}))

	f := <-done

	var want map[string]string

	switch f.item.Version {
	case it.Version:
		want = wantTree(nibFiles)
	case mod.Version:
		want = wantTree(edited)
	default:
		t.Fatalf("materialize reported version %q, neither %q nor %q", f.item.Version, it.Version, mod.Version)
	}

	if len(f.tree) != len(want) {
		t.Fatalf("materialize reported %s but returned %v, want %v", f.item.Version, f.tree, want)
	}

	for k, v := range want {
		if f.tree[k] != v {
			t.Fatalf("materialize reported %s but %s = %q, want %q", f.item.Version, k, f.tree[k], v)
		}
	}
}

// Another client modifies a package and commits; this session rebases onto
// that snapshot. The package's tree changes, so its content version must
// too, or fileproviderd keeps the copy it has and never fetches the new one.
func TestPackageRebaseChangesVersionWhenTreeChanges(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	ctx := contextForTest()

	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))
	s.doSnapshot("manual")

	before := getItem(t, m, handle, it.ID)
	sameTree(t, materialize(t, m, handle, it.ID), wantTree(nibFiles))

	// Client B: a fresh store on the same source (another Mac).
	m2 := NewManager()

	var opened struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(call(t, m2, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": s.source, "stateDir": t.TempDir(),
		},
	}), &opened); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { call(t, m2, map[string]any{"op": "repo.close", "handle": opened.Handle}) })

	bPkg, ok := enumerate(t, m2, opened.Handle, "root")["MainMenu.nib"]
	if !ok || bPkg.PackageType == "" {
		t.Fatalf("client B does not see the package: %+v", bPkg)
	}

	edited := map[string]string{"classes.nib": "classes edited on B\n"}

	call(t, m2, map[string]any{
		"op": "item.modify", "handle": opened.Handle,
		"args": map[string]any{"itemID": bPkg.ID, "contentPath": writeBundle(t, edited)},
	})
	call(t, m2, map[string]any{"op": "snapshot.create", "handle": opened.Handle,
		"args": map[string]any{"trigger": "client B"}})

	// The working-set feed rebases and reports what changed (prompts/157).
	ch, err := s.workingSetChanges(ctx)
	if err != nil {
		t.Fatalf("workingSetChanges: %v", err)
	}

	after := getItem(t, m, handle, it.ID)

	fed := false

	for _, a := range ch.Added {
		if a.ID == it.ID {
			fed = true

			if a.Version != after.Version {
				t.Errorf("feed reports the package as %q, item.get as %q", a.Version, after.Version)
			}
		}
	}

	if !fed {
		t.Errorf("the rebase-changed package %s is not on the working-set feed: %+v", it.ID, ch.Added)
	}
	tree := materialize(t, m, handle, it.ID)

	if tree["classes.nib"] != edited["classes.nib"] {
		t.Fatalf("rebase did not bring B's package tree: %v", tree)
	}

	if after.Version == before.Version {
		t.Errorf("CONFIRMED: package version %q is unchanged although its tree changed in the rebase "+
			"(before: %v, after: %v)", after.Version, wantTree(nibFiles), tree)
	}
}
