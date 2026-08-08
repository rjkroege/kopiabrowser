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

// TestMarkEnumeratedRoundTripsThroughReopen is the persistence half of
// documents/kopia-repo-backed-index.md: EnumeratedObjectID must survive a Close/Open
// cycle like every other Record field, since it's what lets a reopened
// domain skip a repo ReadDir on the very first post-restart dir.enumerate of
// an already-fully-listed directory.
func TestMarkEnumeratedRoundTripsThroughReopen(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	dirID, err := s.Register(RootID, []byte(`{"name":"docs","type":"d","obj":"kdocs001"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if got, _ := s.Get(dirID); got.EnumeratedObjectID != "" {
		t.Fatalf("fresh record EnumeratedObjectID = %q, want empty", got.EnumeratedObjectID)
	}

	if err := s.MarkEnumerated(dirID, "kdocs001"); err != nil {
		t.Fatalf("MarkEnumerated: %v", err)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	rec, ok := s2.Get(dirID)
	if !ok || rec.EnumeratedObjectID != "kdocs001" {
		t.Errorf("reloaded EnumeratedObjectID = %q, ok=%v; want %q", rec.EnumeratedObjectID, ok, "kdocs001")
	}

	if rec.Modified() {
		t.Errorf("MarkEnumerated made a clean record Modified(): %+v", rec)
	}

	// MarkEnumerated on an unknown/forgotten itemID is a no-op, not an error —
	// a concurrent Forget racing an in-flight dir.enumerate/Rebase is possible.
	if err := s2.MarkEnumerated("no-such-id", "kwhatever"); err != nil {
		t.Errorf("MarkEnumerated on unknown itemID = %v, want nil (no-op)", err)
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

// TestOpenRejectsNonDirectoryPath verifies Open's error handling when the
// target directory can't be created (MkdirAll fails because a path component
// is a regular file, not a directory).
func TestOpenRejectsNonDirectoryPath(t *testing.T) {
	parent := t.TempDir()
	blocker := filepath.Join(parent, "blocker")

	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(filepath.Join(blocker, "store"), nil); err == nil {
		t.Fatal("Open over a non-directory path succeeded; want error")
	}
}

// TestOpenRejectsBboltPathConflict verifies Open's error handling when the
// bbolt database path is itself unusable (a directory sitting where the
// store.bbolt file needs to go).
func TestOpenRejectsBboltPathConflict(t *testing.T) {
	dir := t.TempDir()

	if err := os.MkdirAll(filepath.Join(dir, "store.bbolt"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := Open(dir, nil); err == nil {
		t.Fatal("Open with a directory at the bbolt path succeeded; want error")
	}
}

// TestChildrenOfMergesPendingAndPersisted verifies childrenOfLocked/ChildrenOf
// merge bbolt-persisted children with the unflushed pending overlay, exclude
// tombstones, and return results sorted by name — both while the overlay is
// live and after a reopen forces the pure-bbolt path.
func TestChildrenOfMergesPendingAndPersisted(t *testing.T) {
	dir := t.TempDir()
	s := hydrated(t, dir)

	aID, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register a.txt: %v", err)
	}

	if _, err := s.Register(RootID, []byte(`{"name":"b.txt","type":"f","obj":"kbbbb"}`)); err != nil {
		t.Fatalf("Register b.txt: %v", err)
	}

	// Flush so a.txt/b.txt live only in bbolt; c.txt stays in the pending
	// overlay, exercising the merge of both sources.
	s.Flush()

	if _, err := s.CreateFile(RootID, "c.txt", strings.NewReader("c"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile c.txt: %v", err)
	}

	got := s.ChildrenOf(RootID)
	if names := recordNames(got); !equalStrings(names, []string{"a.txt", "b.txt", "c.txt"}) {
		t.Fatalf("ChildrenOf = %v, want [a.txt b.txt c.txt]", names)
	}

	// Deleting a.txt plants a pending tombstone; ChildrenOf must exclude it
	// even though the persisted children index still has the old entry.
	if err := s.Delete(aID); err != nil {
		t.Fatalf("Delete a.txt: %v", err)
	}

	got = s.ChildrenOf(RootID)
	if names := recordNames(got); !equalStrings(names, []string{"b.txt", "c.txt"}) {
		t.Fatalf("ChildrenOf after delete = %v, want [b.txt c.txt]", names)
	}

	if err := s.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	// Reopen: everything is now bbolt-persisted (no pending overlay), so this
	// exercises childrenOfLocked with an empty overlay loop.
	s2 := openStore(t, dir)
	defer s2.Close() //nolint:errcheck

	got = s2.ChildrenOf(RootID)
	if names := recordNames(got); !equalStrings(names, []string{"b.txt", "c.txt"}) {
		t.Fatalf("reloaded ChildrenOf = %v, want [b.txt c.txt]", names)
	}
}

// TestDeleteRejectsItemWithChildren exercises the childrenOfLocked-backed
// guard in Delete: a directory with a registered child can't be deleted.
func TestDeleteRejectsItemWithChildren(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	dirID, err := s.CreateDir(RootID, "d", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}

	if _, err := s.CreateFile(dirID, "child.txt", strings.NewReader("x"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if err := s.Delete(dirID); err == nil {
		t.Fatal("Delete of a directory with children succeeded; want error")
	}
}

func recordNames(recs []Record) []string {
	out := make([]string, len(recs))
	for i, r := range recs {
		out[i] = r.Name
	}

	return out
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// TestAdvanceBase verifies AdvanceBase replaces a clean record's base DirEntry
// in place (keeping it clean when placement still matches) and reports a
// clear error for an unknown item.
func TestAdvanceBase(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kold"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	newBase := []byte(`{"name":"a.txt","type":"f","obj":"knew"}`)
	if err := s.AdvanceBase(id, newBase); err != nil {
		t.Fatalf("AdvanceBase: %v", err)
	}

	rec, ok := s.Get(id)
	if !ok {
		t.Fatal("record vanished after AdvanceBase")
	}

	if string(rec.Base) != string(newBase) {
		t.Errorf("Base = %s, want %s", rec.Base, newBase)
	}

	if rec.BaseParentID != rec.ParentID {
		t.Errorf("BaseParentID = %q, want %q (ParentID)", rec.BaseParentID, rec.ParentID)
	}

	if rec.Modified() {
		t.Error("record with advanced base at the same placement reports Modified()")
	}

	if s.DirtyCount() != 0 {
		t.Errorf("DirtyCount = %d, want 0", s.DirtyCount())
	}

	if err := s.AdvanceBase("no-such-item", newBase); err == nil {
		t.Fatal("AdvanceBase on an unknown item succeeded; want error")
	}
}

// TestForget verifies Forget removes the record and its child-index entry,
// releases any delta content on disk, and is a silent no-op for an unknown
// item (Rebase relies on this to forget a subtree bottom-up without special
// casing already-gone entries).
func TestForget(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	// Clean, base-backed record with no delta content.
	cleanID, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := s.Forget(cleanID); err != nil {
		t.Fatalf("Forget(clean): %v", err)
	}

	if _, ok := s.Get(cleanID); ok {
		t.Error("record still present after Forget")
	}

	if _, ok := s.ChildID(RootID, "a.txt"); ok {
		t.Error("child index entry still resolves after Forget")
	}

	// Dirty record with delta content: Forget must release the file too.
	dirtyID, err := s.CreateFile(RootID, "b.txt", strings.NewReader("content"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	rec, _ := s.Get(dirtyID)
	contentPath := s.ContentPath(&rec)

	if _, err := os.Stat(contentPath); err != nil {
		t.Fatalf("delta content missing before Forget: %v", err)
	}

	if err := s.Forget(dirtyID); err != nil {
		t.Fatalf("Forget(dirty): %v", err)
	}

	if _, err := os.Stat(contentPath); !os.IsNotExist(err) {
		t.Errorf("delta content not released by Forget: %v", err)
	}

	if _, ok := s.ChildID(RootID, "b.txt"); ok {
		t.Error("child index entry still resolves after Forget")
	}

	// Unknown item: no error, no panic.
	if err := s.Forget("no-such-item"); err != nil {
		t.Errorf("Forget(unknown) = %v, want nil", err)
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
