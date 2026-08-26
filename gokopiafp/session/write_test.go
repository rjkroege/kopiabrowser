package session

// Integration tests for the write path (P7): mutations through the op layer,
// the debounced auto-snapshot, and conflict detection — against the P0 repo,
// under throwaway sources so the shared fixture stays pristine.

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// retargetSession points a session at a unique throwaway source and shortens
// the debounce so tests don't wait 30s.
func retargetSession(t *testing.T, m *Manager, handle uint64) *Session {
	t.Helper()

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	s.source = fmt.Sprintf("test@kopiabrowser:/p7/%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())
	s.deb = newDebouncer(30*time.Millisecond, 500*time.Millisecond, s.doSnapshot)

	return s
}

func writeTemp(t *testing.T, content string) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "content")
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	return p
}

func TestWriteDebouncedSnapshot(t *testing.T) {
	m := NewManager()

	events := make(chan string, 8)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)

	root := enumerate(t, m, handle, "root")

	// modify a file — should schedule, not snapshot immediately
	tmp := writeTemp(t, "edited by P7\n")
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	if s.st.DirtyCount() == 0 {
		t.Fatal("modify did not dirty the store")
	}

	// wait for the debounce to fire an automatic snapshot
	waitForEvent(t, events, `"kind":"snapshot.completed"`, 3*time.Second)

	if s.st.DirtyCount() != 0 {
		t.Errorf("store still dirty after debounced snapshot: %d", s.st.DirtyCount())
	}

	// the new snapshot exists for the throwaway source
	infos, err := s.repo.ListSnapshotManifests(contextForTest(), s.source)
	if err != nil || len(infos) != 1 {
		t.Fatalf("manifests = %d, %v; want 1", len(infos), err)
	}
}

func TestWriteReadOnlyRejected(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, true) // read-only domain
	root := enumerate(t, m, handle, "root")

	tmp := writeTemp(t, "nope")
	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	}, CodeReadOnly)

	callExpectError(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID},
	}, CodeReadOnly)
}

// TestPinnedManifestDomain replaces the pre-prompts/054 TestWriteIntoHistoryRejected:
// there is no more synthetic `.snapshots` container to reject writes into
// inside a live domain — history is browsed by mounting one chosen manifest
// as its own separate, pinned-manifest, read-only domain instead. This covers
// that domain's write-protection and its "readOnly is mandatory" open-time
// guard (prompts/054's task 1).
func TestPinnedManifestDomain(t *testing.T) {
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

	chosen := infos[0].ID // the oldest, not necessarily the latest

	m := NewManager()

	// Pinning to a manifest without readOnly is rejected at open time, before
	// any repository/store work happens.
	callExpectError(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword, "source": testSource,
			"stateDir": t.TempDir(), "readOnly": false, "manifestID": chosen,
		},
	}, CodeInvalidRequest)

	// A properly pinned (readOnly) session opens and hydrates from the CHOSEN
	// manifest, not the source's latest.
	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword, "source": testSource,
			"stateDir": t.TempDir(), "readOnly": true, "manifestID": chosen,
		},
	})

	var out struct {
		Handle       uint64 `json:"handle"`
		BaseManifest string `json:"baseManifest"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		data, _ := json.Marshal(map[string]any{"op": "repo.close", "handle": out.Handle}) //nolint:errcheck
		m.Call(data)
	})

	if out.BaseManifest != chosen {
		t.Errorf("pinned session hydrated from %q, want the chosen manifest %q", out.BaseManifest, chosen)
	}

	// Writes are rejected the same as any other read-only domain.
	tmp := writeTemp(t, "x")
	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": out.Handle,
		"args": map[string]any{"parentID": "root", "name": "x.txt", "type": "f", "contentPath": tmp},
	}, CodeReadOnly)

	// The 15-minute external-change poll is a no-op for a pinned session: its
	// view can never change, so there is nothing to detect.
	pollRes := call(t, m, map[string]any{"op": "repo.poll", "handle": out.Handle})

	var pr PollResult
	if err := json.Unmarshal(pollRes, &pr); err != nil {
		t.Fatal(err)
	}
	if pr.Changed {
		t.Errorf("pinned session's poll reported a change: %+v", pr)
	}
}

// TestContentPathIsDirectoryPermanentlyFails covers a live-observed failure
// mode (2026-08-17): fileproviderd's own wharf/propagate staging handed the
// extension a contentPath that resolved (through a symlink, for a
// git-annex-backed source) to a directory rather than file content —
// EISDIR reading it. Reporting that as transient (CodeOpFailed) drove an
// unthrottled retry loop live, the same shape as store.ErrParentNotFound's
// documented incident. Both item.create and item.modify's content-write
// path must classify this as permanent (CodeNotFound), not retry-worthy.
func TestContentPathIsDirectoryPermanentlyFails(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	root := enumerate(t, m, handle, "root")

	dirAsContent := t.TempDir() // a directory, not a file — triggers EISDIR

	callExpectError(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "bogus.txt", "type": "f", "contentPath": dirAsContent},
	}, CodeNotFound)

	callExpectError(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": dirAsContent},
	}, CodeNotFound)
}

func TestConflictDetectedOnExternalAdvance(t *testing.T) {
	m := NewManager()

	events := make(chan string, 8)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	ctx := contextForTest()

	// establish a base snapshot for the throwaway source
	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}
	// the store's base now points at that manifest; no conflict yet
	if s.detectConflict(ctx) {
		t.Fatal("false conflict right after seeding")
	}

	// simulate another client advancing the source: create a second snapshot
	// out of band (a fresh session on the same source), so latest != our base
	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "external", s.rec); err != nil {
		t.Fatalf("external snapshot: %v", err)
	}
	// that second CreateSnapshot advanced our own base too; to model a true
	// external writer, roll the store's recorded base back to the seed.
	infos, _ := s.repo.ListSnapshotManifests(ctx, s.source)
	if len(infos) < 2 {
		t.Fatalf("want >=2 manifests, got %d", len(infos))
	}
	s.st.SetMeta("baseManifest", infos[0].ID) // pretend we're still on the older base

	if !s.detectConflict(ctx) {
		t.Fatal("conflict not detected when latest advanced past base")
	}

	// a dirty edit + debounced snapshot must emit conflict.detected
	root := enumerate(t, m, handle, "root")
	tmp := writeTemp(t, "conflicting edit\n")
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": root["README.txt"].ID, "contentPath": tmp},
	})

	if !waitForEvent(t, events, `"kind":"conflict.detected"`, 3*time.Second) {
		t.Error("no conflict.detected event")
	}
}

func waitForEvent(t *testing.T, events <-chan string, substr string, timeout time.Duration) bool {
	t.Helper()

	deadline := time.After(timeout)

	for {
		select {
		case ev := <-events:
			if strings.Contains(ev, substr) {
				return true
			}
		case <-deadline:
			return false
		}
	}
}

var _ = json.Marshal
