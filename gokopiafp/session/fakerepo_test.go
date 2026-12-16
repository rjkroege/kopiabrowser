package session

// fakeRepo is an in-memory, content-addressed stand-in for *gokopiafp.Repo — the
// "mock repo" the session talks to (repoBackend). It exists so a test can drive a
// long timeline of filesystem mutations interleaved with snapshots and simulated
// maintenance culls WITHOUT the on-disk kopia fixture the other session tests
// require (and skip without), and deterministically enough to assert cull
// tolerance.
//
// Fidelity boundary (see prompts/033-fake-repo-interleaved-test.md §7): the fake models kopia's essential
// property — content addressing with dedup, so identical subtrees share an
// ObjectID and an unchanged tree re-snapshots to the same root ID — and reproduces
// the post-snapshot store commit (CommitSnapshot) so dirty items go clean. It does
// NOT run kopia's real uploader/GC. The read/browse/list/rebase surface is served
// from the in-memory maps; because gokopiafp.Rebase touches the repo through only
// ReadDir, the REAL rebase logic runs against this fake unchanged.
//
// One deliberate gap: internDir merges base children (reused wholesale) with
// registered children (override), which covers create/modify/delete/mkdir/rename.
// It does not model a cross-directory MOVE inside a self-snapshot (an item that
// left its base parent still lists there); the timeline test avoids that case,
// which reparent_test.go already covers at the op layer.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/repo/object"
	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// fakeEpoch anchors deterministic snapshot StartTimes (append order == time order)
// so ListSnapshotManifests sorts stably without a real clock.
var fakeEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

type fakeRepo struct {
	mu       sync.Mutex
	files    map[string][]byte        // ObjectID -> file bytes
	dirs     map[string][][]byte      // ObjectID -> child DirEntry JSON, sorted by name
	symlinks map[string]string        // ObjectID -> link target
	snaps    []gokopiafp.ManifestInfo // append order == chronological
	culled   map[string]bool          // manifest IDs a simulated maintenance pass removed
	seq      int                      // snapshot counter (also the deterministic clock)

	// Error injection for op-layer error-branch tests (ops_test.go). Zero value
	// (nil) never changes behavior for any existing test.
	failList           error
	failCreateSnapshot error
	createCalls        int // CreateSnapshot calls, including failed ones (prompts/075)

	// blockReadDir, when set, makes ReadDir close it (the "I'm blocked now"
	// signal) and then wait on ctx.Done() instead of returning immediately.
	// Used by request.cancel end-to-end tests to hold an op in flight long
	// enough for a concurrent cancellation to reach it. Zero value (nil) never
	// changes behavior for any existing test.
	blockReadDir chan struct{}
	// releaseReadDir, when set with blockReadDir, makes the blocked ReadDir
	// wait for it (or ctx) instead, then continue normally; the block is
	// one-shot (prompts/152's close-while-in-flight tests).
	releaseReadDir chan struct{}

	// readDirCalls counts ReadDir invocations per directory ObjectID, so tests
	// can assert a repo round trip was (or wasn't) skipped — the regression
	// guard for prompts/005-dir-enumerate-cache.md's dir.enumerate cache.
	readDirCalls map[string]int

	// readCeiling, when >= 0, caps ListSnapshotManifests/LatestSnapshot to the
	// oldest readCeiling (non-culled) snapshots regardless of how many
	// CreateSnapshot has actually appended — simulating a read handle that
	// hasn't Refresh()ed past an upload the (logically separate, in
	// production) upload handle already committed
	// (prompts/034-rebase-resurrects-deleted-item-after-upload-commit.md).
	// -1 (default) exposes everything.
	readCeiling int

	// readErr, when set, is returned by ReadFile instead of the bytes
	// (prompts/075: a pack blob or content gone after maintenance). refreshes
	// counts Refresh calls; onRefresh, when set, runs on each one, so a test can
	// model an index refresh that finds moved contents.
	readErr   error
	refreshes int
	onRefresh func(f *fakeRepo)

	// readFileCalls counts ReadFile calls and readFileBytes the bytes they
	// returned: file content fetched from the repository (prompts/050).
	readFileCalls int
	readFileBytes int64
}

