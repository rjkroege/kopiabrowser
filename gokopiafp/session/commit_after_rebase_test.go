package session

// prompts/165 (found by group B of prompts/164 on the guest): a session's
// upload handle is opened once and, outside the subpath path, never
// refreshed. After a rebase onto another client's snapshot, the overlay
// holds clean entries whose objects that client wrote, which the upload
// handle's index doesn't know, so every commit failed with "uploading:
// object not found" until the session reopened. Real repository: the fake
// has no per-handle index.

import (
	"encoding/json"
	"testing"
	"time"
)

func TestCommitAfterRebaseOntoAnotherClientsSnapshot(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	ctx := contextForTest()

	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "seed", s.rec); err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	d := createDir(t, m, handle, "root", "c1")
	createFile(t, m, handle, d.ID, "f1", "one")

	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "base", s.rec); err != nil {
		t.Fatalf("base snapshot: %v", err)
	}

	// Client B: its own repository connection (another Mac, or the CLI).
	m2 := NewManager()

	var opened struct {
		Handle uint64 `json:"handle"`
	}

	if err := json.Unmarshal(call(t, m2, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword,
			"source": s.source, "stateDir": t.TempDir(),
		},
	}), &opened); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { call(t, m2, map[string]any{"op": "repo.close", "handle": opened.Handle}) })

	bDir, ok := enumerate(t, m2, opened.Handle, "root")["c1"]
	if !ok {
		t.Fatal("client B does not see c1")
	}

	createFile(t, m2, opened.Handle, bDir.ID, "ext.txt", "written by B "+time.Now().String())
	call(t, m2, map[string]any{"op": "snapshot.create", "handle": opened.Handle,
		"args": map[string]any{"trigger": "client B"}})

	if err := s.rebaseToLatest(ctx); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}

	if _, ok := enumerate(t, m, handle, d.ID)["ext.txt"]; !ok {
		t.Fatal("the rebase did not bring B's ext.txt")
	}

	createFile(t, m, handle, d.ID, "new.txt", "local after the rebase")

	if _, err := s.repo.CreateSnapshot(ctx, s.st, s.source, "after rebase", s.rec); err != nil {
		t.Fatalf("commit after a rebase onto another client's snapshot: %v", err)
	}

	if n := s.st.DirtyCount(); n != 0 {
		t.Errorf("%d records still modified after the commit", n)
	}
}
