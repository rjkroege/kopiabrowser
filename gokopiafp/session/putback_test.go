package session

// "Put Back" grafts an item out of the read-only `.snapshots/` history into the
// mutable top WITHOUT materializing it: the content is already in the
// content-addressed repo, so the graft is a metadata-only reference to the
// existing ObjectID. A Finder copy out of `.snapshots` downloads and re-uploads
// every byte; put-back does neither.
//
// Because the mutable top is itself derived from a recent snapshot, putting back
// an item that is still present with identical content is a no-op — it must not
// spawn a spurious "(restored)" duplicate; only a genuinely different version is
// disambiguated.

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
)

// seedSnapshotDir creates content under root and snapshots the (throwaway)
// source so it becomes browsable under `.snapshots`, returning the file's live
// item and the snapshot's `.snapshots` timestamp-folder ID.
func histFileID(t *testing.T, m *Manager, handle uint64, snapDirID, name string) Item {
	t.Helper()

	kids := enumerate(t, m, handle, snapDirID)

	it, ok := kids[name]
	if !ok {
		t.Fatalf("historical %q not found under %q: %+v", name, snapDirID, kids)
	}

	return it
}

// histFileAtPath descends a slash path from a historical container (e.g. a
// `.snapshots/<ts>` folder) to a specific historical item, faulting in each
// intermediate directory via enumerate.
func histFileAtPath(t *testing.T, m *Manager, handle uint64, containerID, path string) Item {
	t.Helper()

	cur := containerID
	comps := strings.Split(path, "/")

	for i, comp := range comps {
		kids := enumerate(t, m, handle, cur)

		it, ok := kids[comp]
		if !ok {
			t.Fatalf("historical %q not found under %q (component %q): %+v", path, containerID, comp, kids)
		}

		if i == len(comps)-1 {
			return it
		}

		cur = it.ID
	}

	return Item{}
}

func onlySnapshotFolder(t *testing.T, m *Manager, handle uint64) Item {
	t.Helper()

	snaps := enumerate(t, m, handle, SnapshotsID)
	if len(snaps) == 0 {
		t.Fatal("no snapshot folders to browse")
	}

	var newest Item
	for _, it := range snaps {
		if newest.ID == "" || it.ModTime.After(newest.ModTime) {
			newest = it
		}
	}

	return newest
}

func TestPutBackGraftsWithoutMaterialization(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	statsLog := captureStatsLog(t)

	// Create a local file and snapshot it into the throwaway source's history.
	tmp := writeTemp(t, "put me back\n")
	created := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "putme.txt", "type": "f", "contentPath": tmp},
	}))

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Delete it from the live top so the graft lands with no clashing live item.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID},
	})

	histFile := histFileID(t, m, handle, onlySnapshotFolder(t, m, handle).ID, "putme.txt")
	if histFile.Version == "" {
		t.Fatal("historical file has no ObjectID version")
	}

	fetchBefore := statstest.Aggregates(statsLog.Snapshot())["fetch"].Count

	graft := putResult(t, call(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}))

	// No clash, so the name is unchanged, and the graft is a clean reference to
	// the SAME ObjectID — not a rebuilt, re-hashed copy.
	if graft.Name != "putme.txt" {
		t.Errorf("graft name = %q; want unchanged putme.txt (no live clash)", graft.Name)
	}
	if graft.Version != histFile.Version {
		t.Errorf("grafted version = %q; want the historical ObjectID %q", graft.Version, histFile.Version)
	}
	if graft.Dirty {
		t.Errorf("grafted item is dirty; put-back must land clean: %+v", graft)
	}
	if rec, _ := s.st.Get(graft.ID); rec.Dirty || rec.ContentFile != "" {
		t.Errorf("grafted record materialized content: %+v", rec)
	}
	if got := statstest.Aggregates(statsLog.Snapshot())["fetch"].Count; got != fetchBefore {
		t.Errorf("fetch events = %d (was %d); put-back must materialize nothing", got, fetchBefore)
	}

	// The graft is announced to Finder through the working-set change feed
	// (per-directory enumerateChanges is a no-op), so it must be marked changed.
	if !drainedContains(s, graft.ID) {
		t.Errorf("graft %q was not marked for the working-set change feed", graft.ID)
	}

	// The following snapshot pins the graft by reference: no file content is
	// opened, hashed, or uploaded.
	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if snap.Counters.DirtyFileOpens != 0 {
		t.Errorf("DirtyFileOpens = %d; want 0 (nothing hashed)", snap.Counters.DirtyFileOpens)
	}
	if snap.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; want 0 (nothing materialized)", snap.Counters.CleanFileOpens)
	}
	if snap.Counters.CleanReuses == 0 {
		t.Error("CleanReuses = 0; the put-back file should have been reused by reference")
	}
}

