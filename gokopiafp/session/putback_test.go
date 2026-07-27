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

	fetchBefore := statstest.Aggregates(statsLog)["fetch"].Count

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
	if got := statstest.Aggregates(statsLog)["fetch"].Count; got != fetchBefore {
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
