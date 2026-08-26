package session

// Replaces the pre-prompts/054 historical_test.go: that file's coverage was
// almost entirely for the removed `.snapshots/<ts>/` historical machinery
// (historicalItem, resolveHistEntry, readHistorical, the reported-set-based
// snapshotAnchorValue cold-init, and the "snapshots.*" op-dispatch surface).
// What survives 054 unchanged:
//   - the live-tree `.metadata_never_index` sentinel for `.git` directories
//     (prompts/053) — TestGitDirectoryExposesNeverIndexSentinel below, minus
//     its other half that captured the sentinel in a snapshot and re-checked
//     it through `.snapshots` browsing, which no longer exists;
//   - the working-set op-dispatch surface itself, now "workingset.*" instead
//     of "snapshots.*" — TestOpWorkingSetDispatch below.

import (
	"encoding/json"
	"testing"
)

// TestGitDirectoryExposesNeverIndexSentinel answers prompts/053: live
// investigation (2026-08-17) found the live tree's own git-annex object store
// dominating Spotlight/reconciliation traffic, so the `.metadata_never_index`
// sentinel tactic (prompts/049) applies to any directory literally named
// `.git`, live — a historical (`.snapshots`) counterpart existed pre-054 but
// no longer applies.
func TestGitDirectoryExposesNeverIndexSentinel(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle) // unique throwaway source

	dirResp := call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": ".git", "type": "d"},
	})

	var dirOut struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(dirResp, &dirOut); err != nil {
		t.Fatalf("decode item.create(.git): %v", err)
	}

	gitID := dirOut.Item.ID

	tmp := writeTemp(t, "content")
	call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": gitID, "name": "config", "type": "f", "contentPath": tmp},
	})

	children := enumerateByID(t, m, handle, gitID)

	sentinel, ok := children[neverIndexSentinelName]
	if !ok {
		t.Fatalf(".git enumeration missing %q: %+v", neverIndexSentinelName, children)
	}

	wantID := neverIndexSentinelIDFor(gitID)
	if sentinel.ID != wantID || sentinel.Parent != gitID || sentinel.Type != "f" {
		t.Errorf("sentinel item = %+v", sentinel)
	}

	got := itemGet(t, m, handle, wantID)
	if got.ID != wantID || got.Type != "f" || got.Name != neverIndexSentinelName {
		t.Errorf("item.get(sentinel) = %+v", got)
	}

	buf := make([]byte, 16)
	if n := m.Read(handle, wantID, 0, buf); n != 0 {
		t.Errorf("Read(sentinel) = %d, want 0", n)
	}
}

// TestOpWorkingSetDispatch drives the three "workingset.*" ops through
// Manager.Call itself (not the Session methods directly), so the op-dispatch
// wiring in session.go's Call switch is exercised — the successor to
// TestOpSnapshotsAnchorBaselineChanges now that the working-set feed no
// longer tracks a manifest set.
func TestOpWorkingSetDispatch(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	baselineRes := call(t, m, map[string]any{"op": "workingset.baseline", "handle": handle})

	var baseline struct {
		Items []Item `json:"items"`
	}
	if err := json.Unmarshal(baselineRes, &baseline); err != nil {
		t.Fatal(err)
	}
	if len(baseline.Items) != 0 {
		t.Errorf("workingset.baseline items = %+v, want none", baseline.Items)
	}

	anchorRes := call(t, m, map[string]any{"op": "workingset.anchor", "handle": handle})

	var anchor struct {
		Anchor string `json:"anchor"`
	}
	if err := json.Unmarshal(anchorRes, &anchor); err != nil {
		t.Fatal(err)
	}
	if anchor.Anchor == "" {
		t.Fatal("workingset.anchor returned an empty anchor")
	}

	// No pending item churn: the change feed is empty and the anchor is
	// unchanged.
	changesRes := call(t, m, map[string]any{"op": "workingset.changes", "handle": handle})

	var changes WorkingSetChanges
	if err := json.Unmarshal(changesRes, &changes); err != nil {
		t.Fatal(err)
	}

	if len(changes.Added) != 0 || len(changes.Removed) != 0 {
		t.Errorf("workingset.changes = %+v, want an empty delta", changes)
	}
	if changes.Anchor != anchor.Anchor {
		t.Errorf("workingset.changes anchor = %q, want %q (unchanged, nothing to report)", changes.Anchor, anchor.Anchor)
	}

	// Bad-handle propagation, one per op.
	for _, op := range []string{"workingset.anchor", "workingset.baseline", "workingset.changes"} {
		callExpectError(t, m, map[string]any{"op": op, "handle": uint64(999999)}, CodeBadHandle)
	}
}
