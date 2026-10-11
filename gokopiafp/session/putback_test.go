package session

// "Put Back" grafts an item out of a pinned-manifest read-only domain
// ("Restore from…", prompts/054) into its sibling read-write domain's mutable
// top WITHOUT materializing it: the content is already in the
// content-addressed repo, so the graft is a metadata-only reference to the
// existing ObjectID. A Finder copy downloads and re-uploads every byte;
// put-back does neither.
//
// Before prompts/054, source and destination were the same session (the
// `.snapshots/<ts>/` subtree lived alongside the live tree). Since 054 they
// are two separate sessions for the same underlying source; since prompts/064
// direction 7, the op itself is two separate calls — history.putback.resolve
// against the pinned read-only session, history.putback.accept against the
// read-write session — because in production those two sessions live in two
// different OS processes with no shared Manager at all. These tests still
// run both calls against one Manager (Go tests have no process boundary to
// exercise), via the putBack helper below, the same way opPutBack's tests
// always have — only the two-call shape changed, not what's being verified.
//
// Because the mutable top is itself derived from a recent snapshot, putting
// back an item that is still present with identical content is a no-op — it
// must not spawn a spurious "(restored)" duplicate; only a genuinely
// different version is disambiguated.

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats/statstest"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// openPinned opens a read-only session pinned to manifestID for source,
// registered on the same Manager as the read-write session put-back grafts
// into — the cross-domain setup prompts/054 replaced same-session
// `.snapshots` put-back with.
func openPinned(t *testing.T, m *Manager, source, manifestID string) uint64 {
	t.Helper()

	res := call(t, m, map[string]any{
		"op": "repo.open",
		"args": map[string]any{
			"configPath": testConfig, "password": testPassword, "source": source,
			"stateDir": t.TempDir(), "readOnly": true, "manifestID": manifestID,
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

	return out.Handle
}

// histFileAtPath descends a slash path from a pinned session's container
// (typically "root") to a specific item, faulting in each intermediate
// directory via enumerate.
func histFileAtPath(t *testing.T, m *Manager, handle uint64, containerID, path string) Item {
	t.Helper()

	cur := containerID
	comps := strings.Split(path, "/")

	for i, comp := range comps {
		kids := enumerate(t, m, handle, cur)

		it, ok := kids[comp]
		if !ok {
			t.Fatalf("%q not found under %q (component %q): %+v", path, containerID, comp, kids)
		}

		if i == len(comps)-1 {
			return it
		}

		cur = it.ID
	}

	return Item{}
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

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Delete it from the live top so the graft lands with no clashing live item.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID},
	})

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)

	histFile, ok := enumerate(t, m, pinnedHandle, "root")["putme.txt"]
	if !ok {
		t.Fatal("putme.txt not found in the pinned manifest")
	}
	if histFile.Version == "" {
		t.Fatal("pinned file has no ObjectID version")
	}

	fetchBefore := statstest.Aggregates(statsLog.Snapshot())["fetch"].Count

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

	// No clash, so the name is unchanged, and the graft is a clean reference to
	// the SAME ObjectID — not a rebuilt, re-hashed copy.
	if graft.Name != "putme.txt" {
		t.Errorf("graft name = %q; want unchanged putme.txt (no live clash)", graft.Name)
	}
	if graft.Version != histFile.Version {
		t.Errorf("grafted version = %q; want the pinned ObjectID %q", graft.Version, histFile.Version)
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

	// prompts/069: the graft must be tracked in the store's own modified/
	// DirtyCount accounting immediately after accept — this is the
	// classification gap Store.Graft (not Register) exists to fix.
	if rec, ok := s.st.Get(graft.ID); !ok || !rec.Modified() {
		t.Errorf("grafted record not Modified() right after accept: %+v, ok=%v", rec, ok)
	}
	if got := s.st.DirtyCount(); got == 0 {
		t.Error("DirtyCount() == 0 right after put-back accept; the graft is invisible to modified tracking (prompts/069)")
	}

	// The graft is announced to Finder (the destination domain) through the
	// working-set change feed (per-directory enumerateChanges is a no-op), so
	// it must be marked changed there.
	if !drainedContains(s, graft.ID) {
		t.Errorf("graft %q was not marked for the destination's working-set change feed", graft.ID)
	}

	// The following snapshot pins the graft by reference: no file content is
	// opened, hashed, or uploaded.
	snap2, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("CreateSnapshot: %v", err)
	}
	if snap2.Counters.DirtyFileOpens != 0 {
		t.Errorf("DirtyFileOpens = %d; want 0 (nothing hashed)", snap2.Counters.DirtyFileOpens)
	}
	if snap2.Counters.CleanFileOpens != 0 {
		t.Errorf("CleanFileOpens = %d; want 0 (nothing materialized)", snap2.Counters.CleanFileOpens)
	}
	if snap2.Counters.CleanReuses == 0 {
		t.Error("CleanReuses = 0; the put-back file should have been reused by reference")
	}

	// prompts/069: cmd/actionaudit correlates its repo diff against exactly
	// this "[snapshot] modified going into upload" log line
	// (createsnapshot.go) — without it, the graft's appearance in the new
	// manifest has no logged cause and actionaudit reports it UNEXPLAINED,
	// which is the original live symptom this whole fix exists for.
	if want := fmt.Sprintf("id=%q", graft.ID); !strings.Contains(statsLog.Snapshot().String(), want) {
		t.Errorf("no %q in the snapshot log for the grafted item; cmd/actionaudit would report it UNEXPLAINED", want)
	}
}

