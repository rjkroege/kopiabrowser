package session

// prompts/074 (2026-10-14): fileproviderd hands a bundle it considers a
// package (an old-style `.nib` written by `git clone`) to item.create as one
// directory-typed item whose contentPath is the whole bundle. The extension
// created an empty directory, never stored the bundle's files, and reported
// the item as a plain folder — fileproviderd answered itemKindMismatch,
// retried into already-exists forever, then replaced the user's bundle with
// our empty folder.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const nibType = "com.apple.interfacebuilder.document"

// writeBundle builds an old-style nib bundle: three files plus, to cover
// the other entry kinds, a nested directory and a symlink.
func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()

	dir := filepath.Join(t.TempDir(), "MainMenu.nib")

	for rel, content := range files {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink("keyedobjects.nib", filepath.Join(dir, "current")); err != nil {
		t.Fatal(err)
	}

	return dir
}

var nibFiles = map[string]string{
	"classes.nib":        "classes v1\n",
	"info.nib":           "info v1\n",
	"keyedobjects.nib":   "keyed objects v1\n",
	"Resources/icon.txt": "nested\n",
}

// readTree flattens a directory tree into rel-path → content, with symlinks
// as "-> target".
func readTree(t *testing.T, root string) map[string]string {
	t.Helper()

	out := map[string]string{}

	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}

		rel, _ := filepath.Rel(root, p)

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}

			out[rel] = "-> " + target
		case info.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}

			out[rel] = string(b)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func wantTree(files map[string]string) map[string]string {
	out := map[string]string{"current": "-> keyedobjects.nib"}
	for k, v := range files {
		out[k] = v
	}

	return out
}

func sameTree(t *testing.T, got, want map[string]string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("tree has %d entries, want %d: got %v", len(got), len(want), got)
	}

	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func decodeItem(t *testing.T, res json.RawMessage) Item {
	t.Helper()

	var out struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Item
}

func createPackageItem(t *testing.T, m *Manager, handle uint64, bundle string) Item {
	t.Helper()

	return decodeItem(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "MainMenu.nib", "type": "d",
			"contentPath": bundle, "packageType": nibType,
		},
	}))
}

func materialize(t *testing.T, m *Manager, handle uint64, itemID string) map[string]string {
	t.Helper()

	return readTree(t, materializeTo(t, m, handle, itemID))
}

// materializeTo runs package.materialize into a fresh directory and returns it.
func materializeTo(t *testing.T, m *Manager, handle uint64, itemID string) string {
	t.Helper()

	dest := filepath.Join(t.TempDir(), "out.nib")

	call(t, m, map[string]any{
		"op": "package.materialize", "handle": handle,
		"args": map[string]any{"itemID": itemID, "destPath": dest},
	})

	return dest
}

func TestPackageCreateStoresBundleAndReportsPackage(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	if it.Type != "d" || it.PackageType != nibType {
		t.Fatalf("created item type=%q packageType=%q; want d / %q", it.Type, it.PackageType, nibType)
	}

	// The same kind must come back from a listing of the parent, or
	// fileproviderd sees the package turn into a folder later.
	if got := enumerate(t, m, handle, "root")["MainMenu.nib"].PackageType; got != nibType {
		t.Errorf("dir.enumerate packageType = %q, want %q", got, nibType)
	}

	// The bundle's files were stored, not just an empty directory.
	sameTree(t, materialize(t, m, handle, it.ID), wantTree(nibFiles))
}

func TestPackageSurvivesSnapshotAndHidesChildrenFromChangeFeed(t *testing.T) {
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

	if n := s.st.DirtyCount(); n != 0 {
		t.Fatalf("store still dirty after snapshot: %d", n)
	}

	// Clean now: materialization reads the files back from the repository.
	sameTree(t, materialize(t, m, handle, it.ID), wantTree(nibFiles))

	ch, err := s.workingSetChanges(ctx)
	if err != nil {
		t.Fatal(err)
	}

	sawPackage := false

	for _, a := range ch.Added {
		if a.ID == it.ID {
			sawPackage = true

			if a.PackageType != nibType {
				t.Errorf("change feed reports package with packageType %q", a.PackageType)
			}

			continue
		}

		if root, inside := s.packageRootOf(a.ID); inside {
			t.Errorf("change feed reports %q (inside package %q) to fileproviderd", a.Name, root)
		}
	}

	if !sawPackage {
		t.Errorf("change feed did not report the package itself; added=%+v", ch.Added)
	}
}

func TestPackageModifyReplacesContentsAndBumpsVersion(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	edited := map[string]string{
		"classes.nib":      "classes v2\n", // changed
		"keyedobjects.nib": "keyed objects v1\n",
		"designable.nib":   "new\n", // added; info.nib and Resources/ removed
	}

	mod := decodeItem(t, call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": it.ID, "contentPath": writeBundle(t, edited)},
	}))

	if mod.Version == it.Version {
		t.Errorf("package version unchanged by a content modify: %q", mod.Version)
	}

	if mod.PackageType != nibType {
		t.Errorf("modify lost packageType: %q", mod.PackageType)
	}

	sameTree(t, materialize(t, m, handle, it.ID), wantTree(edited))
}

// After a snapshot the package is base-backed: a modify tombstones the base
// children and creates dirty ones in their place. Materializing must merge
// the two the way a snapshot would, and keep modes and mtimes.
func TestPackageMaterializeMergesSnapshotAndLocalEdits(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	s.doSnapshot("manual")

	edited := map[string]string{
		"classes.nib":      "classes v2\n",
		"keyedobjects.nib": "keyed objects v1\n",
		"tool.sh":          "#!/bin/sh\n",
	}
	bundle := writeBundle(t, edited)
	mtime := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)

	if err := os.Chmod(filepath.Join(bundle, "tool.sh"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Chtimes(filepath.Join(bundle, "classes.nib"), mtime, mtime); err != nil {
		t.Fatal(err)
	}

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": it.ID, "contentPath": bundle},
	})

	dest := materializeTo(t, m, handle, it.ID)
	sameTree(t, readTree(t, dest), wantTree(edited))

	if fi, err := os.Stat(filepath.Join(dest, "tool.sh")); err != nil || fi.Mode().Perm() != 0o755 {
		t.Errorf("tool.sh mode = %v (err %v), want 0755", fi.Mode().Perm(), err)
	}

	if fi, err := os.Stat(filepath.Join(dest, "classes.nib")); err != nil || !fi.ModTime().Equal(mtime) {
		t.Errorf("classes.nib mtime = %v (err %v), want %v", fi.ModTime(), err, mtime)
	}
}

func TestPackageCreateRollsBackOnFailure(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	bundle := writeBundle(t, nibFiles)
	unreadable := filepath.Join(bundle, "keyedobjects.nib")

	if err := os.Chmod(unreadable, 0); err != nil {
		t.Fatal(err)
	}

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{
			"parentID": "root", "name": "MainMenu.nib", "type": "d",
			"contentPath": bundle, "packageType": nibType,
		},
	}, CodeOpFailed)

	// No half-imported leftover: the retry must not hit already-exists.
	if err := os.Chmod(unreadable, 0o644); err != nil {
		t.Fatal(err)
	}

	it := createPackageItem(t, m, handle, bundle)
	sameTree(t, materialize(t, m, handle, it.ID), wantTree(nibFiles))
}

func TestPackageDeleteIsRecursive(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	it := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	// fileproviderd deletes a package as one item, never asking for recursion.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": it.ID},
	})

	if _, ok := enumerate(t, m, handle, "root")["MainMenu.nib"]; ok {
		t.Error("package still listed after delete")
	}
}
