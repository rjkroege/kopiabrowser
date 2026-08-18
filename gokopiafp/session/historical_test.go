package session

// Coverage for gaps identified via `go tool cover -func` in the historical
// (`.snapshots/`) machinery and the working-set change-feed ops:
//
//   - historicalItem / resolveHistEntry: the itemID==SnapshotsID branch, the
//     decodeHistID-failure branch, and the path=="" (timestamp-folder-itself)
//     branch — including the cold s.hist.names cache miss that must fall back
//     to snapshotFolders — were never exercised. Existing tests only ever
//     called item.get on a *leaf* historical file.
//   - readHistorical: only the happy path (offset 0 of a real file) was
//     covered. The decodeHistID failure, resolveHist failure (bad path), and
//     "not a file" branches are reachable against the real P0 fixture; the
//     repo.ReadFile I/O-failure branch needs a fakeRepo with a dangling object.
//   - snapshotAnchorValue: every existing caller seeds the reported set via
//     snapshotsBaseline (or repo.open's first-open seeding) before calling it,
//     so the cold-init branch (reportedSet()==nil, populate from the live
//     repo) was never taken, nor was currentManifestIDs' error propagating.
//   - Manager.Call: "snapshots.anchor", "snapshots.baseline" and
//     "snapshots.changes" were only ever driven via direct Session method
//     calls in other tests, never through the op-dispatch surface itself.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// ------------------------------------------------------- Manager.Call dispatch

// TestOpSnapshotsAnchorBaselineChanges drives the three "snapshots.*" ops
// through Manager.Call itself (not the Session methods directly), so the
// op-dispatch wiring in session.go's Call switch is actually exercised.
func TestOpSnapshotsAnchorBaselineChanges(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	baselineRes := call(t, m, map[string]any{"op": "snapshots.baseline", "handle": handle})

	var baseline struct {
		Items []Item `json:"items"`
	}

	if err := json.Unmarshal(baselineRes, &baseline); err != nil {
		t.Fatal(err)
	}

	if len(baseline.Items) != 3 {
		t.Fatalf("snapshots.baseline items = %d, want 3", len(baseline.Items))
	}

	anchorRes := call(t, m, map[string]any{"op": "snapshots.anchor", "handle": handle})

	var anchor struct {
		Anchor string `json:"anchor"`
	}

	if err := json.Unmarshal(anchorRes, &anchor); err != nil {
		t.Fatal(err)
	}

	if anchor.Anchor == "" {
		t.Fatal("snapshots.anchor returned an empty anchor")
	}

	// Freshly baselined: the change feed against the same live set is empty.
	changesRes := call(t, m, map[string]any{"op": "snapshots.changes", "handle": handle})

	var changes SnapshotChanges
	if err := json.Unmarshal(changesRes, &changes); err != nil {
		t.Fatal(err)
	}

	if len(changes.Added) != 0 || len(changes.Removed) != 0 {
		t.Errorf("snapshots.changes = %+v, want an empty delta", changes)
	}

	if changes.Anchor != anchor.Anchor {
		t.Errorf("snapshots.changes anchor = %q, want %q (unchanged since baseline)", changes.Anchor, anchor.Anchor)
	}

	// Bad-handle propagation, one per op, is dispatch-layer behavior specific
	// to each case statement — verify all three.
	for _, op := range []string{"snapshots.anchor", "snapshots.baseline", "snapshots.changes"} {
		callExpectError(t, m, map[string]any{"op": op, "handle": uint64(999999)}, CodeBadHandle)
	}
}

// ------------------------------------------------------------- historicalItem

