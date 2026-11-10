package store

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// prompts/153: Rename keeps invariant I2 (no cycles, every item reaches the
// root). A move under the item itself or one of its descendants, under a
// file, or under a deleted directory is refused with ErrInvalidMove, and
// nothing changes.
func TestRenameRefusesInvalidMoves(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	now := time.Now()

	a, err := s.CreateDir(RootID, "a", 0o755, now)
	if err != nil {
		t.Fatal(err)
	}

	b, err := s.CreateDir(a, "b", 0o755, now)
	if err != nil {
		t.Fatal(err)
	}

	c, err := s.CreateDir(b, "c", 0o755, now)
	if err != nil {
		t.Fatal(err)
	}

	file, err := s.CreateFile(RootID, "f.txt", strings.NewReader("f"), 0o644, now)
	if err != nil {
		t.Fatal(err)
	}

	// A base-backed directory, deleted: a tombstone record stays.
	gone, err := s.Register(RootID, []byte(`{"name":"gone","type":"d","obj":"kgone"}`))
	if err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(gone, false); err != nil {
		t.Fatal(err)
	}

	mover, err := s.CreateFile(RootID, "mover.txt", strings.NewReader("m"), 0o644, now)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, item, parent string
	}{
		{"under its child", a, b},
		{"under its grandchild", a, c},
		{"under itself", a, a},
		{"under a file", mover, file},
		{"under a deleted directory", mover, gone},
	} {
		err := s.Rename(tc.item, tc.parent, "x")
		if !errors.Is(err, ErrInvalidMove) {
			t.Errorf("%s: Rename = %v, want ErrInvalidMove", tc.name, err)
		}
	}

	for id, want := range map[string][2]string{a: {RootID, "a"}, b: {a, "b"}, mover: {RootID, "mover.txt"}} {
		rec, _ := s.Get(id)
		if rec.ParentID != want[0] || rec.Name != want[1] {
			t.Errorf("%s now (%q,%q), want (%q,%q)", id, rec.ParentID, rec.Name, want[0], want[1])
		}
	}
}

func TestDeleteRootIsErrDeleteRoot(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if err := s.Delete(RootID, true); !errors.Is(err, ErrDeleteRoot) {
		t.Errorf("Delete(root) = %v, want ErrDeleteRoot", err)
	}
}

// prompts/158, decision 23: a rename onto a name held by another live item
// parks that item under a hidden temporary name in the same directory. Its
// own later rename gives it its real name and ends the parking.
func TestRenameParkingMovesOccupantAway(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	a, err := s.Register(RootID, []byte(`{"name":"swapA.txt","type":"f","size":2,"obj":"kaaaa"}`))
	if err != nil {
		t.Fatal(err)
	}

	b, err := s.Register(RootID, []byte(`{"name":"swapB.txt","type":"f","size":3,"obj":"kbbbb"}`))
	if err != nil {
		t.Fatal(err)
	}

	parked, err := s.RenameParking(a, RootID, "swapB.txt")
	if err != nil {
		t.Fatalf("RenameParking: %v", err)
	}

	if parked != b {
		t.Fatalf("parked %q, want %q", parked, b)
	}

	rb, _ := s.Get(b)
	if rb.ParkedFrom != "swapB.txt" || !strings.HasPrefix(rb.Name, ParkedNamePrefix) || rb.ParentID != RootID {
		t.Errorf("b = (%q,%q) parkedFrom=%q, want a %q name under root, parked from swapB.txt", rb.ParentID, rb.Name, rb.ParkedFrom, ParkedNamePrefix)
	}

	if id, _ := s.ChildID(RootID, "swapB.txt"); id != a {
		t.Errorf("swapB.txt = %q, want %q", id, a)
	}

	if id, _ := s.ChildID(RootID, rb.Name); id != b {
		t.Errorf("%s = %q, want %q", rb.Name, id, b)
	}

	if got := s.ParkedRecords(); len(got) != 1 || got[0].ID != b {
		t.Errorf("ParkedRecords = %v, want [%s]", got, b)
	}

	// b's own rename: no collision now, and the parking ends.
	if p, err := s.RenameParking(b, RootID, "swapA.txt"); err != nil || p != "" {
		t.Fatalf("RenameParking(b) = %q, %v; want no parking", p, err)
	}

	rb, _ = s.Get(b)
	if rb.ParkedFrom != "" || rb.Name != "swapA.txt" {
		t.Errorf("b = %q parkedFrom=%q, want swapA.txt, not parked", rb.Name, rb.ParkedFrom)
	}

	if got := s.ParkedRecords(); len(got) != 0 {
		t.Errorf("ParkedRecords = %v, want none", got)
	}

	// Plain Rename still refuses a held name.
	if err := s.Rename(a, RootID, "swapA.txt"); !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Rename onto a held name = %v, want ErrAlreadyExists", err)
	}
}

// UnparkAll ends every parking and returns the items, under their temporary
// names, for the commit to report (decision 23).
func TestUnparkAll(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	x, _ := s.CreateFile(RootID, "x", strings.NewReader("x"), 0o644, time.Now())
	y, _ := s.CreateFile(RootID, "y", strings.NewReader("y"), 0o644, time.Now())

	if _, err := s.RenameParking(x, RootID, "y"); err != nil {
		t.Fatal(err)
	}

	// Survives a reopen: the parking is in the record.
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	s = openStore(t, dir)
	defer s.Close() //nolint:errcheck

	got := s.UnparkAll()
	if len(got) != 1 || got[0].ID != y || got[0].ParkedFrom != "y" || !strings.HasPrefix(got[0].Name, ParkedNamePrefix) {
		t.Fatalf("UnparkAll = %+v, want y under a parked name", got)
	}

	if rec, _ := s.Get(y); rec.ParkedFrom != "" || rec.Name != got[0].Name {
		t.Errorf("y after UnparkAll = %q parkedFrom=%q, want %q, not parked", rec.Name, rec.ParkedFrom, got[0].Name)
	}

	if again := s.UnparkAll(); len(again) != 0 {
		t.Errorf("second UnparkAll = %v, want none", again)
	}
}