func newFakeRepo() *fakeRepo {
	return &fakeRepo{
		files:        map[string][]byte{},
		dirs:         map[string][][]byte{},
		symlinks:     map[string]string{},
		culled:       map[string]bool{},
		readDirCalls: map[string]int{},
		readCeiling:  -1,
	}
}

// pinReadCeiling freezes ListSnapshotManifests/LatestSnapshot to the oldest n
// (non-culled) snapshots, modeling a read handle lagging behind writes made
// through a separate upload handle.
func (f *fakeRepo) pinReadCeiling(n int) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.readCeiling = n
}

// unpinReadCeiling restores full visibility.
func (f *fakeRepo) unpinReadCeiling() {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.readCeiling = -1
}

// mintOID derives a content ObjectID. The kind byte keeps an empty file and an
// empty directory distinct. A hex content ID round-trips through kopia's
// object.ParseID / ObjectID.String(), so DecodeDirEntry and the ObjectID
// comparisons Rebase/putback rely on behave exactly as in production.
func mintOID(kind byte, data []byte) object.ID {
	sum := sha256.Sum256(append([]byte{kind}, data...))
	id, err := object.ParseID(hex.EncodeToString(sum[:16]))
	if err != nil {
		panic(err)
	}
	return id
}

func fileEntryJSON(name string, oid object.ID, size int64, mod time.Time) []byte {
	b, err := gokopiafp.EncodeDirEntry(&snapshot.DirEntry{
		Name: name, Type: snapshot.EntryTypeFile, Permissions: 0o644,
		FileSize: size, ModTime: fs.UTCTimestampFromTime(mod), ObjectID: oid,
	})
	if err != nil {
		panic(err)
	}
	return b
}

func dirEntryJSON(name string, oid object.ID) []byte {
	b, err := gokopiafp.EncodeDirEntry(&snapshot.DirEntry{
		Name: name, Type: snapshot.EntryTypeDirectory, Permissions: 0o755, ObjectID: oid,
	})
	if err != nil {
		panic(err)
	}
	return b
}

func sortedNames(m map[string][]byte) []string {
	ns := make([]string, 0, len(m))
	for n := range m {
		ns = append(ns, n)
	}
	sort.Strings(ns)
	return ns
}

// --- repoBackend: reads served from the in-memory maps --------------------