// TestHistoricalItemOpSurface covers historicalItem/resolveHistEntry branches
// that TestSnapshotsHistoryTree never reaches: item.get on the `.snapshots`
// container itself, a malformed historical ID, and — the main gap — item.get
// on a timestamp-folder ID directly (path=="", the manifest-root-as-directory
// case), both warm and cold (a session that never enumerated `.snapshots`
// first, so s.hist.names must be backfilled from snapshotFolders).
func TestHistoricalItemOpSurface(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	// itemID == SnapshotsID: the fixed top-level container.
	got := itemGet(t, m, handle, SnapshotsID)
	if got.ID != SnapshotsID || got.Parent != "root" || got.Type != "d" {
		t.Errorf("item.get(%q) = %+v", SnapshotsID, got)
	}

	// A malformed historical ID (has the "snap:" prefix so it routes to the
	// historical path, but no second ":" separating manifestID from path)
	// fails decodeHistID inside historicalItem.
	callExpectError(t, m, map[string]any{
		"op": "item.get", "handle": handle,
		"args": map[string]any{"itemID": "snap:no-second-colon"},
	}, CodeNotFound)

	// Warm path: enumerate .snapshots first (populates s.hist.names), then
	// item.get one of the folder IDs directly — the path=="" branch of both
	// historicalItem and resolveHistEntry.
	folders := enumerate(t, m, handle, SnapshotsID)

	var folder Item
	for _, it := range folders {
		folder = it
		break
	}

	if folder.ID == "" {
		t.Fatal("no snapshot folders to test against")
	}

	warm := itemGet(t, m, handle, folder.ID)

	if warm.ID != folder.ID || warm.Parent != SnapshotsID || warm.Type != "d" || warm.Name != folder.Name {
		t.Errorf("item.get(folder) warm = %+v, want match for folder %+v", warm, folder)
	}

	if warm.ModTime.IsZero() {
		t.Error("item.get(folder) warm: ModTime is zero")
	}

	// Cold path: a fresh Manager/session that has never enumerated
	// `.snapshots`, so s.hist.names is empty and historicalItem must call
	// snapshotFolders itself to learn the folder's name.
	m2 := NewManager()
	h2 := openSession(t, m2, false)

	cold := itemGet(t, m2, h2, folder.ID)

	if cold.Name != folder.Name || cold.Type != "d" || cold.Parent != SnapshotsID {
		t.Errorf("item.get(folder) cold = %+v, want name %q", cold, folder.Name)
	}
}

// TestSnapshotsExposesNeverIndexSentinel answers prompts/049's tactic 1: a
// synthetic, always-present, zero-byte `.metadata_never_index` file inside
// `.snapshots`, on the classic (if unverified-on-current-macOS) theory that
// its presence tells Spotlight's indexer to skip the directory's contents.
func TestSnapshotsExposesNeverIndexSentinel(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	folders := enumerate(t, m, handle, SnapshotsID)

	sentinel, ok := folders[neverIndexSentinelName]
	if !ok {
		t.Fatalf(".snapshots enumeration missing %q: %+v", neverIndexSentinelName, folders)
	}

	if sentinel.ID != neverIndexSentinelID || sentinel.Parent != SnapshotsID || sentinel.Type != "f" {
		t.Errorf("sentinel item = %+v", sentinel)
	}

	got := itemGet(t, m, handle, neverIndexSentinelID)
	if got.ID != neverIndexSentinelID || got.Type != "f" || got.Name != neverIndexSentinelName {
		t.Errorf("item.get(sentinel) = %+v", got)
	}

	buf := make([]byte, 16)
	if n := m.Read(handle, neverIndexSentinelID, 0, buf); n != 0 {
		t.Errorf("Read(sentinel) = %d, want 0 (always empty)", n)
	}
}

