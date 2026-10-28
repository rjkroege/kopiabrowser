package store

import (
	"encoding/json"
	"errors"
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

	if err := s.Hydrate([]byte(rootJSON), "", "manifest-1", time.Now()); err != nil {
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
// prompts/005-dir-enumerate-cache.md: EnumeratedObjectID must survive a Close/Open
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

// TestRenameTombstoneStopsCountingAsModifiedOnceCommitted answers a bug found
// live 2026-08-16 while verifying prompts/047: Rename's masking tombstone
// (Store.Rename, "ts := &Record{..., Tombstone: true}") is a freshly
// synthesized record that never gets a Base — unlike Delete's tombstone,
// which reuses an existing base-backed record. Modified() originally checked
// `rec.Dirty || rec.Base == nil` before the Tombstone/TombstoneManifest
// check, so a rename-masking tombstone's Base==nil short-circuited Modified()
// to always true, regardless of TombstoneManifest — it could never leave
// s.modified once confirmed, unlike a delete-created tombstone. Live impact:
// the same rename-tombstone kept reappearing in "modified going into upload"
// across six consecutive commits over 17+ minutes, and DirtyCount() could
// never reach 0 again for a domain with any historical rename. (Lineage
// protection itself — TombstoneManifest, bucketTombstones — was unaffected;
// this was purely a Modified()/DirtyCount() bug.)
func TestRenameTombstoneStopsCountingAsModifiedOnceCommitted(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Register(RootID, []byte(`{"name":"a.txt","type":"f","obj":"kaaaa"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	if err := s.Rename(id, RootID, "b.txt"); err != nil {
		t.Fatalf("Rename: %v", err)
	}

	manifestID, _, ok := s.TombstoneManifestFor(RootID, "a.txt")
	if !ok || manifestID != "" {
		t.Fatalf("TombstoneManifestFor before commit = (%q, %v), want (\"\", true) — pending, not yet captured", manifestID, ok)
	}

	if got := s.DirtyCount(); got != 2 { // the renamed record itself, plus its masking tombstone
		t.Fatalf("DirtyCount before commit = %d, want 2", got)
	}

	// Simulate a completed snapshot: only the renamed record itself gets a
	// fresh base (mirrors what commitSnapshotToStore actually does — a
	// tombstone is never added to updates).
	base := json.RawMessage(`{"name":"b.txt","type":"f","obj":"kaaaa"}`)
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, map[string]uint64{}, nil, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	manifestID, _, ok = s.TombstoneManifestFor(RootID, "a.txt")
	if !ok || manifestID != "manifest-2" {
		t.Fatalf("TombstoneManifestFor after commit = (%q, %v), want (\"manifest-2\", true)", manifestID, ok)
	}

	if got := s.DirtyCount(); got != 0 {
		t.Fatalf("DirtyCount after commit = %d, want 0 — the confirmed rename-tombstone must stop counting as modified", got)
	}

	// Lineage protection itself must survive: still masked, even though it no
	// longer counts as "modified" for upload/DirtyCount purposes.
	if ts := s.TombstonesUnder(RootID); !ts["a.txt"] {
		t.Error("a.txt no longer tombstoned after commit — lineage protection lost")
	}

	// A second, unrelated commit must not re-log this tombstone as modified.
	if err := s.CommitSnapshot(map[string]json.RawMessage{}, map[string]uint64{}, nil, "manifest-3", time.Now()); err != nil {
		t.Fatalf("second CommitSnapshot: %v", err)
	}

	if got := s.DirtyCount(); got != 0 {
		t.Fatalf("DirtyCount after a second, unrelated commit = %d, want 0 (still)", got)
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

	if err := s.Delete(baseID, false); err != nil {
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

	if err := s.Delete(localID, false); err != nil {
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
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, captured, nil, "manifest-2", time.Now()); err != nil {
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
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, map[string]uint64{id: capturedGen}, nil, "manifest-2", time.Now()); err != nil {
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
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base2}, map[string]uint64{id: rec.Generation}, nil, "manifest-3", time.Now()); err != nil {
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

// TestMarkCommitSkippedAndDirtyCountExcludingStuck pins the
// prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md
// circuit breaker: a record that keeps failing commit-time resolution
// ("not found among siblings") stays dirty and visible via the unfiltered
// DirtyCount/Get forever (never silently vanishes), but is excluded from
// DirtyCountExcludingStuck once it's been stuck longer than the caller's
// threshold — while a normal, not-yet-skipped dirty record is never
// excluded regardless of how the threshold/now are chosen.
func TestMarkCommitSkippedAndDirtyCountExcludingStuck(t *testing.T) {
	s := hydrated(t, t.TempDir())

	stuckID, err := s.CreateFile(RootID, "stuck.txt", strings.NewReader("rewritten forever"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile(stuck): %v", err)
	}

	normalID, err := s.CreateFile(RootID, "normal.txt", strings.NewReader("ordinary edit"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile(normal): %v", err)
	}

	if got := s.DirtyCount(); got != 2 {
		t.Fatalf("DirtyCount = %d before any skip; want 2", got)
	}

	const threshold = time.Hour

	now := time.Now()

	// Simulate commitSnapshotToStore's leaf-skip path: the same record fails
	// "not found among siblings" on repeated cycles. First skip sets
	// FirstCommitSkipAt; a later skip must NOT move it (it's the *first*
	// occurrence that anchors the stuck duration).
	firstSkipAt, ok := s.MarkCommitSkipped(stuckID, now)
	if !ok {
		t.Fatalf("MarkCommitSkipped: stuckID not found")
	}

	if !firstSkipAt.Equal(now) {
		t.Errorf("firstSkipAt = %v on first call; want %v", firstSkipAt, now)
	}

	repeatSkipAt, ok := s.MarkCommitSkipped(stuckID, now.Add(5*time.Minute))
	if !ok {
		t.Fatalf("MarkCommitSkipped (repeat): stuckID not found")
	}

	if !repeatSkipAt.Equal(firstSkipAt) {
		t.Errorf("repeat MarkCommitSkipped moved FirstCommitSkipAt to %v; want unchanged %v", repeatSkipAt, firstSkipAt)
	}

	// Unknown record: reported, not silently accepted.
	if _, ok := s.MarkCommitSkipped("no-such-item", now); ok {
		t.Error("MarkCommitSkipped on an unknown item should report ok=false")
	}

	// (a) Stays dirty and visible via the unfiltered view regardless of how
	// long it's been stuck or skipped.
	if rec, ok := s.Get(stuckID); !ok || !rec.Dirty {
		t.Errorf("stuck record should remain dirty and present: rec=%+v ok=%v", rec, ok)
	}

	if got := s.DirtyCount(); got != 2 {
		t.Errorf("DirtyCount (unfiltered) = %d; want 2 (both records still dirty)", got)
	}

	// Still within threshold: DirtyCountExcludingStuck must not exclude it yet.
	if got := s.DirtyCountExcludingStuck(threshold, now.Add(5*time.Minute)); got != 2 {
		t.Errorf("DirtyCountExcludingStuck (within threshold) = %d; want 2", got)
	}

	// (b) Once now is past FirstCommitSkipAt+threshold, the stuck record is
	// excluded — but the untouched normal record still counts.
	past := firstSkipAt.Add(threshold + time.Minute)
	if got := s.DirtyCountExcludingStuck(threshold, past); got != 1 {
		t.Errorf("DirtyCountExcludingStuck (past threshold) = %d; want 1 (only normalID)", got)
	}

	// (c) A record that has never skipped is never excluded, regardless of
	// how far in the future "now" is.
	farFuture := past.Add(24 * time.Hour)
	if got := s.DirtyCountExcludingStuck(threshold, farFuture); got != 1 {
		t.Errorf("DirtyCountExcludingStuck (far future) = %d; want 1 (normalID still counted)", got)
	}

	// Unfiltered DirtyCount/Get are untouched by any of the above — the
	// stuck record never silently vanishes from the store.
	if got := s.DirtyCount(); got != 2 {
		t.Errorf("DirtyCount (unfiltered, after exclusion checks) = %d; want 2", got)
	}

	// A successful commit (the record lands in updates) clears
	// FirstCommitSkipAt, letting it re-arm the circuit breaker fresh if it
	// ever gets stuck again later.
	base := json.RawMessage(`{"name":"stuck.txt","type":"f","size":18,"obj":"kstuckcommitted"}`)
	if err := s.CommitSnapshot(map[string]json.RawMessage{stuckID: base}, map[string]uint64{stuckID: 999}, nil, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	rec, _ := s.Get(stuckID)
	if !rec.FirstCommitSkipAt.IsZero() {
		t.Errorf("FirstCommitSkipAt = %v after a successful commit; want zero", rec.FirstCommitSkipAt)
	}

	// normalID was never marked skipped and is untouched by the commit above
	// (not in updates) — still dirty, never carried a FirstCommitSkipAt.
	if normalRec, ok := s.Get(normalID); !ok || !normalRec.Dirty || !normalRec.FirstCommitSkipAt.IsZero() {
		t.Errorf("normal record unexpectedly changed: rec=%+v ok=%v", normalRec, ok)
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
	if err := s.Delete(aID, false); err != nil {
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
// guard in Delete: a directory with a registered child can't be deleted
// without recursive:true.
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

	err = s.Delete(dirID, false)
	if err == nil {
		t.Fatal("Delete of a directory with children succeeded; want error")
	}

	if !errors.Is(err, ErrHasChildren) {
		t.Errorf("Delete error = %v, want one wrapping ErrHasChildren (session/ops.go keys its NSFileProviderError.directoryNotEmpty mapping off this)", err)
	}
}

// TestRenameRejectsNameCollisionWithErrAlreadyExists and the Create* tests
// below pin the sentinel identity, not just "an error happened": session/ops.go
// uses errors.Is against ErrAlreadyExists to choose CodeAlreadyExists over the
// generic CodeOpFailed, so a plain errors.Errorf here would silently fall back
// to the (buggy, non-retryable-treated-as-transient) default mapping.
func TestRenameRejectsNameCollisionWithErrAlreadyExists(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if _, err := s.CreateDir(RootID, "taken", 0o755, time.Now()); err != nil {
		t.Fatalf("CreateDir taken: %v", err)
	}

	moverID, err := s.CreateDir(RootID, "mover", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir mover: %v", err)
	}

	err = s.Rename(moverID, RootID, "taken")
	if err == nil {
		t.Fatal("Rename onto an occupied name succeeded; want error")
	}

	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Rename error = %v, want one wrapping ErrAlreadyExists", err)
	}
}

func TestCreateDirRejectsNameCollisionWithErrAlreadyExists(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if _, err := s.CreateDir(RootID, "dup", 0o755, time.Now()); err != nil {
		t.Fatalf("first CreateDir: %v", err)
	}

	_, err := s.CreateDir(RootID, "dup", 0o755, time.Now())
	if err == nil {
		t.Fatal("second CreateDir of the same name succeeded; want error")
	}

	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("CreateDir error = %v, want one wrapping ErrAlreadyExists", err)
	}
}

func TestCreateFileRejectsNameCollisionWithErrAlreadyExists(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if _, err := s.CreateFile(RootID, "dup.txt", strings.NewReader("a"), 0o644, time.Now()); err != nil {
		t.Fatalf("first CreateFile: %v", err)
	}

	_, err := s.CreateFile(RootID, "dup.txt", strings.NewReader("b"), 0o644, time.Now())
	if err == nil {
		t.Fatal("second CreateFile of the same name succeeded; want error")
	}

	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("CreateFile error = %v, want one wrapping ErrAlreadyExists", err)
	}
}

// TestDeleteRecursivePurgesRegisteredSubtree exercises the fileproviderd
// scenario behind the "pi-game-boy" incident: recursive:true must remove a
// directory that has registered clean, dirty, and nested-directory children
// — release their delta content, drop their records/child-index entries
// outright (no per-descendant tombstones), and plant exactly one tombstone
// for the deleted directory itself at its base placement.
func TestDeleteRecursivePurgesRegisteredSubtree(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	dirID, err := s.Register(RootID, []byte(`{"name":"d","type":"d","obj":"kdir"}`))
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	cleanID, err := s.Register(dirID, []byte(`{"name":"clean.txt","type":"f","obj":"kclean"}`))
	if err != nil {
		t.Fatalf("Register clean.txt: %v", err)
	}

	dirtyID, err := s.CreateFile(dirID, "dirty.txt", strings.NewReader("edited"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile dirty.txt: %v", err)
	}

	dirtyRec, _ := s.Get(dirtyID)
	dirtyContentPath := s.ContentPath(&dirtyRec)

	nestedID, err := s.CreateDir(dirID, "nested", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir nested: %v", err)
	}

	if _, err := s.CreateFile(nestedID, "grandchild.txt", strings.NewReader("g"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile grandchild.txt: %v", err)
	}

	if err := s.Delete(dirID, true); err != nil {
		t.Fatalf("recursive Delete: %v", err)
	}

	if _, ok := s.ChildID(RootID, "d"); ok {
		t.Error("deleted directory still resolves under its parent")
	}

	if ts := s.TombstonesUnder(RootID); !ts["d"] {
		t.Error("no tombstone masking the deleted directory")
	}

	for name, id := range map[string]string{"clean.txt": cleanID, "dirty.txt": dirtyID, "nested": nestedID} {
		if _, ok := s.Get(id); ok {
			t.Errorf("descendant %q record still present after recursive delete", name)
		}
	}

	if _, err := os.Stat(dirtyContentPath); !os.IsNotExist(err) {
		t.Errorf("dirty descendant's delta content not released: %v", err)
	}

	// Only one tombstone (for "d" itself) should exist — descendants are
	// purged outright, not individually tombstoned.
	if n := s.DirtyCount(); n != 1 {
		t.Errorf("modified-set size after recursive delete = %d, want 1 (just the tombstone)", n)
	}
}

// TestDeleteRecursiveOnLocalOnlyDirectory covers a directory that was never
// snapshotted at all (Base == nil): recursive delete must purge its
// registered children and then remove the directory's own record outright
// (no tombstone — there is no base entry to mask).
func TestDeleteRecursiveOnLocalOnlyDirectory(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	dirID, err := s.CreateDir(RootID, "local-dir", 0o755, time.Now())
	if err != nil {
		t.Fatalf("CreateDir: %v", err)
	}

	childID, err := s.CreateFile(dirID, "child.txt", strings.NewReader("x"), 0o644, time.Now())
	if err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if err := s.Delete(dirID, true); err != nil {
		t.Fatalf("recursive Delete: %v", err)
	}

	if _, ok := s.Get(dirID); ok {
		t.Error("local-only directory record still present after recursive delete")
	}

	if _, ok := s.Get(childID); ok {
		t.Error("child record still present after recursive delete")
	}

	if ts := s.TombstonesUnder(RootID); ts["local-dir"] {
		t.Error("local-only directory left a tombstone; it has no base entry to mask")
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

// TestGraftTracksAsModified is the store-level regression test for
// prompts/069: unlike Register (which lazily faults in an ALREADY-base child
// at exactly the placement it's registering, so BaseParentID==ParentID is
// correct), Graft places a DirEntry at a placement that was never part of
// this store's own base snapshot. The record must land Modified()==true — in
// the modified set and DirtyCount, so the next real snapshot actually
// captures it and cmd/actionaudit's diff-vs-log correlation doesn't report it
// UNEXPLAINED — while staying Dirty==false, so the uploader's
// HasDirEntryOrNil short-circuit still reuses the object by reference (no
// re-hash, no re-upload).
func TestGraftTracksAsModified(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Graft(RootID, []byte(`{"name":"grafted.txt","type":"f","obj":"kgrafted"}`))
	if err != nil {
		t.Fatalf("Graft: %v", err)
	}

	rec, ok := s.Get(id)
	if !ok {
		t.Fatal("grafted record not found")
	}
	if rec.Dirty {
		t.Error("grafted record is Dirty; put-back must land clean (CleanReuse)")
	}
	if rec.Base == nil {
		t.Error("grafted record has no Base; the uploader's short-circuit needs it")
	}
	if !rec.Modified() {
		t.Error("grafted record not Modified(); it would be silently excluded from upload/actionaudit tracking (prompts/069)")
	}

	if got := s.DirtyCount(); got != 1 {
		t.Errorf("DirtyCount() = %d, want 1", got)
	}

	found := false

	for _, m := range s.ModifiedRecords() {
		if m.ID == id {
			found = true
		}
	}

	if !found {
		t.Errorf("ModifiedRecords() = %v; missing grafted %q", s.ModifiedRecords(), id)
	}

	if gotID, ok := s.ChildID(RootID, "grafted.txt"); !ok || gotID != id {
		t.Errorf("ChildID(root, grafted.txt) = %q, %v; want %q", gotID, ok, id)
	}
}

// TestGraftClearsModifiedAfterCommit confirms the classification fix is a
// pure tracking correction, not a permanent DirtyCount leak: once a real
// snapshot captures the grafted placement, it goes clean exactly like any
// other Moved/renamed record (design.md §5.2).
func TestGraftClearsModifiedAfterCommit(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Graft(RootID, []byte(`{"name":"grafted.txt","type":"f","obj":"kgrafted"}`))
	if err != nil {
		t.Fatalf("Graft: %v", err)
	}

	base := json.RawMessage(`{"name":"grafted.txt","type":"f","obj":"kgrafted"}`)
	if err := s.CommitSnapshot(map[string]json.RawMessage{id: base}, map[string]uint64{}, nil, "manifest-2", time.Now()); err != nil {
		t.Fatalf("CommitSnapshot: %v", err)
	}

	rec, ok := s.Get(id)
	if !ok {
		t.Fatal("record lost after commit")
	}
	if rec.Modified() {
		t.Errorf("grafted record still Modified() after its snapshot committed: %+v", rec)
	}
	if rec.ParentID != rec.BaseParentID {
		t.Errorf("BaseParentID = %q, want it to now match ParentID %q", rec.BaseParentID, rec.ParentID)
	}
	if got := s.DirtyCount(); got != 0 {
		t.Errorf("DirtyCount() after commit = %d, want 0", got)
	}
}

// TestGraftRejectsCollidingName distinguishes Graft from Register: Register's
// lazy-fault semantics return the EXISTING id when (parent, name) is already
// known (correct there — enumeration re-discovering an already-registered
// base child). A fresh graft target must never coalesce with an unrelated
// live item that way, since opPutBackAccept has already disambiguated the
// name before calling — a collision here would only mean a race, and should
// surface as an error like CreateFile/CreateDir, not silently return someone
// else's item ID.
func TestGraftRejectsCollidingName(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	if _, err := s.CreateFile(RootID, "taken.txt", strings.NewReader("x"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	_, err := s.Graft(RootID, []byte(`{"name":"taken.txt","type":"f","obj":"kgrafted"}`))
	if !errors.Is(err, ErrAlreadyExists) {
		t.Errorf("Graft into a colliding name = %v, want ErrAlreadyExists", err)
	}
}

// TestGraftUnknownParentRejected mirrors Register/CreateFile/CreateDir's
// ErrParentNotFound handling (session/ops.go maps it to
// NSFileProviderError.noSuchItem) — notably including a caller passing a
// historical (.snapshots-rooted) item ID as a graft target.
func TestGraftUnknownParentRejected(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	_, err := s.Graft("no-such-parent", []byte(`{"name":"grafted.txt","type":"f","obj":"kgrafted"}`))
	if !errors.Is(err, ErrParentNotFound) {
		t.Errorf("Graft into unknown parent = %v, want ErrParentNotFound", err)
	}
}

// TestGraftDeleteBeforeSnapshotDoesNotLeakTombstone is the regression test
// for the edge case Graft's empty-BaseParentID sentinel creates in Delete: a
// grafted record deleted before its own first snapshot must disappear
// outright, not become a tombstone masking BaseParentID=="" — a directory ID
// that names nothing. Delete's ordinary "return to base placement and
// tombstone it there" path would otherwise plant that tombstone permanently:
// nothing ever queries tombstones under a "" parent, so it would never be
// cleared by rebaseDir's lineage check — a store leak, one Record plus one
// bucketTombstones entry per delete-before-snapshot graft.
func TestGraftDeleteBeforeSnapshotDoesNotLeakTombstone(t *testing.T) {
	s := hydrated(t, t.TempDir())
	defer s.Close() //nolint:errcheck

	id, err := s.Graft(RootID, []byte(`{"name":"grafted.txt","type":"f","obj":"kgrafted"}`))
	if err != nil {
		t.Fatalf("Graft: %v", err)
	}

	if err := s.Delete(id, false); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if _, ok := s.Get(id); ok {
		t.Error("deleted grafted record still present")
	}

	if _, ok := s.ChildID(RootID, "grafted.txt"); ok {
		t.Error("deleted grafted record still resolves under its parent")
	}

	if got := s.DirtyCount(); got != 0 {
		t.Errorf("DirtyCount() after deleting an un-snapshotted graft = %d, want 0 (no leftover phantom tombstone)", got)
	}

	if ts := s.TombstonesUnder(RootID); ts["grafted.txt"] {
		t.Error("a tombstone for grafted.txt exists under root; nothing there needs masking")
	}
}

// A manifest root DirEntry may omit its name (prompts/105: declutter writes
// one); FileProvider aborts the extension on a nameless root item, so
// Hydrate must always leave the root named.
func TestHydrateNamelessRoot(t *testing.T) {
	const nameless = `{"type":"d","mode":"0755","obj":"kdeadbeef"}`

	for _, tc := range []struct{ fallback, want string }{
		{"all-pdfs", "all-pdfs"},
		{"", RootID},
	} {
		s := openStore(t, t.TempDir())

		if err := s.Hydrate([]byte(nameless), tc.fallback, "manifest-1", time.Now()); err != nil {
			t.Fatalf("Hydrate: %v", err)
		}

		root, ok := s.Get(RootID)
		if !ok {
			t.Fatal("no root record after Hydrate")
		}

		if root.Name != tc.want {
			t.Errorf("fallback %q: root name = %q, want %q", tc.fallback, root.Name, tc.want)
		}
	}
}

// A named root DirEntry keeps its own name; the fallback is only for the
// nameless case.
func TestHydrateNamedRootIgnoresFallback(t *testing.T) {
	s := openStore(t, t.TempDir())

	if err := s.Hydrate([]byte(rootJSON), "other", "manifest-1", time.Now()); err != nil {
		t.Fatalf("Hydrate: %v", err)
	}

	if root, _ := s.Get(RootID); root.Name != "source" {
		t.Errorf("root name = %q, want %q", root.Name, "source")
	}
}
