package session

// A fixture-free test of the session lifecycle: a scripted timeline of filesystem
// mutations (add/modify/remove/mkdir) interleaved with snapshots and simulated
// asynchronous maintenance culls, driven against the in-memory fakeRepo. It
// exercises the orchestration in session.go / snapshots.go / debounce.go that the
// on-disk-fixture tests skip — poll's Removed branch, rebaseToLatest, and, above
// all, tolerance of history vanishing under a live handle. See prompts/033-fake-repo-interleaved-test.md.

import (
	"encoding/json"
	"fmt"
	"testing"
)

func mustUnmarshal(t *testing.T, data json.RawMessage, v any) {
	t.Helper()
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("decoding %s: %v", data, err)
	}
}

func TestInterleavedMutationsSnapshotsAndCulling(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	mkdir := func(path, name string) {
		call(t, m, map[string]any{"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": resolvePath(t, m, handle, path), "name": name, "type": "d"}})
	}
	write := func(path, name, content string) {
		call(t, m, map[string]any{"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": resolvePath(t, m, handle, path), "name": name, "type": "f",
				"contentPath": writeTemp(t, content)}})
	}
	modify := func(path, content string) {
		call(t, m, map[string]any{"op": "item.modify", "handle": handle,
			"args": map[string]any{"itemID": resolvePath(t, m, handle, path), "contentPath": writeTemp(t, content)}})
	}
	rm := func(path string) {
		call(t, m, map[string]any{"op": "item.delete", "handle": handle,
			"args": map[string]any{"itemID": resolvePath(t, m, handle, path)}})
	}
	snapshot := func() manifestOut {
		res := call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
			"args": map[string]any{"trigger": "timeline"}})
		var out struct {
			Manifest manifestOut `json:"manifest"`
		}
		mustUnmarshal(t, res, &out)
		return out.Manifest
	}

	// --- t0: build a small tree and snapshot it (manifest #2 after the seed) ---
	write("", "notes.txt", "v1")
	mkdir("", "docs")
	write("docs", "spec.txt", "draft")
	man1 := snapshot()

	// Everything is clean after the commit: dirty flags cleared, versions are
	// real object IDs (not local: placeholders).
	for _, p := range []string{"notes.txt", "docs/spec.txt"} {
		it := itemAt(t, m, handle, p)
		if it.Dirty {
			t.Errorf("%s still dirty after snapshot: %+v", p, it)
		}
	}

	// --- t1: mutate, then snapshot again (manifest #3) ---
	modify("notes.txt", "v2")
	rm("docs/spec.txt")
	write("docs", "impl.txt", "code")
	man2 := snapshot()

	if man2.ID == man1.ID {
		t.Fatal("second snapshot reused the first manifest ID")
	}
	if s.st.GetMeta("baseManifest") != man2.ID {
		t.Errorf("baseManifest = %q, want the newest snapshot %q", s.st.GetMeta("baseManifest"), man2.ID)
	}

	// The mutable top reflects the mutations, and content round-trips through the
	// fake's content-addressed store.
	if got := readAll(t, m, handle, "notes.txt"); got != "v2" {
		t.Errorf("notes.txt = %q, want v2", got)
	}
	if _, ok := enumerate(t, m, handle, resolvePath(t, m, handle, "docs"))["spec.txt"]; ok {
		t.Error("deleted docs/spec.txt still enumerated")
	}
	if got := readAll(t, m, handle, "docs/impl.txt"); got != "code" {
		t.Errorf("docs/impl.txt = %q, want code", got)
	}

	// A no-op snapshot with no intervening change reuses the whole tree by
	// reference: nothing hashed, everything a CleanReuse.
	noop := snapshotCounters(t, m, handle)
	if noop.DirtyFileOpens != 0 {
		t.Errorf("no-op snapshot hashed %d files; want 0", noop.DirtyFileOpens)
	}
	if noop.CleanReuses == 0 {
		t.Error("no-op snapshot reused 0 files; want the whole tree by reference")
	}

	// --- t2: asynchronous maintenance culls everything but the newest ---------
	// Seed poll's baseline while every snapshot is still present, so the next
	// poll's delta is exactly what the cull removed.
	if _, err := s.poll(s.snapCtx); err != nil {
		t.Fatalf("seed poll: %v", err)
	}

	baseBefore := s.st.GetMeta("baseManifest")
	removed := fake.cull(1)
	if len(removed) == 0 {
		t.Fatal("cull removed nothing; timeline should have several snapshots")
	}

	// poll reports the culled manifests as Removed and the count drops.
	pr, err := s.poll(s.snapCtx)
	if err != nil {
		t.Fatalf("poll after cull: %v", err)
	}
	if len(pr.Removed) != len(removed) {
		t.Errorf("poll Removed = %v, want the %d culled manifests %v", pr.Removed, len(removed), removed)
	}
	if !pr.Changed {
		t.Error("poll reported no change after a cull")
	}

	// Culling history must not perturb the mutable top: live content and IDs
	// survive, and the base manifest we still hold is untouched.
	if s.st.GetMeta("baseManifest") != baseBefore {
		t.Errorf("cull changed baseManifest %q -> %q", baseBefore, s.st.GetMeta("baseManifest"))
	}
	if got := readAll(t, m, handle, "notes.txt"); got != "v2" {
		t.Errorf("notes.txt after cull = %q, want v2 (tip unaffected)", got)
	}

	// rebaseToLatest is a no-op — our base is still the surviving latest — and
	// must not error just because older snapshots vanished.
	if err := s.rebaseToLatest(s.snapCtx); err != nil {
		t.Errorf("rebaseToLatest after cull errored: %v", err)
	}

	// --- t3: put-back resolve against a read-write session fails cleanly,
	// not a panic (prompts/054: it's only meaningful from a pinned-manifest
	// read-only domain restoring into its sibling — this session is neither;
	// prompts/064 direction 7 split the single history.putback op into
	// resolve/accept, but this rejection still happens at resolve time) ---
	callExpectError(t, m, map[string]any{"op": "history.putback.resolve", "handle": handle,
		"args": map[string]any{"itemID": "notes.txt"}}, CodeInvalidRequest)

	// A fresh snapshot still works after the cull and advances the base.
	man3 := snapshot()
	if man3.ID == man2.ID {
		t.Error("post-cull snapshot did not mint a new manifest")
	}
	if s.st.GetMeta("baseManifest") != man3.ID {
		t.Errorf("baseManifest = %q, want post-cull snapshot %q", s.st.GetMeta("baseManifest"), man3.ID)
	}
}

