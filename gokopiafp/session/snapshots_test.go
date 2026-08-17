package session

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// TestSnapshotsHistoryTree drives the `.snapshots/` history browsing through
// the op surface against the P0 test repo (3 manifests).
func TestSnapshotsHistoryTree(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	// .snapshots appears under the root
	root := enumerate(t, m, handle, "root")
	snap, ok := root[SnapshotsName]
	if !ok {
		t.Fatalf(".snapshots not present under root")
	}

	if snap.ID != SnapshotsID || snap.Type != "d" {
		t.Fatalf(".snapshots item wrong: %+v", snap)
	}

	// .snapshots lists one folder per manifest (the fixture has 3), plus the
	// synthetic .metadata_never_index sentinel
	// (prompts/049-snapshots-spotlight-mitigation-cheap-tactics.md) — checked
	// separately in TestSnapshotsExposesNeverIndexSentinel, excluded here so
	// this test's per-folder assertions below don't need to special-case it.
	all := enumerate(t, m, handle, SnapshotsID)

	sentinel, ok := all[neverIndexSentinelName]
	if !ok || sentinel.Type != "f" {
		t.Fatalf(".snapshots missing the .metadata_never_index sentinel: %+v", all)
	}

	folders := make(map[string]Item, len(all)-1)

	for name, it := range all {
		if name == neverIndexSentinelName {
			continue
		}

		folders[name] = it
	}

	if len(folders) != 3 {
		t.Fatalf(".snapshots has %d folders, want 3", len(folders))
	}

	// every folder is a read-only historical dir with an RFC3339-ish name
	for name, it := range folders {
		if it.Type != "d" || !strings.HasPrefix(it.ID, "snap:") {
			t.Errorf("folder %q malformed: %+v", name, it)
		}

		// UTC timestamp, possibly with a "_<shortid>" collision suffix (the
		// fixture creates all three snapshots within the same second)
		if !strings.Contains(name, "T") || !(strings.HasSuffix(name, "Z") || strings.Contains(name, "Z_")) {
			t.Errorf("folder name %q not a UTC timestamp", name)
		}
	}

	// pick one manifest folder and browse into it: must show the fixture tree
	var folderID string
	for _, it := range folders {
		folderID = it.ID
		break
	}

	inside := enumerateByID(t, m, handle, folderID)
	for _, want := range []string{"README.txt", "media", "docs", "code"} {
		if _, ok := inside[want]; !ok {
			t.Errorf("snapshot folder missing %q", want)
		}
	}

	// walk to a file and read its content historically
	docs := inside["docs"]
	notes := enumerateByID(t, m, handle, docs.ID)["notes"]
	meetingDir := enumerateByID(t, m, handle, notes.ID)
	meeting, ok := meetingDir["meeting-01.md"]
	if !ok {
		t.Fatalf("meeting-01.md not found in historical notes")
	}

	buf := make([]byte, 256)
	n := m.Read(handle, meeting.ID, 0, buf)
	if n <= 0 || !strings.HasPrefix(string(buf[:n]), "meeting notes 01") {
		t.Errorf("historical read = %q (n=%d)", buf[:max(n, 0)], n)
	}

	// item.get resolves a historical id cold (fresh manager, no prior enum)
	m2 := NewManager()
	h2 := openSession(t, m2, false)
	got := itemGet(t, m2, h2, meeting.ID)
	if got.Name != "meeting-01.md" || got.Type != "f" {
		t.Errorf("cold item.get = %+v", got)
	}

	n2 := m2.Read(h2, meeting.ID, 0, buf)
	if n2 != n {
		t.Errorf("cold historical read n=%d, want %d", n2, n)
	}
}

// TestPollDetectsManifestChanges exercises repo.poll's diff logic.
func TestPollDetectsManifestChanges(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()
	handle := openSession(t, m, false)

	// first poll: with no stored set, all current manifests count as added
	first := poll(t, m, handle)
	if first.Count != 3 {
		t.Fatalf("first poll count = %d, want 3", first.Count)
	}

	if len(first.Added) != 3 || !first.Changed {
		t.Errorf("first poll should report 3 additions: %+v", first)
	}

	// second poll: nothing changed
	second := poll(t, m, handle)
	if second.Changed || len(second.Added) != 0 || len(second.Removed) != 0 {
		t.Errorf("second poll should be no-change: %+v", second)
	}

	if second.Count != 3 {
		t.Errorf("second poll count = %d, want 3", second.Count)
	}
}

// TestSnapshotChangeFeedReportedSet verifies the change feed diffs the live
// repo against the persisted *reported set* (what the system's view reflects),
// so a removal that happens after the baseline is detected and reported.
func TestSnapshotChangeFeedReportedSet(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	m := NewManager()
	handle := openSession(t, m, false)
	s, _ := m.session(handle)
	ctx := contextForTest()

	// baseline: reported set == live (the fixture's manifests)
	if _, err := s.snapshotsBaseline(ctx); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	live, _ := s.currentManifestIDs(ctx)
	if len(live) < 2 {
		t.Skip("need >= 2 fixture manifests")
	}

	anchorAtBaseline, _ := s.snapshotAnchorValue(ctx)

	// simulate a deletion since the baseline by shrinking the reported set's
	// counterpart: seed the reported set with an extra synthetic manifest, so
	// the live repo (which lacks it) shows it as removed.
	s.setReported(append([]string{"synthetic-extra"}, live...))

	// the anchor now reflects the reported set, not the live repo
	if a, _ := s.snapshotAnchorValue(ctx); a == anchorAtBaseline {
		t.Error("anchor did not follow the reported set")
	}

	ch, err := s.snapshotsChanges(ctx)
	if err != nil {
		t.Fatalf("changes: %v", err)
	}

	wantRemoved := encodeHistID("synthetic-extra", "")
	if len(ch.Removed) != 1 || ch.Removed[0] != wantRemoved {
		t.Fatalf("removed = %v, want [%s]", ch.Removed, wantRemoved)
	}

	// after reporting, the reported set advances to live: no more delta
	ch2, err := s.snapshotsChanges(ctx)
	if err != nil {
		t.Fatalf("changes(2): %v", err)
	}

	if len(ch2.Added) != 0 || len(ch2.Removed) != 0 {
		t.Errorf("second call should be empty, got +%d -%d", len(ch2.Added), len(ch2.Removed))
	}
}

// helpers -----------------------------------------------------------------

func contextForTest() context.Context { return context.Background() }

func enumerateByID(t *testing.T, m *Manager, handle uint64, itemID string) map[string]Item {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "dir.enumerate", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	})

	var out struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	byName := map[string]Item{}
	for _, it := range out.Items {
		byName[it.Name] = it
	}

	return byName
}

func itemGet(t *testing.T, m *Manager, handle uint64, itemID string) Item {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": itemID},
	})

	var out struct {
		Item Item `json:"item"`
	}

	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out.Item
}

func poll(t *testing.T, m *Manager, handle uint64) PollResult {
	t.Helper()

	res := call(t, m, map[string]any{"op": "repo.poll", "handle": handle})

	var out PollResult
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}

	return out
}
