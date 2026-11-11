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
	"strings"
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
	checkNeverIndexSentinelMetadata(t, "dir.enumerate", sentinel, gitID)
	checkNeverIndexSentinelMetadata(t, "item.get", itemGet(t, m, handle, wantID), gitID)

	buf := make([]byte, 16)
	if n := m.Read(handle, wantID, 0, buf); n != 0 {
		t.Errorf("Read(sentinel) = %d, want 0", n)
	}
}

// TestNeverIndexSentinelModifyAndDeleteSucceed answers prompts/085's Bug 2:
// opItemModify and opItemDelete must treat the synthetic
// `.metadata_never_index` sentinel the same way opItemGet already does — a
// benign no-op success, not a spurious `not-found`/`op-failed` error every
// time something (Spotlight metadata sync, most likely) touches it. Before
// this fix, item.modify returned CodeNotFound (a one-shot spurious error,
// not a storm) and item.delete would have fallen through to the same
// unthrottled-retry-storm misclassification prompts/074/085 already fixed
// for other triggers, since Store.Delete's "unknown item" error isn't one of
// opItemDelete's specially-classified permanent codes.
func TestNeverIndexSentinelModifyAndDeleteSucceed(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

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

	sentinelID := neverIndexSentinelIDFor(dirOut.Item.ID)

	modifyResp := call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": sentinelID, "newName": "irrelevant.txt"},
	})

	var modifyOut struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(modifyResp, &modifyOut); err != nil {
		t.Fatalf("decode item.modify(sentinel): %v", err)
	}

	if modifyOut.Item.ID != sentinelID || modifyOut.Item.Name != neverIndexSentinelName {
		t.Errorf("item.modify(sentinel) = %+v, want the unchanged sentinel item", modifyOut.Item)
	}
	checkNeverIndexSentinelMetadata(t, "item.modify", modifyOut.Item, dirOut.Item.ID)

	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": sentinelID},
	})

	// The sentinel is synthesized fresh on every lookup, not stored — it
	// must still be there after the no-op "delete".
	got := itemGet(t, m, handle, sentinelID)
	if got.ID != sentinelID || got.Name != neverIndexSentinelName {
		t.Errorf("item.get(sentinel) after delete = %+v, want it still present", got)
	}
}

// TestNeverIndexSentinelOnlyUnderLiveGitDirectory pins prompts/164 decision
// 20 (146 D1): item.get and item.modify answer the sentinel only while its
// parent is a live directory named `.git`, the same rule dir.enumerate lists
// it by, and `not-found` otherwise (I1, I3). Before, any
// `<id>/.metadata_never_index` answered the sentinel.
func TestNeverIndexSentinelOnlyUnderLiveGitDirectory(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle)

	mkdir := func(parent, name string) string {
		t.Helper()

		return itemFrom(t, call(t, m, map[string]any{
			"op": "item.create", "handle": handle,
			"args": map[string]any{"parentID": parent, "name": name, "type": "d"},
		})).ID
	}

	get := func(id string) map[string]any {
		return map[string]any{"op": "item.get", "handle": handle, "args": map[string]any{"itemID": id}}
	}

	modify := func(id string) map[string]any {
		return map[string]any{"op": "item.modify", "handle": handle, "args": map[string]any{"itemID": id, "newName": "x"}}
	}

	expectGone := func(label, parentID string) {
		t.Helper()

		id := neverIndexSentinelIDFor(parentID)
		if _, ok := enumerateByID(t, m, handle, parentID)[neverIndexSentinelName]; ok {
			t.Fatalf("%s: dir.enumerate still lists the sentinel", label)
		}

		callExpectError(t, m, get(id), CodeNotFound)
		callExpectError(t, m, modify(id), CodeNotFound)
	}

	// Live `.git`: answered, and identical to the listing.
	gitID := mkdir("root", ".git")
	checkNeverIndexSentinelMetadata(t, "item.get", itemGet(t, m, handle, neverIndexSentinelIDFor(gitID)), gitID)

	// A parent that never existed.
	callExpectError(t, m, get(neverIndexSentinelIDFor("i-never-allocated")), CodeNotFound)
	callExpectError(t, m, modify(neverIndexSentinelIDFor("i-never-allocated")), CodeNotFound)

	// A live directory not named `.git` (the root, a plain directory).
	expectGone("root", "root")
	expectGone("plain directory", mkdir("root", "plain"))

	// A file named `.git` (a git worktree's pointer file).
	gitFile := itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": mkdir("root", "wt"), "name": ".git", "type": "f", "contentPath": writeTemp(t, "gitdir: x")},
	})).ID
	callExpectError(t, m, get(neverIndexSentinelIDFor(gitFile)), CodeNotFound)
	callExpectError(t, m, modify(neverIndexSentinelIDFor(gitFile)), CodeNotFound)

	// `.git` renamed away.
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": gitID, "newName": "was-git"},
	})
	expectGone("renamed away", gitID)

	// `.git` deleted.
	deadGit := mkdir(mkdir("root", "repo2"), ".git")
	itemGet(t, m, handle, neverIndexSentinelIDFor(deadGit))
	call(t, m, deleteItemReq(handle, deadGit, true))
	callExpectError(t, m, get(neverIndexSentinelIDFor(deadGit)), CodeNotFound)
	callExpectError(t, m, modify(neverIndexSentinelIDFor(deadGit)), CodeNotFound)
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

// checkNeverIndexSentinelMetadata checks every field fileproviderd sees on
// the sentinel. A zero ModTime reached it as year 0001 and set off a
// modifyItem loop every 200 ms (prompts/119), so each must be a valid,
// fixed value.
func checkNeverIndexSentinelMetadata(t *testing.T, path string, it Item, parentID string) {
	t.Helper()

	if it.ID != neverIndexSentinelIDFor(parentID) || it.Parent != parentID ||
		it.Name != neverIndexSentinelName || it.Type != "f" {
		t.Errorf("%s: sentinel identity = %+v", path, it)
	}

	if it.Size != 0 || it.Dirty || it.Uploading || it.SymlinkTarget != "" ||
		it.PackageType != "" || len(it.Xattrs) != 0 {
		t.Errorf("%s: sentinel = %+v, want an empty, clean, plain file", path, it)
	}

	if it.ModTime.IsZero() || it.ModTime.Year() < 2001 || !it.ModTime.Equal(neverIndexSentinelModTime) {
		t.Errorf("%s: sentinel modTime = %v, want %v", path, it.ModTime, neverIndexSentinelModTime)
	}

	if it.Mode != 0o644 {
		t.Errorf("%s: sentinel mode = %o, want 644", path, it.Mode)
	}

	if !it.UnderGit {
		t.Errorf("%s: sentinel underGit = false, want true", path)
	}

	if it.Version != neverIndexSentinelVersion {
		t.Errorf("%s: sentinel version = %q, want %q", path, it.Version, neverIndexSentinelVersion)
	}

	// The JSON Swift decodes: modTime must not be Go's zero time.
	raw, err := json.Marshal(it)
	if err != nil {
		t.Fatalf("%s: marshal sentinel: %v", path, err)
	}

	if strings.Contains(string(raw), "0001-01-01") {
		t.Errorf("%s: sentinel JSON %s carries a zero time", path, raw)
	}
}