func (f *fakeRepo) ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error) {
	f.mu.Lock()
	block, release := f.blockReadDir, f.releaseReadDir
	if release != nil {
		f.blockReadDir, f.releaseReadDir = nil, nil
	}
	f.mu.Unlock()

	if block != nil {
		close(block)

		if release == nil {
			<-ctx.Done()

			return nil, ctx.Err()
		}

		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	de, err := gokopiafp.DecodeDirEntry(dirEntryJSON)
	if err != nil {
		return nil, err
	}
	if de.Type != snapshot.EntryTypeDirectory {
		return nil, errors.Errorf("ReadDir on non-directory %q", de.Name)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	f.readDirCalls[de.ObjectID.String()]++

	children, ok := f.dirs[de.ObjectID.String()]
	if !ok {
		return nil, errors.Errorf("directory object %q not in repo (culled?)", de.ObjectID.String())
	}

	out := make([][]byte, len(children))
	for i, c := range children {
		out[i] = append([]byte(nil), c...)
	}
	return out, nil
}

func (f *fakeRepo) ReadFile(_ context.Context, deJSON []byte, offset int64, buf []byte) (int, error) {
	de, err := gokopiafp.DecodeDirEntry(deJSON)
	if err != nil {
		return 0, err
	}
	if de.Type != snapshot.EntryTypeFile {
		return 0, errors.Errorf("ReadFile on non-file %q", de.Name)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	if f.readErr != nil {
		return 0, f.readErr
	}

	content, ok := f.files[de.ObjectID.String()]
	if !ok {
		return 0, errors.Errorf("file object %q not in repo (culled?)", de.ObjectID.String())
	}
	f.readFileCalls++

	if offset >= int64(len(content)) {
		return 0, nil
	}

	n := copy(buf, content[offset:])
	f.readFileBytes += int64(n)

	return n, nil
}

func (f *fakeRepo) ReadSymlink(_ context.Context, deJSON []byte) (string, error) {
	de, err := gokopiafp.DecodeDirEntry(deJSON)
	if err != nil {
		return "", err
	}
	if de.Type != snapshot.EntryTypeSymlink {
		return "", errors.Errorf("ReadSymlink on non-symlink %q", de.Name)
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	target, ok := f.symlinks[de.ObjectID.String()]
	if !ok {
		return "", errors.Errorf("symlink object %q not in repo (culled?)", de.ObjectID.String())
	}
	return target, nil
}

func (f *fakeRepo) ManifestRoot(_ context.Context, manifestID string) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.culled[manifestID] {
		return nil, errors.Errorf("manifest %q was culled", manifestID)
	}
	for _, s := range f.snaps {
		if s.ID == manifestID {
			return append([]byte(nil), s.RootEntry...), nil
		}
	}
	return nil, errors.Errorf("no such manifest %q", manifestID)
}

// LoadManifestInfo mirrors gokopiafp.Repo.LoadManifestInfo, including
// respecting culled — rebaseDir's lineage descent check (prompts/047) must
// see the same "an ancestor manifest can be gone" failure mode a real
// repository's retention policy can produce.
func (f *fakeRepo) LoadManifestInfo(_ context.Context, manifestID string) (gokopiafp.ManifestInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	// Wrapped like gokopiafp.Repo.LoadManifestInfo, which returns kopia's
	// snapshot.ErrSnapshotNotFound for a deleted manifest (prompts/075).
	if f.culled[manifestID] {
		return gokopiafp.ManifestInfo{}, errors.Wrapf(snapshot.ErrSnapshotNotFound, "manifest %q was culled", manifestID)
	}
	for _, s := range f.snaps {
		if s.ID == manifestID {
			return s, nil
		}
	}
	return gokopiafp.ManifestInfo{}, errors.Wrapf(snapshot.ErrSnapshotNotFound, "no such manifest %q", manifestID)
}

func (f *fakeRepo) ListSnapshotManifests(_ context.Context, source string) ([]gokopiafp.ManifestInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.failList != nil {
		return nil, f.failList
	}

	var out []gokopiafp.ManifestInfo
	for _, s := range f.snaps {
		if f.culled[s.ID] {
			continue
		}
		if source != "" && s.Source != source {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].StartTime.Equal(out[j].StartTime) {
			return out[i].StartTime.Before(out[j].StartTime)
		}
		return out[i].ID < out[j].ID
	})

	if f.readCeiling >= 0 && len(out) > f.readCeiling {
		out = out[:f.readCeiling]
	}

	return out, nil
}

func (f *fakeRepo) LatestSnapshot(ctx context.Context, source string) (gokopiafp.ManifestInfo, error) {
	infos, err := f.ListSnapshotManifests(ctx, source)
	if err != nil {
		return gokopiafp.ManifestInfo{}, err
	}
	if len(infos) == 0 {
		return gokopiafp.ManifestInfo{}, errors.Wrapf(gokopiafp.ErrNoSnapshots, "source %q", source)
	}
	return infos[len(infos)-1], nil
}

// readDirCallCount returns how many times ReadDir was called for objID.
func (f *fakeRepo) readDirCallCount(objID string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	return f.readDirCalls[objID]
}

// Refresh has no cached manifest set to reload; it counts calls and runs
// onRefresh (prompts/075).
func (f *fakeRepo) Refresh(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.refreshes++
	if f.onRefresh != nil {
		f.onRefresh(f)
	}

	return nil
}
func (f *fakeRepo) Close(context.Context) error   { return nil }

// --- repoBackend: the one modeled write -----------------------------------

// CreateSnapshot content-addresses the store's current overlay into the in-memory
// tree, appends a manifest, and commits the fresh DirEntries back into the store
// exactly as the real path does (dirty→clean, tombstones released) via
// st.CommitSnapshot.
// Materialize is not modeled: the package tests run against the real
// fixture repository.
func (f *fakeRepo) Materialize(_ context.Context, _ *store.Store, id, _ string) error {
	return fmt.Errorf("fakeRepo: Materialize(%q) not modeled", id)
}

// CreateSnapshotHolding ignores held: the fake has no overlay to hold
// anything in. Holding is tested against the real repository (hold_test.go).
func (f *fakeRepo) CreateSnapshotHolding(ctx context.Context, st *store.Store, source, trigger string, r *stats.Recorder, _ map[string]bool) (gokopiafp.SnapshotResult, error) {
	return f.CreateSnapshot(ctx, st, source, trigger, r)
}

func (f *fakeRepo) CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, _ *stats.Recorder) (gokopiafp.SnapshotResult, error) {
	f.mu.Lock()
	f.createCalls++
	fail := f.failCreateSnapshot
	f.mu.Unlock()

	if fail != nil {
		return gokopiafp.SnapshotResult{}, fail
	}

	// prompts/126: rebase onto the source's latest first, as the real commit
	// does, outside f.mu (Rebase reads through f.ReadDir).
	var rebased *gokopiafp.RebaseResult

	if infos, err := f.ListSnapshotManifests(ctx, source); err == nil && len(infos) > 0 {
		latest := infos[len(infos)-1]

		res, root, err := gokopiafp.RebaseOntoLatest(ctx, f, st, latest, infos)
		if err != nil {
			return gokopiafp.SnapshotResult{}, err
		}

		if res != nil {
			rebased = res

			if st.DirtyCount() == 0 {
				latest.RootEntry = root
				return gokopiafp.SnapshotResult{Manifest: latest, Rebase: res}, nil
			}
		}
	}

	f.mu.Lock()
	defer f.mu.Unlock()

	// Captured before interning, mirroring gokopiafp.Repo.CreateSnapshot's own
	// lineage tagging (prompts/047) — the store's baseManifest at the moment
	// this snapshot started is this manifest's Parent.
	parentManifest := st.GetMeta("baseManifest")

	var counters gokopiafp.OverlayCounters
	updates := map[string]json.RawMessage{}
	captured := map[string]uint64{}

	rootJSON, err := f.internDir(st, store.RootID, "", updates, captured, &counters)
	if err != nil {
		return gokopiafp.SnapshotResult{}, err
	}
	updates[store.RootID] = append(json.RawMessage(nil), rootJSON...)

	f.seq++
	info := gokopiafp.ManifestInfo{
		ID:          fmt.Sprintf("s%03d", f.seq),
		Source:      source,
		StartTime:   fakeEpoch.Add(time.Duration(f.seq) * time.Second),
		Description: trigger,
		Parent:      parentManifest,
		RootEntry:   rootJSON,
	}
	f.snaps = append(f.snaps, info)

	if err := st.CommitSnapshot(updates, captured, nil, info.ID, info.StartTime); err != nil {
		return gokopiafp.SnapshotResult{}, err
	}

	return gokopiafp.SnapshotResult{Manifest: info, Counters: counters, Committed: true, Rebase: rebased}, nil
}

// internDir walks the overlay of directory item dirID, interning content bottom-up
// and minting a content-derived ObjectID (identical subtree ⇒ identical bytes ⇒
// identical OID ⇒ dedup). It records updates[id]=entry for every registered record
// it traverses, so the caller can commit them clean.
func (f *fakeRepo) internDir(st *store.Store, dirID, name string, updates map[string]json.RawMessage, captured map[string]uint64, ctr *gokopiafp.OverlayCounters) ([]byte, error) {
	rec, _ := st.Get(dirID)

	byName := map[string][]byte{}

	// Base children the overlay hasn't touched are reused wholesale (a CleanReuse):
	// their subtree already lives in f.dirs/f.files under the same ObjectID.
	if rec.Base != nil {
		bde, err := gokopiafp.DecodeDirEntry(rec.Base)
		if err != nil {
			return nil, err
		}
		tomb := st.TombstonesUnder(dirID)
		registered := map[string]bool{}
		for _, kid := range st.ChildrenOf(dirID) {
			registered[kid.Name] = true
		}
		for _, c := range f.dirs[bde.ObjectID.String()] {
			cde, err := gokopiafp.DecodeDirEntry(c)
			if err != nil {
				return nil, err
			}
			if tomb[cde.Name] || registered[cde.Name] {
				continue
			}
			byName[cde.Name] = append([]byte(nil), c...)
			ctr.CleanReuses++
		}
	}

	// Registered children override the base and add new items.
	for _, kid := range st.ChildrenOf(dirID) {
		var entry []byte
		if kid.Type == string(snapshot.EntryTypeDirectory) {
			e, err := f.internDir(st, kid.ID, kid.Name, updates, captured, ctr)
			if err != nil {
				return nil, err
			}
			entry = e
		} else {
			e, err := f.internFile(st, kid, ctr)
			if err != nil {
				return nil, err
			}
			entry = e
		}
		byName[kid.Name] = entry
		updates[kid.ID] = append(json.RawMessage(nil), entry...)
		if kid.Dirty {
			captured[kid.ID] = kid.Generation
		}
	}

	children := make([][]byte, 0, len(byName))
	var hashInput []byte
	for _, n := range sortedNames(byName) {
		children = append(children, byName[n])
		hashInput = append(hashInput, byName[n]...)
	}

	oid := mintOID('d', hashInput)
	f.dirs[oid.String()] = children
	return dirEntryJSON(name, oid), nil
}

func (f *fakeRepo) internFile(st *store.Store, kid store.Record, ctr *gokopiafp.OverlayCounters) ([]byte, error) {
	if kid.Dirty {
		content, err := os.ReadFile(st.ContentPath(&kid))
		if err != nil {
			return nil, errors.Wrapf(err, "reading dirty content of %q", kid.Name)
		}
		oid := mintOID('f', content)
		f.files[oid.String()] = content
		ctr.DirtyFileOpens++
		return fileEntryJSON(kid.Name, oid, int64(len(content)), kid.ModTime), nil
	}

	// Clean base-backed file: content already interned under its base ObjectID.
	// Reuse it by reference (possibly under a new name after a rename).
	bde, err := gokopiafp.DecodeDirEntry(kid.Base)
	if err != nil {
		return nil, err
	}
	ctr.CleanReuses++
	return fileEntryJSON(kid.Name, bde.ObjectID, bde.FileSize, bde.ModTime.ToTime()), nil
}

// cull simulates an asynchronous maintenance pass that thins snapshots, keeping
// only the newest keepLast. It returns the manifest IDs it removed. A subsequent
// ManifestRoot/ReadDir/list of a culled manifest fails, exercising the session's
// tolerance of history vanishing under a live handle.
func (f *fakeRepo) cull(keepLast int) []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	var removed []string
	for i := 0; i < len(f.snaps)-keepLast; i++ {
		id := f.snaps[i].ID
		if !f.culled[id] {
			f.culled[id] = true
			removed = append(removed, id)
		}
	}
	return removed
}