func TestPutBackIdenticalContentIsNoOp(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s, _ := m.session(handle)

	// Pin to the manifest the mutable top is built on: its items are
	// byte-for-byte identical to the live tree, so putting one back is a no-op.
	pinnedHandle := openPinned(t, m, testSource, s.st.GetMeta("baseManifest"))

	histFile := findHistFile(t, m, pinnedHandle, "root")
	if histFile.ID == "" {
		t.Fatal("no file to put back")
	}

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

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

// findHistFile descends a pinned session's tree from containerID to the first
// file it finds. Directory metadata only — content is never materialized.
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

// TestPutBackRejectsWrongSessionKind covers the two ways a put-back call can
// target the wrong kind of session, one per op (prompts/064 direction 7
// split resolve from accept): history.putback.resolve only makes sense
// against a pinned read-only mount, and history.putback.accept only makes
// sense against a read-write session. (Before the split, a third case lived
// here too — a solitary read-only session with no open read-write sibling —
// but "is there a sibling to graft into" is no longer a question Go answers
// at all: the caller, Swift's Extension.swift, now decides that from the
// App-Group-shared DomainConfig mount table *before* ever calling into Go,
// and simply never invokes accept if there's nowhere to send it.)
func TestPutBackRejectsWrongSessionKind(t *testing.T) {
	m := NewManager()

	rwHandle := openSession(t, m, false)
	root := enumerate(t, m, rwHandle, "root")
	callExpectError(t, m, map[string]any{
		"op": "history.putback.resolve", "handle": rwHandle,
		"args": map[string]any{"itemID": root["README.txt"].ID},
	}, CodeInvalidRequest)

	roHandle := openSession(t, m, true)
	roRoot := enumerate(t, m, roHandle, "root")
	resolved := resolvePutBack(t, m, roHandle, roRoot["README.txt"].ID)
	callExpectError(t, m, map[string]any{
		"op": "history.putback.accept", "handle": roHandle,
		"args": map[string]any{"dirPath": resolved.DirPath, "dirEntry": resolved.DirEntry},
	}, CodeReadOnly)
}

// TestPutBackResolveRootStillRejectedForDirectoryRootedSource is a
// regression check for the ordinary case opPutBackResolve's RootID guard
// exists for: an ordinary directory-rooted domain has no single destination
// to put its whole root back to (prompts/061's fix only widened the guard
// for a file/symlink root, not removed it).
func TestPutBackResolveRootStillRejectedForDirectoryRootedSource(t *testing.T) {
	m := NewManager()

	roHandle := openSession(t, m, true)
	callExpectError(t, m, map[string]any{
		"op": "history.putback.resolve", "handle": roHandle,
		"args": map[string]any{"itemID": "root"},
	}, CodeInvalidRequest)
}

// TestPutBackResolveRootAllowedForFileRootedSource covers prompts/061's
// workaround for a kopia source whose snapshot root is a single file, not a
// directory (060's finding): such a domain can never be mounted (root
// enumeration always calls ReadDir), so the picker's only way to restore it
// is to resolve the root item itself, and (for the materialize/download
// fallback path) to read the root item's content directly. Store.Hydrate
// used to force-set the RootID Record's Type to "d" regardless of the
// entry's real type; opPutBackResolve was fixed to key off the decoded
// rec.Base DirEntry instead (never trusting rec.Type for the root), but
// Manager.Read — the kfp_read path FileRootedPutBack.swift's materialize
// fallback drives — DOES trust rec.Type (`rec.Type != "f"` ->
// ReadErrNotFile), so it kept failing live ("read--4: kfp_read failed with
// -4") until Store.Hydrate itself was fixed to set the root Record's Type
// from the DirEntry's own Type instead of hardcoding directory. This test
// covers both the resolve and the read path against the same file-rooted
// store.
func TestPutBackResolveRootAllowedForFileRootedSource(t *testing.T) {
	m := NewManager()

	// Borrow a real, repo-format-valid DirEntry (ObjectID and all) from an
	// existing fixture file rather than hand-fabricating one — only the
	// Type/Name are what this test cares about.
	roHandle := openSession(t, m, true)
	roRoot := enumerate(t, m, roHandle, "root")
	fileItem, ok := roRoot["README.txt"]
	if !ok {
		t.Fatal("fixture missing README.txt")
	}

	ros, ok := m.session(roHandle)
	if !ok {
		t.Fatal("no session")
	}

	rec, ok := ros.st.Get(fileItem.ID)
	if !ok || rec.Base == nil {
		t.Fatal("README.txt has no base DirEntry")
	}

	de, err := gokopiafp.DecodeDirEntry(rec.Base)
	if err != nil {
		t.Fatal(err)
	}

	de.Name = "single-file-source-root"

	deJSON, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		t.Fatal(err)
	}

	st, err := store.Open(t.TempDir(), stats.New())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	if err := st.Hydrate(deJSON, "", "fake-file-rooted-manifest", time.Now()); err != nil {
		t.Fatal(err)
	}

	m.mu.Lock()
	m.next++
	fileHandle := m.next
	// repo/rec borrowed from the real session opened above (roHandle) — this
	// store's root DirEntry references a real object in that same
	// repository, and Manager.Read needs both a repoBackend to stream
	// content from and a stats.Recorder to log the fetch.
	m.sessions[fileHandle] = &Session{st: st, readOnly: true, repo: ros.repo, rec: ros.rec}
	m.mu.Unlock()

	resolved := resolvePutBack(t, m, fileHandle, "root")
	if resolved.DirPath != "" {
		t.Errorf("dirPath = %q, want empty (destination top level)", resolved.DirPath)
	}
	if resolved.DirEntry == "" {
		t.Error("dirEntry is empty")
	}

	// The materialize/download fallback path (FileRootedPutBack.swift) reads
	// the root item's content directly via kfp_read/Manager.Read — this must
	// not return ReadErrNotFile the way it did before Store.Hydrate was
	// fixed to stop hardcoding the root Record's Type to directory.
	want, err := os.ReadFile(testRepoDir + "/source/README.txt")
	if err != nil {
		t.Fatal(err)
	}

	buf := make([]byte, len(want)+16)

	n := m.Read(fileHandle, "root", 0, buf)
	if n != int64(len(want)) || string(buf[:n]) != string(want) {
		t.Errorf("Read(file-rooted root) = %d bytes %q, want %d bytes matching README.txt", n, buf[:max(n, 0)], len(want))
	}
}

