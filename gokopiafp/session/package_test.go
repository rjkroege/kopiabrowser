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

	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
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

// TestPackageEnumerateListsNothing: fileproviderd knows a package as one item
// and may open an enumerator on it as a document (prompts/150). Listing it,
// or a directory inside it, must not hand fileproviderd the package's
// descendants (120 I2).
func TestPackageEnumerateListsNothing(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s, _ := m.session(handle)

	pkg := createPackageItem(t, m, handle, writeBundle(t, nibFiles))

	var inner string

	for _, kid := range s.st.ChildrenOf(pkg.ID) {
		if kid.Name == "Resources" {
			inner = kid.ID
		}
	}

	if inner == "" {
		t.Fatal("package has no Resources directory — fixture assumption broken")
	}

	for _, id := range []string{pkg.ID, inner} {
		if items := enumerateList(t, m, handle, id); items == nil || len(items) != 0 {
			t.Errorf("dir.enumerate %s = %+v, want an empty items list", id, items)
		}
	}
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

func getXattr(t *testing.T, p, name string) (string, bool) {
	t.Helper()

	buf := make([]byte, 256)

	n, err := unix.Lgetxattr(p, name, buf)
	if err != nil {
		return "", false
	}

	return string(buf[:n]), true
}

func setXattr(t *testing.T, p, name, value string) {
	t.Helper()

	if err := unix.Lsetxattr(p, name, []byte(value), 0); err != nil {
		t.Fatalf("setxattr %s on %s: %v", name, p, err)
	}
}

// prompts/112 Task 7 and prompts/110: a package's xattrs (its root's and its
// files') are imported, kept through a snapshot and written back by
// materialize; its mark rides in the snapshot as a private xattr, survives a
// whole-set replace from fileproviderd, never reaches fileproviderd or the
// disk, and makes the package a package again in a fresh store (a remount).
func TestPackageXattrsAndMarkSurviveSnapshotAndRemount(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	bundle := writeBundle(t, nibFiles)
	setXattr(t, bundle, "com.example.root", "r1")
	setXattr(t, filepath.Join(bundle, "classes.nib"), "com.example.kept", "k1")
	setXattr(t, filepath.Join(bundle, "info.nib"), "org.liqui.kopiabrowser.forged", "x")

	it := createPackageItem(t, m, handle, bundle)

	if _, ok := it.Xattrs[store.PackageTypeXattr]; ok {
		t.Errorf("create reports the private package mark to fileproviderd: %v", it.Xattrs)
	}

	if string(it.Xattrs["com.example.root"]) != "r1" {
		t.Errorf("create lost the bundle root's xattr: %v", it.Xattrs)
	}

	// fileproviderd replaces the whole set; the mark must survive it, and a
	// private name it claims must not get in.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": it.ID, "xattrs": map[string][]byte{
			"com.example.root":             []byte("r2"),
			"org.liqui.kopiabrowser.other": []byte("forged"),
		}},
	})

	rec, _ := s.st.Get(it.ID)
	if x := rec.EffectiveXattrs(); string(x[store.PackageTypeXattr]) != nibType || x["org.liqui.kopiabrowser.other"] != nil {
		t.Fatalf("after a whole-set replace: xattrs = %v", x)
	}

	s.doSnapshot("manual")

	root, _ := s.st.Get(store.RootID)

	pkgDE := descendFixture(t, s, root.Base, "MainMenu.nib")
	if pkgDE.Attributes == nil || string(pkgDE.Attributes.Xattrs[store.PackageTypeXattr]) != nibType {
		t.Fatalf("snapshot entry of the package has no mark: %+v", pkgDE.Attributes)
	}

	if de := descendFixture(t, s, root.Base, "MainMenu.nib/info.nib"); de.Attributes != nil && de.Attributes.Xattrs["org.liqui.kopiabrowser.forged"] != nil {
		t.Errorf("a private xattr from the bundle reached the snapshot: %+v", de.Attributes)
	}

	checkMaterialized := func(m *Manager, handle uint64, id string) {
		t.Helper()

		dest := materializeTo(t, m, handle, id)
		sameTree(t, readTree(t, dest), wantTree(nibFiles))

		if v, _ := getXattr(t, dest, "com.example.root"); v != "r2" {
			t.Errorf("materialized root com.example.root = %q, want r2", v)
		}

		if v, _ := getXattr(t, filepath.Join(dest, "classes.nib"), "com.example.kept"); v != "k1" {
			t.Errorf("materialized classes.nib com.example.kept = %q, want k1", v)
		}

		if _, ok := getXattr(t, dest, store.PackageTypeXattr); ok {
			t.Errorf("materialize wrote the private package mark to disk")
		}
	}

	checkMaterialized(m, handle, it.ID)

	// Remount: a fresh store on the same source faults the package in from
	// the snapshot.
	m2 := NewManager()
	res := call(t, m2, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": s.source, "stateDir": t.TempDir(),
		},
	})

	var opened struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(res, &opened); err != nil {
		t.Fatal(err)
	}

	var listing struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(call(t, m2, map[string]any{
		"op": "dir.enumerate", "handle": opened.Handle, "args": map[string]any{"itemID": store.RootID},
	}), &listing); err != nil {
		t.Fatal(err)
	}

	for _, c := range listing.Items {
		if c.Name != "MainMenu.nib" {
			continue
		}

		if c.PackageType != nibType {
			t.Fatalf("after a remount MainMenu.nib has packageType %q, want %q", c.PackageType, nibType)
		}

		if _, ok := c.Xattrs[store.PackageTypeXattr]; ok {
			t.Errorf("enumerate reports the private package mark: %v", c.Xattrs)
		}

		checkMaterialized(m2, opened.Handle, c.ID)

		return
	}

	t.Fatalf("MainMenu.nib missing after a remount: %+v", listing.Items)
}