// TestGitDirectoryExposesNeverIndexSentinel answers prompts/053: live
// investigation (2026-08-17) found the *live* tree's own git-annex object
// store, not `.snapshots`, dominating Spotlight/reconciliation traffic, so
// the sentinel tactic was generalized from `.snapshots` alone to any
// directory literally named `.git` — live, and (once captured in a
// snapshot) the same directory's historical browsing too.
func TestGitDirectoryExposesNeverIndexSentinel(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)
	retargetSession(t, m, handle) // unique throwaway source, isolates snapshotFolders below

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

	// live: the `.git` directory's own listing includes the sentinel
	children := enumerateByID(t, m, handle, gitID)

	sentinel, ok := children[neverIndexSentinelName]
	if !ok {
		t.Fatalf(".git enumeration missing %q: %+v", neverIndexSentinelName, children)
	}

	wantID := neverIndexSentinelIDFor(gitID)
	if sentinel.ID != wantID || sentinel.Parent != gitID || sentinel.Type != "f" {
		t.Errorf("live sentinel item = %+v", sentinel)
	}

	got := itemGet(t, m, handle, wantID)
	if got.ID != wantID || got.Type != "f" || got.Name != neverIndexSentinelName {
		t.Errorf("item.get(live sentinel) = %+v", got)
	}

	buf := make([]byte, 16)
	if n := m.Read(handle, wantID, 0, buf); n != 0 {
		t.Errorf("Read(live sentinel) = %d, want 0", n)
	}

	// capture it in a snapshot, then confirm the historical tree also gets a
	// sentinel for the `.git` folder once it's browsable there.
	manifestID := forceSnapshot(t, m, handle)
	if manifestID == "" {
		t.Fatal("snapshot did not complete")
	}

	folders := enumerate(t, m, handle, SnapshotsID)

	var histFolderID string

	for _, it := range folders {
		if it.Version == manifestID {
			histFolderID = it.ID
			break
		}
	}

	if histFolderID == "" {
		t.Fatalf("no .snapshots folder for manifest %q: %+v", manifestID, folders)
	}

	histChildren := enumerateByID(t, m, handle, histFolderID)

	histGit, ok := histChildren[".git"]
	if !ok {
		t.Fatalf("snapshot missing .git: %+v", histChildren)
	}

	histGitChildren := enumerateByID(t, m, handle, histGit.ID)

	histSentinel, ok := histGitChildren[neverIndexSentinelName]
	if !ok {
		t.Fatalf("historical .git enumeration missing %q: %+v", neverIndexSentinelName, histGitChildren)
	}

	wantHistID := neverIndexSentinelIDFor(histGit.ID)
	if histSentinel.ID != wantHistID || histSentinel.Parent != histGit.ID || histSentinel.Type != "f" {
		t.Errorf("historical sentinel item = %+v", histSentinel)
	}

	gotHist := itemGet(t, m, handle, wantHistID)
	if gotHist.ID != wantHistID || gotHist.Type != "f" || gotHist.Name != neverIndexSentinelName {
		t.Errorf("item.get(historical sentinel) = %+v", gotHist)
	}

	if n := m.Read(handle, wantHistID, 0, buf); n != 0 {
		t.Errorf("Read(historical sentinel) = %d, want 0", n)
	}
}

// ------------------------------------------------------------- readHistorical

// TestReadHistoricalErrorPaths covers readHistorical's error returns that are
// reachable against the real P0 fixture without a fake: a malformed itemID,
// the `.snapshots` container ID itself (also fails decodeHistID — it doesn't
// share the "snap:" prefix), a path that doesn't exist inside a real manifest,
// and reading a historical directory as if it were a file.
func TestReadHistoricalErrorPaths(t *testing.T) {
	m := NewManager()
	handle := openSession(t, m, false)

	buf := make([]byte, 64)

	for _, id := range []string{"snap:no-second-colon", SnapshotsID} {
		if n := m.Read(handle, id, 0, buf); n != ReadErrNotFound {
			t.Errorf("Read(%q) = %d, want ReadErrNotFound", id, n)
		}
	}

	folders := enumerate(t, m, handle, SnapshotsID)

	var manifestID string
	for _, it := range folders {
		manifestID, _, _ = decodeHistID(it.ID)
		break
	}

	if manifestID == "" {
		t.Fatal("no snapshot folders to test against")
	}

	badPath := encodeHistID(manifestID, "does/not/exist.txt")
	if n := m.Read(handle, badPath, 0, buf); n != ReadErrNotFound {
		t.Errorf("Read(nonexistent path) = %d, want ReadErrNotFound", n)
	}

	// A directory entry (the "docs" fixture dir) read as a file.
	var anyFolder Item
	for _, it := range folders {
		anyFolder = it
		break
	}

	inside := enumerateByID(t, m, handle, anyFolder.ID)

	docs, ok := inside["docs"]
	if !ok {
		t.Fatal("fixture missing docs/ under the snapshot folder")
	}

	if n := m.Read(handle, docs.ID, 0, buf); n != ReadErrNotFile {
		t.Errorf("Read(directory) = %d, want ReadErrNotFile", n)
	}
}

