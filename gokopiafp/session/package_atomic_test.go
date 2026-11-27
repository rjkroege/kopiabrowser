package session

// prompts/189: a package modify is all or nothing. A failed import leaves
// the package, and the next snapshot, as they were; a snapshot never sees a
// package mid-replace.

import (
	"errors"
	"path"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// snapshotTree flattens the snapshot tree under p (slash-separated, from the
// root of manifest manifestID) into rel-path → kind and size: "f <size>",
// "d", or "l" for a symlink.
func snapshotTree(t *testing.T, s *Session, manifestID, p string) map[string]string {
	t.Helper()

	info, err := s.repo.LoadManifestInfo(contextForTest(), manifestID)
	if err != nil {
		t.Fatal(err)
	}

	de := descendFixture(t, s, info.RootEntry, p)
	out := map[string]string{}

	var walk func(dirJSON []byte, rel string)

	walk = func(dirJSON []byte, rel string) {
		children, err := s.repo.ReadDir(contextForTest(), dirJSON)
		if err != nil {
			t.Fatalf("ReadDir %s: %v", rel, err)
		}

		for _, c := range children {
			d, err := gokopiafp.DecodeDirEntry(c)
			if err != nil {
				t.Fatal(err)
			}

			r := path.Join(rel, d.Name)

			switch d.Type {
			case snapshot.EntryTypeDirectory:
				out[r] = "d"
				walk(c, r)
			case snapshot.EntryTypeSymlink:
				out[r] = "l"
			default:
				out[r] = "f " + strconv.FormatInt(d.FileSize, 10)
			}
		}
	}

	if de.Type != snapshot.EntryTypeDirectory {
		t.Fatalf("%s is not a directory in %s", p, manifestID)
	}

	raw, err := gokopiafp.DescendVia(contextForTest(), s.repo, info.RootEntry, p)
	if err != nil {
		t.Fatal(err)
	}

	walk(raw, "")

	return out
}

// snapshotWant is what snapshotTree reports for a bundle writeBundle made
// from files.
func snapshotWant(files map[string]string) map[string]string {
	out := map[string]string{"current": "l"}

	for rel, content := range files {
		out[rel] = "f " + strconv.Itoa(len(content))

		if dir := path.Dir(rel); dir != "." {
			out[dir] = "d"
		}
	}

	return out
}

func sameMap(t *testing.T, what string, got, want map[string]string) {
	t.Helper()

	if len(got) != len(want) {
		t.Fatalf("%s: %d entries %v, want %d %v", what, len(got), got, len(want), want)
	}

	for k, v := range want {
		if got[k] != v {
			t.Fatalf("%s: %s = %q, want %q (all: %v)", what, k, got[k], v, got)
		}
	}
}

func noStagingLeft(t *testing.T, s *Session, pkgID string) {
	t.Helper()

	for _, kid := range s.st.ChildrenOf(pkgID) {
		if strings.HasPrefix(kid.Name, packageStagingPrefix) {
			t.Fatalf("staging directory %q left in the package", kid.Name)
		}
	}
}

var v2Files = map[string]string{
	"classes.nib":        "classes v2, longer\n",
	"info.nib":           "info v2, longer\n",
	"keyedobjects.nib":   "keyed objects v2, longer\n",
	"Resources/icon.txt": "nested v2, longer\n",
}

// A modify whose import fails at the first, a middle or the last entry
// leaves the package as it was: in the store (materialize), and in the
// snapshot another op's edit triggers next (the host's 2026-11-27 sequence).
// A retry that works then replaces it.
func TestPackageModifyFailingPartWayChangesNothing(t *testing.T) {
	for _, failAt := range []int{1, 3, 6} {
		t.Run("entry"+strconv.Itoa(failAt), func(t *testing.T) {
			m, handle, s := heldSession(t)

			pkg := createPackageItem(t, m, handle, writeBundle(t, nibFiles))
			snapshotNow(t, m, handle)

			n := 0
			importEntryHook = func(string) error {
				n++
				if n == failAt {
					return errors.New("injected import failure")
				}

				return nil
			}
			t.Cleanup(func() { importEntryHook = nil })

			bundle := writeBundle(t, v2Files)

			callExpectError(t, m, map[string]any{
				"op": "item.modify", "handle": handle,
				"args": map[string]any{"itemID": pkg.ID, "contentPath": bundle, "packageType": nibType},
			}, CodeOpFailed)

			if n < failAt {
				t.Fatalf("the import stopped after %d entries, before the injected failure at %d", n, failAt)
			}

			importEntryHook = nil

			noStagingLeft(t, s, pkg.ID)
			sameTree(t, materialize(t, m, handle, pkg.ID), wantTree(nibFiles))

			// Another item's edit commits the session, as on the host.
			call(t, m, map[string]any{
				"op": "item.create", "handle": handle,
				"args": map[string]any{"parentID": "root", "name": "other.txt", "type": "f", "contentPath": writeTemp(t, "x")},
			})
			id := snapshotNow(t, m, handle)
			sameMap(t, "snapshot after the failed modify", snapshotTree(t, s, id, "MainMenu.nib"), snapshotWant(nibFiles))

			// fileproviderd retries; this time it works.
			call(t, m, map[string]any{
				"op": "item.modify", "handle": handle,
				"args": map[string]any{"itemID": pkg.ID, "contentPath": bundle, "packageType": nibType},
			})
			noStagingLeft(t, s, pkg.ID)
			sameTree(t, materialize(t, m, handle, pkg.ID), wantTree(v2Files))

			id = snapshotNow(t, m, handle)
			sameMap(t, "snapshot after the retry", snapshotTree(t, s, id, "MainMenu.nib"), snapshotWant(v2Files))
		})
	}
}

// A snapshot that starts while a package is being replaced waits for the
// replace and records the whole new tree, never a cleared or half-filled
// package. Without the exclusion the overlay listed the package's children
// mid-replace.
func TestSnapshotDuringPackageReplaceSeesWholeTree(t *testing.T) {
	m, handle, s := heldSession(t)

	pkg := createPackageItem(t, m, handle, writeBundle(t, nibFiles))
	snapshotNow(t, m, handle)

	done := make(chan string, 1)

	afterPackageClearedHook = func() {
		afterPackageClearedHook = nil

		go func() { done <- snapshotNow(t, m, handle) }()

		// Give an unsynchronized snapshot time to finish inside the window;
		// a synchronized one waits for the modify instead.
		select {
		case id := <-done:
			done <- id
		case <-time.After(500 * time.Millisecond):
		}
	}
	t.Cleanup(func() { afterPackageClearedHook = nil })

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": pkg.ID, "contentPath": writeBundle(t, v2Files), "packageType": nibType},
	})

	var id string
	select {
	case id = <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("the snapshot started mid-replace never finished")
	}

	sameMap(t, "snapshot started mid-replace", snapshotTree(t, s, id, "MainMenu.nib"), snapshotWant(v2Files))
}