// --- harness --------------------------------------------------------------

// newFakeSession builds a Session backed by a fresh fakeRepo and registers it
// with m so the op-layer `call`/`enumerate` helpers reach it. It seeds one
// empty-root snapshot and hydrates the store from it, mirroring the real
// first-open path.
func newFakeSession(t *testing.T, m *Manager) (uint64, *fakeRepo) {
	t.Helper()

	fake := newFakeRepo()
	source := "test@kopiabrowser:/fake/" + t.Name()

	// Seed an initial empty-root snapshot so a store has a base to hydrate from.
	rootOID := mintOID('d', nil)
	fake.dirs[rootOID.String()] = nil
	fake.seq++
	seed := gokopiafp.ManifestInfo{
		ID: fmt.Sprintf("s%03d", fake.seq), Source: source,
		StartTime: fakeEpoch.Add(time.Duration(fake.seq) * time.Second),
		RootEntry: dirEntryJSON("", rootOID),
	}
	fake.snaps = append(fake.snaps, seed)

	return openOnFake(t, m, fake, source), fake
}

// openOnFake opens another independent session (its own store, hydrated from the
// fake's current latest snapshot) on an existing fakeRepo — a second "client" on
// the same repository, used to drive external snapshots that the first session
// then rebases onto.
func openOnFake(t *testing.T, m *Manager, fake *fakeRepo, source string) uint64 {
	t.Helper()

	dir := t.TempDir()

	rec := stats.New()
	st, err := store.Open(dir+"/store", rec)
	if err != nil {
		t.Fatal(err)
	}

	latest, err := fake.LatestSnapshot(context.Background(), source)
	if err != nil {
		t.Fatalf("no snapshot to hydrate from: %v", err)
	}
	if err := st.Hydrate(latest.RootEntry, "", latest.ID, latest.StartTime); err != nil {
		t.Fatal(err)
	}

	s := &Session{repo: fake, st: st, rec: rec, source: source}
	s.emit = m.emit
	s.baseUploadState() // as repo.open does (prompts/191)
	s.snapCtx, s.snapCancel = context.WithCancel(context.Background())
	s.deb = newDebouncer(time.Hour, time.Hour, s.doSnapshot) // manual: snapshot only when the timeline says

	m.mu.Lock()
	m.next++
	handle := m.next
	m.sessions[handle] = s
	m.mu.Unlock()

	t.Cleanup(func() { s.close(context.Background()) })

	return handle
}