// TestReadHistoricalIOError drives readHistorical's repo.ReadFile failure
// branch (ReadErrIO), which the real fixture repo has no cheap way to
// provoke: a fakeRepo manifest whose file entry points at an ObjectID that
// was deliberately never added to fake.files (a "dangling" reference,
// modeling e.g. a GC race against a historical read).
func TestReadHistoricalIOError(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	danglingOID := mintOID('f', []byte("ghost-content"))
	fileEntry := fileEntryJSON("ghost.txt", danglingOID, 5, time.Now())

	dirOID := mintOID('d', fileEntry)

	fake.mu.Lock()
	fake.dirs[dirOID.String()] = [][]byte{fileEntry}
	fake.seq++
	manifestID := fmt.Sprintf("s%03d", fake.seq)
	fake.snaps = append(fake.snaps, gokopiafp.ManifestInfo{
		ID:        manifestID,
		Source:    "test-dangling-source",
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", dirOID),
	})
	fake.mu.Unlock()

	itemID := encodeHistID(manifestID, "ghost.txt")

	buf := make([]byte, 16)
	if n := m.Read(handle, itemID, 0, buf); n != ReadErrIO {
		t.Fatalf("Read(dangling object) = %d, want ReadErrIO", n)
	}
}

// ------------------------------------------------------- snapshotAnchorValue

// TestSnapshotAnchorValueColdInit exercises the branch every other test
// accidentally short-circuits: on a session whose reported set was never
// seeded (bypassing both repo.open's first-open seeding and an explicit
// snapshots.baseline call), snapshotAnchorValue must initialize the reported
// set from the live repo itself, and must propagate a listing failure.
func TestSnapshotAnchorValueColdInit(t *testing.T) {
	fake := newFakeRepo()
	source := "test@kopiabrowser:/fake/" + t.Name()

	rootOID := mintOID('d', nil)
	fake.dirs[rootOID.String()] = nil
	fake.seq++

	seed := gokopiafp.ManifestInfo{
		ID:        fmt.Sprintf("s%03d", fake.seq),
		Source:    source,
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", rootOID),
	}
	fake.snaps = append(fake.snaps, seed)

	rec := stats.New()

	newStore := func(dir string) *store.Store {
		st, err := store.Open(dir+"/store", rec)
		if err != nil {
			t.Fatal(err)
		}

		if err := st.Hydrate(seed.RootEntry, seed.ID, seed.StartTime); err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { st.Close() }) //nolint:errcheck

		return st
	}

	ctx := contextForTest()

	// Cold init: reportedSet starts nil (no open-time seeding, no baseline
	// call), so snapshotAnchorValue must populate it from currentManifestIDs.
	s := &Session{repo: fake, st: newStore(t.TempDir()), rec: rec, source: source, hist: newHistCache()}

	if got := s.reportedSet(); got != nil {
		t.Fatalf("reportedSet should start nil, got %v", got)
	}

	anchor, err := s.snapshotAnchorValue(ctx)
	if err != nil {
		t.Fatalf("snapshotAnchorValue (cold): %v", err)
	}

	if anchor == "" {
		t.Error("snapshotAnchorValue (cold) returned an empty anchor")
	}

	if got := s.reportedSet(); len(got) != 1 || got[0] != seed.ID {
		t.Errorf("cold init did not seed the reported set from the live repo: %v", got)
	}

	// Error propagation: a listing failure on the cold path must surface, not
	// be swallowed.
	s2 := &Session{repo: fake, st: newStore(t.TempDir()), rec: rec, source: source, hist: newHistCache()}

	fake.mu.Lock()
	fake.failList = errors.New("simulated backend outage")
	fake.mu.Unlock()

	if _, err := s2.snapshotAnchorValue(ctx); err == nil {
		t.Fatal("snapshotAnchorValue (cold, listing fails): expected an error")
	}
}

