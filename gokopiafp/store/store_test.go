package store

import (
	"encoding/json"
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

// TestCommitSnapshotReleasesDeltaOutsideLock verifies that a completed snapshot
// unlinks the released delta content (design §5.2 moves this out of the store
// lock), and that a leftover delta file surviving a crash before the unlink is
// dropped by reconcile rather than resurrected as a dirty edit.
func TestCommitSnapshotReleasesDeltaOutsideLock(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	id, err := s.CreateFile(RootID, "a.txt", strings.NewReader("content"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	rec, _ := s.Get(id)
	deltaPath := s.ContentPath(&rec)
	if _, err := os.Stat(deltaPath); err != nil {
		t.Fatalf("delta content missing before commit: %v", err)
	}

	// Simulate a completed snapshot: the item goes clean against a fresh base.
	base := json.RawMessage(`{"name":"a.txt","type":"f","size":7,"obj":"kbbbb"}`)
	captured := map[string]uint64{id: rec.Generation}
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, captured, "manifest-2"); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	// The released delta content is unlinked (now outside the lock).
	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Fatalf("CommitSnapshot did not release delta content: %v", err)
	}

	if rec2, _ := s.Get(id); rec2.Dirty || rec2.ContentFile != "" {
		t.Fatalf("committed record still dirty: %+v", rec2)
	}

	// Re-plant the leftover to model a crash between the metadata update and the
	// unlink. On reopen, reconcile must drop it, leaving the record clean.
	if err := os.WriteFile(deltaPath, []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	rec3, ok := s2.Get(id)
	if !ok {
		t.Fatal("record lost across reopen")
	}
	if rec3.Dirty {
		t.Errorf("committed item resurrected as dirty by reconcile: %+v", rec3)
	}
	if _, err := os.Stat(deltaPath); !os.IsNotExist(err) {
		t.Errorf("reconcile did not clean up the committed leftover: %v", err)
	}
}

// TestCommitSnapshotKeepsItemEditedDuringUpload verifies that an item edited
// locally while its snapshot was uploading (current generation newer than the
// captured one) is kept dirty rather than marked clean, so the newer content is
// not discarded (perf-improvement #3).
func TestCommitSnapshotKeepsItemEditedDuringUpload(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	id, err := s.CreateFile(RootID, "a.txt", strings.NewReader("gen one"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	rec0, _ := s.Get(id)
	capturedGen := rec0.Generation // the generation the snapshot froze

	// Edit again — models the local mutation that lands while the upload runs.
	if err := s.UpdateContent(id, strings.NewReader("gen two, newer"), time.Now()); err != nil {
		t.Fatalf("UpdateContent: %v", err)
	}

	newerPath := s.ContentPath(func() *Record { r, _ := s.Get(id); return &r }())

	// Commit the snapshot that captured only the older generation.
	base := json.RawMessage(`{"name":"a.txt","type":"f","size":7,"obj":"kgenone"}`)
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, map[string]uint64{id: capturedGen}, "manifest-2"); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	rec, _ := s.Get(id)
	if !rec.Dirty {
		t.Fatal("item edited during upload was marked clean; its newer content would be lost")
	}
	if rec.Generation <= capturedGen {
		t.Errorf("generation = %d, want newer than captured %d", rec.Generation, capturedGen)
	}
	if s.DirtyCount() == 0 {
		t.Error("item left the modified set; newer content would not be re-snapshotted")
	}
	if _, err := os.Stat(newerPath); err != nil {
		t.Errorf("newer delta generation was deleted by the snapshot: %v", err)
	}

	// The next snapshot captures the newer generation and cleans it.
	base2 := json.RawMessage(`{"name":"a.txt","type":"f","size":14,"obj":"kgentwo"}`)
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base2}, map[string]uint64{id: rec.Generation}, "manifest-3"); err != nil {
		t.Fatalf("second CommitSnapshot: %v", err)
	}

	rec2, _ := s.Get(id)
	if rec2.Dirty || s.DirtyCount() != 0 {
		t.Errorf("item still dirty after capturing its newest generation: dirty=%v count=%d", rec2.Dirty, s.DirtyCount())
	}
	if _, err := os.Stat(newerPath); !os.IsNotExist(err) {
		t.Errorf("committed delta not released: %v", err)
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
