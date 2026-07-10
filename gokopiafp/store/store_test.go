package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const rootJSON = `{"name":"source","type":"d","mode":"0755","obj":"kdeadbeef"}` + "\n"

func openStore(t *testing.T, dir string) *Store {
	t.Helper()

	s, err := Open(dir, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	return s
}

func hydrated(t *testing.T, dir string) *Store {
	t.Helper()

	s := openStore(t, dir)

	if err := s.Hydrate([]byte(rootJSON), "manifest-1"); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	return s
}

func TestPersistenceRoundTrip(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	fileJSON := `{"name":"a.txt","type":"f","size":3,"obj":"kaaaa"}`

	id, err := s.Register(RootID, []byte(fileJSON))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	// registering the same (parent, name) is idempotent
	id2, err := s.Register(RootID, []byte(fileJSON))
	if err != nil || id2 != id {
		t.Fatalf("re-Register = %q, %v; want %q", id2, err, id)
	}

	if err := s.UpdateContent(id, strings.NewReader("new content"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	dirID, err := s.CreateDir(RootID, "newdir", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}

	newFileID, err := s.CreateFile(dirID, "hello.txt", strings.NewReader("hi"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// reopen: full state must round-trip through bbolt
	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	rec, ok := s2.Get(id)
	if !ok || !rec.Dirty || rec.Size != int64(len("new content")) {
		t.Errorf("reloaded record = %+v, ok=%v; want dirty size=%d", rec, ok, len("new content"))
	}

	content, err := os.ReadFile(s2.ContentPath(&rec))
	if err != nil || string(content) != "new content" {
		t.Errorf("delta content = %q, %v", content, err)
	}

	if gotID, ok := s2.ChildID(dirID, "hello.txt"); !ok || gotID != newFileID {
		t.Errorf("ChildID(newdir, hello.txt) = %q, %v; want %q", gotID, ok, newFileID)
	}

	if got := s2.GetMeta("baseManifest"); got != "manifest-1" {
		t.Errorf("baseManifest = %q, want manifest-1", got)
	}
}

func TestRenameMasksBaseLocation(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := s.Rename(id, RootID, "b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	if _, ok := s.ChildID(RootID, "a.txt"); ok {
		t.Error("old name still resolves")
	}

	if gotID, ok := s.ChildID(RootID, "b.txt"); !ok || gotID != id {
		t.Errorf("new name resolves to %q, %v; want %q", gotID, ok, id)
	}

	if ts := s.TombstonesUnder(RootID); !ts["a.txt"] {
		t.Errorf("no tombstone masking a.txt: %v", ts)
	}

	rec, _ := s.Get(id)
	if !rec.Modified() {
		t.Error("renamed record not Modified()")
	}
}

func TestDeleteSemantics(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	// base-backed → tombstone
	baseID, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := s.Delete(baseID); err != nil {
		t.Fatalf("Delete(base): %v", err)
	}

	if _, ok := s.ChildID(RootID, "a.txt"); ok {
		t.Error("deleted base item still resolves")
	}

	if ts := s.TombstonesUnder(RootID); !ts["a.txt"] {
		t.Error("no tombstone for deleted base item")
	}

	// locally created → record disappears entirely
	localID, err := s.CreateFile(RootID, "local.txt", strings.NewReader("x"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	localRec, _ := s.Get(localID)
	contentPath := s.ContentPath(&localRec)

	if err := s.Delete(localID); err != nil {
		t.Fatalf("Delete(local): %v", err)
	}

	if _, ok := s.Get(localID); ok {
		t.Error("deleted local record still present")
	}

	if _, err := os.Stat(contentPath); !os.IsNotExist(err) {
		t.Errorf("delta content not removed: %v", err)
	}
}

// TestKillAndReconcile simulates the §5.1 crash window: content reaches the
// delta area but the KV drain never runs. On reopen, the reconcile pass must
// re-mark the item dirty.
func TestKillAndReconcile(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	id, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	s.Flush() // record + root are persisted; the crash window starts now
	s.DisableDrainForTesting()

	if err := s.UpdateContent(id, strings.NewReader("crash content"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	if err := s.CloseAbruptlyForTesting(); err != nil {
		t.Fatalf("CloseAbruptly: %v", err)
	}

	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	rec, ok := s2.Get(id)
	if !ok {
		t.Fatal("record lost")
	}

	if !rec.Dirty {
		t.Fatal("reconcile did not re-mark the item dirty")
	}

	content, err := os.ReadFile(s2.ContentPath(&rec))
	if err != nil || string(content) != "crash content" {
		t.Errorf("reconciled content = %q, %v", content, err)
	}
}

// TestReconcileKeepsNewestGeneration: two generations survive a crash; the
// newer one wins and the older is cleaned up.
func TestReconcileKeepsNewestGeneration(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	id, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	s.Flush()
	s.DisableDrainForTesting()

	if err := s.UpdateContent(id, strings.NewReader("gen one"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	// UpdateContent removes the superseded generation file, so plant one
	// manually to simulate a crash mid-cleanup.
	stale := filepath.Join(dir, "delta", contentName(id, 0))
	if err := os.WriteFile(stale, []byte("gen zero"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := s.CloseAbruptlyForTesting(); err != nil {
		t.Fatal(err)
	}

	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	rec, _ := s2.Get(id)

	content, err := os.ReadFile(s2.ContentPath(&rec))
	if err != nil || string(content) != "gen one" {
		t.Errorf("content = %q, %v; want gen one", content, err)
	}

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Errorf("superseded generation not cleaned up: %v", err)
	}
}
