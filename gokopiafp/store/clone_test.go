package store

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// sparseSource makes a file of size bytes that is one hole but for head at
// its start, mode 0644, with a quarantine-like xattr: what FileProvider's
// staged contents of a VM disk image look like (prompts/181).
func sparseSource(t *testing.T, size int64, head []byte) *os.File {
	t.Helper()

	p := filepath.Join(t.TempDir(), "staged")

	if err := os.WriteFile(p, head, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(p, size); err != nil {
		t.Fatal(err)
	}

	if err := unix.Setxattr(p, "com.apple.quarantine", []byte("0081;test"), 0); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { f.Close() })

	return f
}

func allocated(t *testing.T, p string) int64 {
	t.Helper()

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	return fi.Sys().(*syscall.Stat_t).Blocks * 512
}

// checkDelta checks that item id's delta content is size bytes starting
// with head, mode 0600, with no xattrs but the kernel's provenance tag.
func checkDelta(t *testing.T, s *Store, id string, size int64, head []byte) string {
	t.Helper()

	rec, ok := s.Get(id)
	if !ok {
		t.Fatalf("no record %q", id)
	}

	if rec.Size != size {
		t.Fatalf("record size = %d, want %d", rec.Size, size)
	}

	p := s.ContentPath(&rec)

	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}

	if fi.Size() != size || fi.Mode().Perm() != 0o600 {
		t.Fatalf("delta file size %d mode %v, want %d 0600", fi.Size(), fi.Mode().Perm(), size)
	}

	buf := make([]byte, 1024)

	n, err := unix.Llistxattr(p, buf)
	if err != nil {
		t.Fatal(err)
	}

	for _, x := range bytes.Split(buf[:n], []byte{0}) {
		if len(x) > 0 && string(x) != provenanceXattr {
			t.Fatalf("delta file has xattr %q; want none but %s", x, provenanceXattr)
		}
	}

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	got := make([]byte, len(head))
	if _, err := io.ReadFull(f, got); err != nil || !bytes.Equal(got, head) {
		t.Fatalf("delta content starts %q, %v; want %q", got, err, head)
	}

	return p
}

// A modify whose contents are a file is cloned, not copied: a 1 GB image
// that is mostly holes takes no more space in the delta area than its data
// (prompts/181). A copy would write the holes out as zeros.
func TestUpdateContentFromFileClones(t *testing.T) {
	s := hydrated(t, t.TempDir())

	id, err := s.CreateFile(RootID, "disk.img", bytes.NewReader([]byte("old")), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	const size = 1 << 30

	head := []byte("new disk image")
	src := sparseSource(t, size, head)

	if err := s.UpdateContent(id, src, time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	p := checkDelta(t, s, id, size, head)

	if a := allocated(t, p); a > 16<<20 {
		t.Fatalf("delta file allocates %d bytes: copied, not cloned", a)
	}

	// The clone is independent of the staged file the caller removes.
	if err := os.Remove(src.Name()); err != nil {
		t.Fatal(err)
	}

	checkDelta(t, s, id, size, head)
}

// CreateFile clones the same way (it is what a package import uses).
func TestCreateFileFromFileClones(t *testing.T) {
	s := hydrated(t, t.TempDir())

	head := []byte("member")
	src := sparseSource(t, 256<<20, head)

	id, err := s.CreateFile(RootID, "disk.img", src, 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	p := checkDelta(t, s, id, 256<<20, head)

	if a := allocated(t, p); a > 16<<20 {
		t.Fatalf("delta file allocates %d bytes: copied, not cloned", a)
	}
}

// A file not at its start is copied from where it is, as before.
func TestUpdateContentFromFileAtOffsetCopies(t *testing.T) {
	s := hydrated(t, t.TempDir())

	id, err := s.CreateFile(RootID, "a.txt", bytes.NewReader([]byte("old")), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	p := filepath.Join(t.TempDir(), "staged")
	if err := os.WriteFile(p, []byte("skip:rest"), 0o644); err != nil {
		t.Fatal(err)
	}

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if _, err := f.Seek(5, io.SeekStart); err != nil {
		t.Fatal(err)
	}

	if err := s.UpdateContent(id, f, time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	checkDelta(t, s, id, 4, []byte("rest"))
}

// A modify rewrites the content each time; every generation clones fresh
// and the previous one goes.
func TestUpdateContentFromFileRepeated(t *testing.T) {
	s := hydrated(t, t.TempDir())

	id, err := s.CreateFile(RootID, "disk.img", bytes.NewReader([]byte("old")), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	var prev string

	for i, h := range []string{"one", "two", "three"} {
		src := sparseSource(t, 64<<20, []byte(h))

		if err := s.UpdateContent(id, src, time.Now()); err != nil {
			t.Fatalf("UpdateContent %d: %v", i, err)
		}

		p := checkDelta(t, s, id, 64<<20, []byte(h))

		if prev != "" {
			if _, err := os.Stat(prev); !os.IsNotExist(err) {
				t.Fatalf("previous generation %s still there: %v", prev, err)
			}
		}

		prev = p
	}
}

// The sandboxed writer can't remove com.apple.quarantine from the clone
// (EPERM, host 2026-11-27, prompts/181). The write must still succeed, as a
// clone: the record, not the delta file, carries the item's xattrs.
func TestUpdateContentCloneKeepsXattrItCannotRemove(t *testing.T) {
	orig := removeXattr
	t.Cleanup(func() { removeXattr = orig })

	removeXattr = func(p, n string) error {
		if n == "com.apple.quarantine" {
			return unix.EPERM
		}

		return orig(p, n)
	}

	s := hydrated(t, t.TempDir())

	id, err := s.CreateFile(RootID, "disk.img", bytes.NewReader([]byte("old")), 0o644, time.Now())
	if err != nil {
		t.Fatal(err)
	}

	head := []byte("quarantined")
	if err := s.UpdateContent(id, sparseSource(t, 64<<20, head), time.Now()); err != nil {
		t.Fatalf("UpdateContent with an unremovable quarantine xattr: %v", err)
	}

	rec, _ := s.Get(id)
	p := s.ContentPath(&rec)

	if a := allocated(t, p); a > 16<<20 {
		t.Fatalf("delta file allocates %d bytes: fell back to a copy", a)
	}

	if rec.Size != 64<<20 {
		t.Fatalf("record size %d", rec.Size)
	}
}