// TestOpSnapshotsErrorPropagation covers the Call-level error-wrapping branch
// for each of the three "snapshots.*" ops — distinct from the Session-method
// error-return tests above, since Call wraps each result in its own
// errResponse(CodeOpFailed, ...) closure that nothing had driven before. A raw
// fakeRepo session is registered directly with the Manager (bypassing
// openOnFake's open-time reported-set seeding) so failList is already active
// before the very first op reaches it.
func TestOpSnapshotsErrorPropagation(t *testing.T) {
	m := NewManager()

	fake := newFakeRepo()
	source := "test@kopiabrowser:/fake/" + t.Name()

	rootOID := mintOID('d', nil)
	fake.dirs[rootOID.String()] = nil
	fake.seq++

	seed := gokopiafp.ManifestInfo{
		ID:        fmt.Sprintf("s%03d", fake.seq),
		Source:    source,
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", rootOID),
	}
	fake.snaps = append(fake.snaps, seed)

	rec := stats.New()

	st, err := store.Open(t.TempDir()+"/store", rec)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(seed.RootEntry, seed.ID, seed.StartTime); err != nil {
		t.Fatal(err)
	}

	s := &Session{repo: fake, st: st, rec: rec, source: source, hist: newHistCache()}
	s.emit = m.emit
	s.snapCtx, s.snapCancel = context.WithCancel(context.Background())
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot)

	m.mu.Lock()
	m.next++
	handle := m.next
	m.sessions[handle] = s
	m.mu.Unlock()

	t.Cleanup(func() { s.close(context.Background()) })

	// Set failList before any op runs, so even the cold-init path inside
	// snapshotAnchorValue fails rather than succeeding once and caching.
	fake.mu.Lock()
	fake.failList = errors.New("simulated backend outage")
	fake.mu.Unlock()

	callExpectError(t, m, map[string]any{"op": "snapshots.anchor", "handle": handle}, CodeOpFailed)
	callExpectError(t, m, map[string]any{"op": "snapshots.baseline", "handle": handle}, CodeOpFailed)
	callExpectError(t, m, map[string]any{"op": "snapshots.changes", "handle": handle}, CodeOpFailed)
}

// TestSnapshotsChangesRebaseFailureNonFatal covers snapshotsChanges' handling
// of a failing rebaseToLatest: the failure is logged but must not abort the
// change feed on its own — the very next call (currentManifestIDs) shares the
// same fakeRepo failure mode, so this also exercises snapshotsChanges'
// currentManifestIDs error return in the same test.
func TestSnapshotsChangesRebaseFailureNonFatal(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	ctx := contextForTest()

	if _, err := s.snapshotsBaseline(ctx); err != nil {
		t.Fatalf("baseline: %v", err)
	}

	// ListSnapshotManifests backs both rebaseToLatest's LatestSnapshot call and
	// snapshotsChanges' own currentManifestIDs call — failing it makes
	// rebaseToLatest fail (logged, non-fatal) and then makes snapshotsChanges
	// itself return the error from currentManifestIDs.
	fake.mu.Lock()
	fake.failList = errors.New("simulated backend outage")
	fake.mu.Unlock()

	if _, err := s.snapshotsChanges(ctx); err == nil {
		t.Fatal("snapshotsChanges: expected the currentManifestIDs failure to propagate")
	}
}
