package store

// prompts/148 (120 sub-prompt J, 121 items 1 and 10): what Delete tells its
// caller, so item.delete can answer fileproviderd the way
// NSFileProviderReplicatedExtension.h's deleteItem "Error cases" asks.

import (
	"errors"
	"sort"
	"strings"
	"testing"
	"time"
)

// An item the store doesn't know, or one already deleted (a tombstone), is
// ErrUnknownItem: "If the deletion targets an item that is unknown from the
// extension because that item may have already been deleted remotely, then
// the extension should report a success."
func TestDeleteUnknownItemIsErrUnknownItem(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if err := s.Delete("i-never-allocated", false); !errors.Is(err, ErrUnknownItem) {
		t.Errorf("Delete of an unknown ID = %v; want ErrUnknownItem", err)
	}

	// A base-backed record becomes a tombstone; deleting it again is unknown.
	baseID, err := s.Register(RootID, []byte(`{"name":"based.txt","type":"f","obj":"kbased"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := s.Delete(baseID, false); err != nil {
		t.Fatalf("first Delete: %v", err)
	}

	if err := s.Delete(baseID, false); !errors.Is(err, ErrUnknownItem) {
		t.Errorf("second Delete of a tombstoned record = %v; want ErrUnknownItem", err)
	}

	// A local-only record is removed outright; deleting it again is unknown.
	localID, err := s.CreateFile(RootID, "local.txt", strings.NewReader("x"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if err := s.Delete(localID, false); err != nil {
		t.Fatalf("first Delete: %v", err)
	}

	if err := s.Delete(localID, false); !errors.Is(err, ErrUnknownItem) {
		t.Errorf("second Delete of a removed record = %v; want ErrUnknownItem", err)
	}

	// The other rejections stay distinct.
	if err := s.Delete(RootID, false); err == nil || errors.Is(err, ErrUnknownItem) {
		t.Errorf("Delete of the root = %v; want a non-ErrUnknownItem error", err)
	}
}

// A recursive delete returns the descendants it purged, so the session can
// report them through the working set ("If the deletion is recursive the
// provider should take care of reporting the deletion of all the deleted
// items through the working set"). A package's descendants are not items to
// fileproviderd (design.md §5.2), so they are left out.
func TestDeletePurgedListsVisibleDescendants(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	dirID, err := s.CreateDir(RootID, "tree", 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	aID, err := s.CreateFile(dirID, "a.txt", strings.NewReader("a"), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	subID, err := s.CreateDir(dirID, "sub", 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	bID, err := s.CreateFile(subID, "b.txt", strings.NewReader("b"), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	pkgID, err := s.CreateDir(dirID, "UI.nib", 0o755, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if _, err := s.CreateFile(pkgID, "keyedobjects.nib", strings.NewReader("k"), 0o644, time.Now()); err != nil {
		t.Fatal(err)
	}

	if err := s.MarkPackage(pkgID, "com.apple.interfacebuilder.document", time.Now()); err != nil {
		t.Fatalf("MarkPackage: %v", err)
	}

	purged, err := s.DeletePurged(dirID, true)
	if err != nil {
		t.Fatalf("DeletePurged: %v", err)
	}

	sort.Strings(purged)

	want := []string{aID, bID, pkgID, subID}
	sort.Strings(want)

	if strings.Join(purged, ",") != strings.Join(want, ",") {
		t.Errorf("purged = %v; want %v (the visible descendants, not the package's children or the deleted item itself)", purged, want)
	}

	// A non-recursive delete of a childless item purges nothing.
	leafID, err := s.CreateFile(RootID, "leaf.txt", strings.NewReader("l"), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	if purged, err := s.DeletePurged(leafID, false); err != nil || len(purged) != 0 {
		t.Errorf("DeletePurged(leaf) = %v, %v; want nothing purged", purged, err)
	}
}