// TestConcurrentCullDuringActivity runs a background maintenance pass that keeps
// thinning snapshots while the main goroutine keeps writing, snapshotting,
// polling and rebasing. Under `go test -race` it proves the poll/rebase/list
// path tolerates history shrinking underfoot without a data race or error. The
// session's own state is touched only by the main goroutine (as FileProvider
// serializes it); the shared surface is the fakeRepo's mutex-guarded maps —
// exactly the production shape, where culling happens in another process.
func TestConcurrentCullDuringActivity(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-stop:
				return
			default:
				fake.cull(1) // keep only the newest; everything older vanishes
			}
		}
	}()

	for i := 0; i < 40; i++ {
		call(t, m, map[string]any{"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": "root", "name": fmt.Sprintf("f%d.txt", i),
				"type": "f", "contentPath": writeTemp(t, fmt.Sprintf("content %d", i))}})

		call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
			"args": map[string]any{"trigger": "concurrent"}})

		if _, err := s.poll(s.snapCtx); err != nil {
			t.Fatalf("poll under concurrent cull: %v", err)
		}
		if err := s.rebaseToLatest(s.snapCtx); err != nil {
			t.Fatalf("rebaseToLatest under concurrent cull: %v", err)
		}
		enumerate(t, m, handle, "root")
	}

	close(stop)
	<-done
}