func TestPutBackIdenticalContentIsNoOp(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s, _ := m.session(handle)

	// Browse the snapshot the mutable top is built on: its items are byte-for-
	// byte identical to the live tree, so putting one back is a no-op.
	base := s.st.GetMeta("baseManifest")

	snaps := enumerate(t, m, handle, SnapshotsID)

	var baseDir Item
	for _, it := range snaps {
		if it.Version == base {
			baseDir = it
			break
		}
	}
	if baseDir.ID == "" {
		t.Skipf("base manifest %q has no .snapshots folder", base)
	}

	histFile := findHistFile(t, m, handle, baseDir.ID)
	if histFile.ID == "" {
		t.Fatal("no historical file to put back")
	}

	graft := putResult(t, call(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}))

	// Same content already live: no suffix, no marked change.
	if graft.Name != histFile.Name {
		t.Errorf("no-op put-back renamed to %q; want unchanged %q", graft.Name, histFile.Name)
	}
	if graft.Version != histFile.Version {
		t.Errorf("no-op put-back version = %q; want %q", graft.Version, histFile.Version)
	}
	if drainedContains(s, graft.ID) {
		t.Errorf("no-op put-back marked %q changed; nothing should have changed", graft.ID)
	}
}

// findHistFile descends the historical tree from a `snap:` container to the
// first file it finds. Directory metadata only — content is never materialized.
func findHistFile(t *testing.T, m *Manager, handle uint64, containerID string) Item {
	t.Helper()

	kids := enumerate(t, m, handle, containerID)

	for _, it := range kids {
		if it.Type == "f" {
			return it
		}
	}

	for _, it := range kids {
		if it.Type == "d" {
			if f := findHistFile(t, m, handle, it.ID); f.ID != "" {
				return f
			}
		}
	}

	return Item{}
}

func TestPutBackRejectsNonHistoricalAndReadOnly(t *testing.T) {
	m := NewManager()

	roHandle := openSession(t, m, true)
	callExpectError(t, m, map[string]any{
		"op": "history.putback", "handle": roHandle,
		"args": map[string]any{"itemID": "snap:whatever:AA"},
	}, CodeReadOnly)

	rwHandle := openSession(t, m, false)
	root := enumerate(t, m, rwHandle, "root")
	callExpectError(t, m, map[string]any{
		"op": "history.putback", "handle": rwHandle,
		"args": map[string]any{"itemID": root["README.txt"].ID},
	}, CodeInvalidRequest)
}

func TestPutBackMissingItemID(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	callExpectError(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{}, // no itemID at all
	}, CodeInvalidRequest)
}

// TestPutBackIntoExistingDirectory puts a historical file back under a
// destination directory ("docs") that is already live and already registered
// in the store, exercising tipDirForPath's non-empty-path loop via its "found,
// descend into an existing directory" branch (as opposed to the dirPath=="" root
// shortcut every other put-back test takes).
func TestPutBackIntoExistingDirectory(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	root := enumerate(t, m, handle, "root") // registers "docs" in the store

	tmp := writeTemp(t, "into docs\n")
	created := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": root["docs"].ID, "name": "indocs.txt", "type": "f", "contentPath": tmp},
	}))

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Remove the live copy so put-back has nothing to collide with.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID},
	})

	histFile := histFileAtPath(t, m, handle, onlySnapshotFolder(t, m, handle).ID, "docs/indocs.txt")

	graft := putResult(t, call(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}))

	if graft.Parent != root["docs"].ID {
		t.Errorf("graft parent = %q; want the existing docs dir %q", graft.Parent, root["docs"].ID)
	}
	if graft.Name != "indocs.txt" {
		t.Errorf("graft name = %q; want unchanged indocs.txt", graft.Name)
	}
}