func TestPutBackMissingItemID(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s, _ := m.session(handle)
	pinnedHandle := openPinned(t, m, testSource, s.st.GetMeta("baseManifest"))

	callExpectError(t, m, map[string]any{
		"op": "history.putback.resolve", "handle": pinnedHandle,
		"args": map[string]any{}, // no itemID at all
	}, CodeInvalidRequest)
}

// TestPutBackIntoExistingDirectory puts a file back under a destination
// directory ("docs") that is already live and already registered in the
// store, exercising tipDirForPath's non-empty-path loop via its "found,
// descend into an existing directory" branch (as opposed to the dirPath==""
// root shortcut every other put-back test takes).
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

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Remove the live copy so put-back has nothing to collide with.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": created.ID},
	})

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)
	histFile := histFileAtPath(t, m, pinnedHandle, "root", "docs/indocs.txt")

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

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

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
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

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)
	histFile := histFileAtPath(t, m, pinnedHandle, "root", "a/b/nested.txt")

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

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

	// Regression check for prompts/062 bug 1: dir.enumerate alone (above)
	// proves the recreated directories exist in the store, but a real Finder
	// client only learns about a new item through the working-set change
	// feed (per-directory enumerateChanges is a no-op) — so both recreated
	// directories, not just the graft leaf, must be in it.
	drained := s.drainItemUpdates()
	for _, want := range []string{newA.ID, newB.ID} {
		found := false
		for _, d := range drained {
			if d == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("drainItemUpdates() = %v; missing recreated dir %q", drained, want)
		}
	}
}