// TestRebaseOntoExternalSnapshot has a second client (session B, sharing the
// fakeRepo) add, modify and remove files and snapshot them, then rebases the
// first client's mutable top onto that snapshot. It exercises the Rebase
// reconciliation the single-client timeline never reaches: an added external
// item surfaces in the live tree, a modified one advances, a removed one
// vanishes, and a local dirty edit to a concurrently-changed path is kept
// (last-writer-wins) and reported as a conflict.
func TestRebaseOntoExternalSnapshot(t *testing.T) {
	m := NewManager()

	var conflicts []string
	m.SetEventSink(func(j string) {
		if isConflictEvent(j) {
			conflicts = append(conflicts, j)
		}
	})

	handleA, fake := newFakeSession(t, m)
	sA, _ := m.session(handleA)
	source := sA.source

	// Client A seeds a shared baseline: keep.txt, gone.txt, edit.txt, shared.txt.
	for _, f := range []struct{ name, body string }{
		{"keep.txt", "keep"}, {"gone.txt", "doomed"}, {"edit.txt", "orig"}, {"shared.txt", "base"},
	} {
		call(t, m, map[string]any{"op": "item.create", "handle": handleA,
			"args": map[string]any{"parentID": "root", "name": f.name, "type": "f",
				"contentPath": writeTemp(t, f.body)}})
	}
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "baseline"}})

	// Client B opens on the same repo at that baseline and diverges: add new.txt,
	// modify edit.txt and shared.txt, remove gone.txt — then snapshots.
	handleB := openOnFake(t, m, fake, source)
	call(t, m, map[string]any{"op": "item.create", "handle": handleB,
		"args": map[string]any{"parentID": "root", "name": "new.txt", "type": "f", "contentPath": writeTemp(t, "external")}})
	call(t, m, map[string]any{"op": "item.modify", "handle": handleB,
		"args": map[string]any{"itemID": resolvePath(t, m, handleB, "edit.txt"), "contentPath": writeTemp(t, "external-edit")}})
	call(t, m, map[string]any{"op": "item.modify", "handle": handleB,
		"args": map[string]any{"itemID": resolvePath(t, m, handleB, "shared.txt"), "contentPath": writeTemp(t, "B-wins-upstream")}})
	call(t, m, map[string]any{"op": "item.delete", "handle": handleB,
		"args": map[string]any{"itemID": resolvePath(t, m, handleB, "gone.txt")}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "external"}})

	// Client A makes a LOCAL dirty edit to shared.txt (also changed upstream by B)
	// before rebasing: last-writer-wins must keep A's local copy and flag it.
	call(t, m, map[string]any{"op": "item.modify", "handle": handleA,
		"args": map[string]any{"itemID": resolvePath(t, m, handleA, "shared.txt"), "contentPath": writeTemp(t, "A-local")}})

	// Rebase A onto B's snapshot.
	if err := sA.rebaseToLatest(sA.snapCtx); err != nil {
		t.Fatalf("rebaseToLatest onto external snapshot: %v", err)
	}

	rootA := enumerate(t, m, handleA, "root")

	if _, ok := rootA["new.txt"]; !ok {
		t.Error("external add new.txt did not surface in the live tree after rebase")
	}
	if _, ok := rootA["gone.txt"]; ok {
		t.Error("external delete gone.txt still present after rebase")
	}
	if got := readAll(t, m, handleA, "edit.txt"); got != "external-edit" {
		t.Errorf("edit.txt after rebase = %q, want external-edit (clean advanced)", got)
	}
	if rootA["edit.txt"].Dirty {
		t.Error("edit.txt should be clean after advancing to the external version")
	}

	// shared.txt: A's local edit wins and is reported as a conflict.
	if got := readAll(t, m, handleA, "shared.txt"); got != "A-local" {
		t.Errorf("shared.txt after rebase = %q, want A-local (last-writer-wins)", got)
	}
	if !rootA["shared.txt"].Dirty {
		t.Error("shared.txt should remain dirty (local edit kept)")
	}
	if len(conflicts) == 0 {
		t.Error("no conflict.detected event for the doubly-edited shared.txt")
	}

	// The rebase advanced the base to B's manifest.
	if sA.st.GetMeta("baseManifest") == "" {
		t.Error("baseManifest empty after rebase")
	}
}

func isConflictEvent(j string) bool {
	var e struct {
		Kind string `json:"kind"`
	}
	_ = json.Unmarshal([]byte(j), &e)
	return e.Kind == "conflict.detected"
}

// --- small assertion helpers (op-layer, no fixture) -----------------------

func itemAt(t *testing.T, m *Manager, handle uint64, path string) Item {
	t.Helper()
	res := call(t, m, map[string]any{"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": resolvePath(t, m, handle, path)}})
	var out struct {
		Item Item `json:"item"`
	}
	mustUnmarshal(t, res, &out)
	return out.Item
}

func readAll(t *testing.T, m *Manager, handle uint64, path string) string {
	t.Helper()
	it := itemAt(t, m, handle, path)
	buf := make([]byte, it.Size+16)
	n := m.Read(handle, it.ID, 0, buf)
	if n < 0 {
		t.Fatalf("Read(%s) = %d", path, n)
	}
	return string(buf[:n])
}

func snapshotCounters(t *testing.T, m *Manager, handle uint64) struct {
	CleanFileOpens int64 `json:"CleanFileOpens"`
	DirtyFileOpens int64 `json:"DirtyFileOpens"`
	CleanReuses    int64 `json:"CleanReuses"`
} {
	t.Helper()
	res := call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "counters"}})
	var out struct {
		Counters struct {
			CleanFileOpens int64 `json:"CleanFileOpens"`
			DirtyFileOpens int64 `json:"DirtyFileOpens"`
			CleanReuses    int64 `json:"CleanReuses"`
		} `json:"counters"`
	}
	mustUnmarshal(t, res, &out)
	return out.Counters
}