// prompts/113: fileproviderd never reports BSD flags or birth time, so a
// package's are read from disk on import. They must reach the snapshot and
// come back when the package is materialized, also after a remount.
func TestPackageFlagsAndBirthTimeSurviveSnapshotAndRemount(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	bundle := writeBundle(t, nibFiles)
	classes, info := filepath.Join(bundle, "classes.nib"), filepath.Join(bundle, "info.nib")

	// On APFS, an mtime older than the birth time moves the birth time back.
	old := time.Date(2020, 1, 2, 3, 4, 0, 0, time.UTC)
	if err := os.Chtimes(classes, old, old); err != nil {
		t.Fatal(err)
	}

	if got := birthTime(t, classes); !got.Equal(old) {
		t.Skipf("this filesystem did not move the birth time back (got %v)", got)
	}

	// A later mtime keeps the old birth time, so restoring the mtime alone
	// can't bring it back.
	later := old.AddDate(2, 0, 0)
	if err := os.Chtimes(classes, later, later); err != nil {
		t.Fatal(err)
	}

	if err := unix.Chflags(info, unix.UF_HIDDEN); err != nil {
		t.Fatal(err)
	}

	it := createPackageItem(t, m, handle, bundle)
	s.doSnapshot("manual")

	root, _ := s.st.Get(store.RootID)

	if de := descendFixture(t, s, root.Base, "MainMenu.nib/info.nib"); de.Attributes == nil || de.Attributes.BSDFlags&unix.UF_HIDDEN == 0 {
		t.Errorf("snapshot lost info.nib's hidden flag: %+v", de.Attributes)
	}

	if de := descendFixture(t, s, root.Base, "MainMenu.nib/classes.nib"); de.Attributes == nil || !time.Unix(0, int64(de.Attributes.BirthTime)).Equal(old) {
		t.Errorf("snapshot lost classes.nib's birth time: %+v", de.Attributes)
	}

	check := func(m *Manager, handle uint64, id string) {
		t.Helper()

		dest := materializeTo(t, m, handle, id)

		if flags := statFlags(t, filepath.Join(dest, "info.nib")); flags&unix.UF_HIDDEN == 0 {
			t.Errorf("materialized info.nib flags = %#x, want hidden", flags)
		}

		if flags := statFlags(t, filepath.Join(dest, "keyedobjects.nib")); flags&unix.UF_HIDDEN != 0 {
			t.Errorf("materialized keyedobjects.nib is hidden too")
		}

		if got := birthTime(t, filepath.Join(dest, "classes.nib")); !got.Equal(old) {
			t.Errorf("materialized classes.nib birth time = %v, want %v", got, old)
		}
	}

	check(m, handle, it.ID)

	// Remount: a fresh store faults the package in from the snapshot alone.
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

	var listing struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(call(t, m2, map[string]any{
		"op": "dir.enumerate", "handle": opened.Handle, "args": map[string]any{"itemID": store.RootID},
	}), &listing); err != nil {
		t.Fatal(err)
	}

	for _, c := range listing.Items {
		if c.Name == "MainMenu.nib" {
			check(m2, opened.Handle, c.ID)
			return
		}
	}

	t.Fatalf("MainMenu.nib missing after a remount: %+v", listing.Items)
}

func statFlags(t *testing.T, p string) uint32 {
	t.Helper()

	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}

	return st.Flags
}

func birthTime(t *testing.T, p string) time.Time {
	t.Helper()

	var st unix.Stat_t
	if err := unix.Lstat(p, &st); err != nil {
		t.Fatal(err)
	}

	return time.Unix(st.Btim.Unix())
}