// resolvePath resolves a slash path in the mutable top to an item ID, walking
// dir.enumerate from the root (which faults base children in as the real
// enumeration would). "" or "root" is the root.
func resolvePath(t *testing.T, m *Manager, handle uint64, path string) string {
	t.Helper()

	if path == "" || path == "root" {
		return "root"
	}

	parent := "root"
	comps := splitPath(path)
	for i, comp := range comps {
		kids := enumerate(t, m, handle, parent)
		it, ok := kids[comp]
		if !ok {
			t.Fatalf("resolvePath: %q has no child %q (at %q)", path, comp, strings.Join(comps[:i], "/"))
		}
		parent = it.ID
	}
	return parent
}

func splitPath(p string) []string {
	var out []string
	for _, c := range strings.Split(p, "/") {
		if c != "" {
			out = append(out, c)
		}
	}
	return out
}

// statsBuf is a concurrency-safe sink for the standard logger's output. A
// session's background goroutines (the store's drainLoop, debounced snapshot
// pushes) keep calling log.Printf after the foreground call that started them
// returns, so a captureStatsLog buffer can still be written to while a test
// wants to read it; every access goes through mu so the two never race.
type statsBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *statsBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return b.buf.Write(p)
}

// Snapshot returns a point-in-time copy of the captured log, safe to hand to
// statstest.Aggregates (or read directly) without racing concurrent writers.
func (b *statsBuf) Snapshot() *bytes.Buffer {
	b.mu.Lock()
	defer b.mu.Unlock()

	return bytes.NewBuffer(append([]byte(nil), b.buf.Bytes()...))
}

// captureStatsLog routes the standard logger (where the Recorder writes its
// event lines) at a buffer for the duration of the test, so tests can fold the
// events with stats/statstest.Aggregates (via statsLog.Snapshot()). It mutates
// process-global state, so callers must not run in parallel.
func captureStatsLog(t *testing.T) *statsBuf {
	t.Helper()

	buf := &statsBuf{}

	oldOut, oldFlags := log.Writer(), log.Flags()
	log.SetOutput(buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	return buf
}
