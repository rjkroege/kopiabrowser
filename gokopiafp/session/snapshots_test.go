package session

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// TestPinnedManifestBrowsing replaces the pre-prompts/054 TestSnapshotsHistoryTree:
// history is now browsed by opening a session pinned to one chosen manifest
// (its own separate, read-only domain in the real app) rather than through a
// synthetic `.snapshots/<ts>/` subtree inside the live domain. A pinned
// session browses exactly like an ordinary one — plain item.get/dir.enumerate,
// no historical-ID decoding — just permanently frozen at that manifest.
func TestPinnedManifestBrowsing(t *testing.T) {
	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := contextForTest()

	r, err := gokopiafp.OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository: %v", err)
	}
	t.Cleanup(func() { r.Close(ctx) }) //nolint:errcheck

	infos, err := r.ListSnapshotManifests(ctx, testSource)
	if err != nil {
		t.Fatalf("ListSnapshotManifests: %v", err)
	}
	if len(infos) < 1 {
		t.Skip("fixture has no snapshots")
	}

	chosen := infos[0].ID

	m := NewManager()

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword, "source": testSource,
			"stateDir": t.TempDir(), "readOnly": true, "manifestID": chosen,
		},
	})

	var out struct {
		Handle uint64 `json:"handle"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, _ := json.Marshal(map[string]any{"op": "repo.close", "handle": out.Handle}) //nolint:errcheck
		m.Call(data)
	})

	handle := out.Handle

	root := enumerate(t, m, handle, "root")
	for _, want := range []string{"README.txt", "media", "docs", "code"} {
		if _, ok := root[want]; !ok {
			t.Errorf("pinned root missing %q", want)
		}
	}

	docs := root["docs"]
	notes := enumerateByID(t, m, handle, docs.ID)["notes"]
	meetingDir := enumerateByID(t, m, handle, notes.ID)
	meeting, ok := meetingDir["meeting-01.md"]
	if !ok {
		t.Fatalf("meeting-01.md not found under the pinned manifest")
	}

	buf := make([]byte, 256)
	n := m.Read(handle, meeting.ID, 0, buf)
	if n <= 0 || !strings.HasPrefix(string(buf[:n]), "meeting notes 01") {
		t.Errorf("pinned read = %q (n=%d)", buf[:max(n, 0)], n)
	}

	// item.get resolves the same item ID via a plain store lookup, same as
	// any other domain (no cold-resolve-from-ID special case needed any more:
	// the item is a normal registered store record, not a derived historical
	// ID that must be decodable on its own).
	got := itemGet(t, m, handle, meeting.ID)
	if got.Name != "meeting-01.md" || got.Type != "f" {
		t.Errorf("item.get = %+v", got)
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