// TestPutBackAutoCreatesOnlyMissingDirs is TestPutBackAutoCreatesMissingDirs's
// partial-hierarchy sibling (prompts/062): only the deepest directory is
// missing, so tipDirForPath must recreate exactly that one component and
// leave the still-live ancestor completely alone — not touch its ID, and not
// mark it changed again in the working-set feed (only the genuinely new
// directory and the graft leaf belong there). Guards against a bug-1 fix that
// overcorrects into marking the whole ancestor chain changed unconditionally.
func TestPutBackAutoCreatesOnlyMissingDirs(t *testing.T) {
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
	putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": b.ID, "name": "nested.txt", "type": "f", "contentPath": tmp},
	}))

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	// Delete only "b" (recursively — it still has "nested.txt" as a local
	// child). "a" stays live and untouched.
	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": b.ID, "recursive": true},
	})

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)
	histFile := histFileAtPath(t, m, pinnedHandle, "root", "a/b/nested.txt")

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

	// "a" must be the SAME record — never recreated.
	root := enumerate(t, m, handle, "root")
	stillA, ok := root["a"]
	if !ok || stillA.ID != a.ID {
		t.Fatalf("\"a\" changed identity: got %+v, want original ID %q", stillA, a.ID)
	}

	newB := enumerate(t, m, handle, a.ID)["b"]
	if newB.ID == "" {
		t.Fatal("put-back did not recreate directory \"b\"")
	}
	if newB.ID == b.ID {
		t.Errorf("recreated \"b\" reused the deleted record's ID %q; want a fresh one", b.ID)
	}

	if graft.Parent != newB.ID {
		t.Errorf("graft parent = %q; want recreated dir %q", graft.Parent, newB.ID)
	}

	// Only the genuinely new directory and the graft leaf are announced —
	// "a" was never touched, so it must not be re-marked changed.
	drained := s.drainItemUpdates()
	want := map[string]bool{newB.ID: true, graft.ID: true}
	if len(drained) != len(want) {
		t.Errorf("drainItemUpdates() = %v; want exactly %v", drained, want)
	}
	for _, d := range drained {
		if !want[d] {
			t.Errorf("drainItemUpdates() unexpectedly includes %q", d)
		}
	}
}