// TestPutBackAutoCreatesMissingDirs deletes an entire two-level directory tree
// from the live top, then puts a file from that tree's history back. Neither
// intermediate directory exists locally any more, so tipDirForPath must walk
// the tombstone-short-circuit in resolveOrFaultChild (the parent name was
// itself deleted) and then auto-CreateDir both missing levels, including the
// second level where the freshly (re)created parent has no Base (rec.Base==nil
// branch) rather than deferring to a repo ReadDir.
func TestPutBackAutoCreatesMissingDirs(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	a := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "a", "type": "d"},
	}))
	b := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": a.ID, "name": "b", "type": "d"},
	}))

	tmp := writeTemp(t, "deep\n")
	nested := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": b.ID, "name": "nested.txt", "type": "f", "contentPath": tmp},
	}))

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Delete bottom-up: a directory can't be removed while it has local
	// children, so nested.txt, then b, then a.
	for _, id := range []string{nested.ID, b.ID, a.ID} {
		call(t, m, map[string]any{
			"op": "item.delete", "handle": handle,
			"args": map[string]any{"itemID": id},
		})
	}

	histFile := histFileAtPath(t, m, handle, onlySnapshotFolder(t, m, handle).ID, "a/b/nested.txt")

	graft := putResult(t, call(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}))

	if graft.Name != "nested.txt" {
		t.Errorf("graft name = %q; want unchanged nested.txt", graft.Name)
	}

	// The recreated "a" and "b" must be fresh live directories at root/a/b.
	root := enumerate(t, m, handle, "root")
	newA, ok := root["a"]
	if !ok {
		t.Fatal("put-back did not recreate directory \"a\"")
	}

	newB := enumerate(t, m, handle, newA.ID)["b"]
	if newB.ID == "" {
		t.Fatal("put-back did not recreate directory \"b\" under the recreated \"a\"")
	}

	if graft.Parent != newB.ID {
		t.Errorf("graft parent = %q; want recreated dir %q", graft.Parent, newB.ID)
	}
}

// TestPutBackBlockedByFileAtPath deletes a directory the same way as above, but
// a FILE now occupies the name a restored path component needs, so
// tipDirForPath must report the "file already occupies" error instead of
// silently descending into or replacing it.
func TestPutBackBlockedByFileAtPath(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	blocker := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "block", "type": "d"},
	}))

	tmp := writeTemp(t, "will be blocked\n")
	nested := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": blocker.ID, "name": "nested.txt", "type": "f", "contentPath": tmp},
	}))

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	histFile := histFileAtPath(t, m, handle, onlySnapshotFolder(t, m, handle).ID, "block/nested.txt")

	// Remove the directory and file, then put a plain FILE in "block"'s place.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": nested.ID},
	})
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": blocker.ID},
	})
	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "block", "type": "f", "contentPath": writeTemp(t, "in the way\n")},
	})

	callExpectError(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}, CodeOpFailed)
}

// TestPutBackNameCollisionDifferentContent snapshots a file twice with
// different content, then puts the OLDER version back while the newer one is
// still live at the same name: the ObjectIDs differ, so this is a genuine
// collision (unlike TestPutBackIdenticalContentIsNoOp) and must exercise
// freeName's "(restored)" disambiguation rather than the no-op short-circuit.
func TestPutBackNameCollisionDifferentContent(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	created := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "collide.txt", "type": "f", "contentPath": writeTemp(t, "v1\n")},
	}))

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot 1: %v", err)
	}

	oldSnap := onlySnapshotFolder(t, m, handle)

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.ID, "contentPath": writeTemp(t, "v2\n")},
	})

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot 2: %v", err)
	}

	// Root already has "collide.txt" registered locally (from item.create
	// above), so the collision check below hits resolveOrFaultChild's direct
	// ChildID branch rather than faulting the name in from the repo.
	liveBefore := enumerate(t, m, handle, "root")["collide.txt"]

	histFile := histFileID(t, m, handle, oldSnap.ID, "collide.txt")
	if histFile.Version == liveBefore.Version {
		t.Fatal("test setup: historical and live versions should differ")
	}

	graft := putResult(t, call(t, m, map[string]any{
		"op": "history.putback", "handle": handle,
		"args": map[string]any{"itemID": histFile.ID},
	}))

	if want := "collide (restored).txt"; graft.Name != want {
		t.Errorf("graft name = %q; want disambiguated %q", graft.Name, want)
	}
	if graft.Version != histFile.Version {
		t.Errorf("graft version = %q; want the older historical version %q", graft.Version, histFile.Version)
	}

	// The live v2 copy must be untouched.
	liveAfter := enumerate(t, m, handle, "root")["collide.txt"]
	if liveAfter.Version != liveBefore.Version {
		t.Errorf("live collide.txt changed: %q -> %q", liveBefore.Version, liveAfter.Version)
	}
}

func putResult(t *testing.T, res json.RawMessage) Item {
	t.Helper()

	var out struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Item
}

func drainedContains(s *Session, id string) bool {
	for _, d := range s.drainItemUpdates() {
		if d == id {
			return true
		}
	}

	return false
}