// TestPutBackDirectoryIsLazy puts back a DIRECTORY (not a leaf file) that has
// its own children in the pinned-manifest domain, and confirms the graft is
// base-backed but registers no children eagerly — put-back must behave like
// enumeration/resolveOrFaultChild's one-level-at-a-time laziness, not walk and
// register the whole subtree up front (prompts/062).
func TestPutBackDirectoryIsLazy(t *testing.T) {
	m := NewManager()

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle)
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // snapshot manually

	gallery := putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": "gallery", "type": "d"},
	}))
	putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": gallery.ID, "name": "one.txt", "type": "f", "contentPath": writeTemp(t, "one\n")},
	}))
	putResult(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": gallery.ID, "name": "two.txt", "type": "f", "contentPath": writeTemp(t, "two\n")},
	}))

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	call(t, m, map[string]any{
		"op": "item.delete", "handle": handle,
		"args": map[string]any{"itemID": gallery.ID, "recursive": true},
	})

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)
	histDir := histFileAtPath(t, m, pinnedHandle, "root", "gallery")

	graft := putBack(t, m, pinnedHandle, handle, histDir.ID)

	rec, ok := s.st.Get(graft.ID)
	if !ok {
		t.Fatal("grafted directory record not found")
	}
	if rec.Base == nil {
		t.Error("grafted directory has no Base; want base-backed (same ObjectID as source)")
	}
	if rec.Dirty {
		t.Error("grafted directory is dirty; put-back must land clean")
	}

	if kids := s.st.ChildrenOf(graft.ID); len(kids) != 0 {
		t.Errorf("ChildrenOf(%q) = %v immediately after graft; want none until something enumerates it", graft.ID, kids)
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

	snap, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot: %v", err)
	}

	pinnedHandle := openPinned(t, m, s.source, snap.Manifest.ID)
	histFile := histFileAtPath(t, m, pinnedHandle, "root", "block/nested.txt")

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

	// Resolve succeeds (it only ever touches the pinned session's own store,
	// which the blocking file never entered); the failure this test exists
	// to exercise is in tipDirForPath, reached only by accept.
	resolved := resolvePutBack(t, m, pinnedHandle, histFile.ID)
	callExpectError(t, m, map[string]any{
		"op": "history.putback.accept", "handle": handle,
		"args": map[string]any{"dirPath": resolved.DirPath, "dirEntry": resolved.DirEntry},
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

	snap1, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec)
	if err != nil {
		t.Fatalf("seed snapshot 1: %v", err)
	}

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.ID, "contentPath": writeTemp(t, "v2\n")},
	})

	if _, err := s.repo.CreateSnapshot(contextForTest(), s.st, s.source, "manual", s.rec); err != nil {
		t.Fatalf("seed snapshot 2: %v", err)
	}

	pinnedHandle := openPinned(t, m, s.source, snap1.Manifest.ID)

	// Root already has "collide.txt" registered locally (from item.create
	// above), so the collision check below hits resolveOrFaultChild's direct
	// ChildID branch rather than faulting the name in from the repo.
	liveBefore := enumerate(t, m, handle, "root")["collide.txt"]

	histFile := enumerate(t, m, pinnedHandle, "root")["collide.txt"]
	if histFile.Version == liveBefore.Version {
		t.Fatal("test setup: pinned and live versions should differ")
	}

	graft := putBack(t, m, pinnedHandle, handle, histFile.ID)

	if want := "collide (restored).txt"; graft.Name != want {
		t.Errorf("graft name = %q; want disambiguated %q", graft.Name, want)
	}
	if graft.Version != histFile.Version {
		t.Errorf("graft version = %q; want the older pinned version %q", graft.Version, histFile.Version)
	}

	// The live v2 copy must be untouched.
	liveAfter := enumerate(t, m, handle, "root")["collide.txt"]
	if liveAfter.Version != liveBefore.Version {
		t.Errorf("live collide.txt changed: %q -> %q", liveBefore.Version, liveAfter.Version)
	}
}

// putBackResolveResult decodes history.putback.resolve's {dirPath, dirEntry}
// response.
type putBackResolveResult struct {
	DirPath  string `json:"dirPath"`
	DirEntry string `json:"dirEntry"`
}

func resolvePutBack(t *testing.T, m *Manager, pinnedHandle uint64, itemID string) putBackResolveResult {
	t.Helper()

	var out putBackResolveResult
	if err := json.Unmarshal(call(t, m, map[string]any{
		"op": "history.putback.resolve", "handle": pinnedHandle,
		"args": map[string]any{"itemID": itemID},
	}), &out); err != nil {
		t.Fatal(err)
	}

	return out
}

// putBack runs the two-call cross-process put-back flow (prompts/064
// direction 7) against one Manager: resolve itemID from pinnedHandle, then
// accept the graft into rwHandle's session.
func putBack(t *testing.T, m *Manager, pinnedHandle, rwHandle uint64, itemID string) Item {
	t.Helper()

	resolved := resolvePutBack(t, m, pinnedHandle, itemID)

	return putResult(t, call(t, m, map[string]any{
		"op": "history.putback.accept", "handle": rwHandle,
		"args": map[string]any{"dirPath": resolved.DirPath, "dirEntry": resolved.DirEntry},
	}))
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
