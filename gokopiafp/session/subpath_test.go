package session

// Session-level tests for prompts/091's subpath-scoped domains: open, edit,
// commit, rebase-after-a-sibling-commit and the nested-copy invariant, all
// driven through the real repo.open / item.create / snapshot.create ops
// against the real fixture repository (not the fakeRepo, whose
// CreateSnapshot knows nothing about subpath splicing).
//
// Why these exist: 091 shipped with only a hand-hydrated commit test
// (gokopiafp.TestSubpathSlicesShareOneLineage) and Swift tests of
// canMountSubpath. Nothing exercised repo.open -> poll/rebase -> commit for
// a subpath domain, and rebaseToLatest re-rooted a slice's store onto the
// WHOLE source, so the next commit nested the entire source inside the
// slice (production source "a" grew 9.1TB -> 52TB, 2026-09-15..17).

import (
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// subpathFixture is a throwaway whole-source manifest carrying the fixture
// repo's real tree (media/, docs/, code/), plus a direct handle on the same
// repository for inspecting what sessions committed.
type subpathFixture struct {
	ctx    context.Context
	r      *gokopiafp.Repo
	src    string
	seeded gokopiafp.ManifestInfo
}

func newSubpathFixture(t *testing.T) *subpathFixture {
	t.Helper()

	if _, err := os.Stat(testRepoDir + "/.complete"); err != nil {
		t.Skipf("test repository not present; run tools/mkrepo.sh first (%v)", err)
	}

	ctx := context.Background()

	r, err := gokopiafp.OpenRepository(ctx, testConfig, testPassword)
	if err != nil {
		t.Fatalf("OpenRepository: %v", err)
	}

	t.Cleanup(func() { r.Close(ctx) }) //nolint:errcheck

	fixture, err := r.LatestSnapshot(ctx, testSource)
	if err != nil {
		t.Fatalf("LatestSnapshot(fixture): %v", err)
	}

	src := fmt.Sprintf("test@kopiabrowser:/subpath/%s-%d", strings.ReplaceAll(t.Name(), "/", "_"), time.Now().UnixNano())

	seed, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { seed.Close() }) //nolint:errcheck

	if err := seed.Hydrate(fixture.RootEntry, "", fixture.ID, fixture.StartTime); err != nil {
		t.Fatal(err)
	}

	if _, err := r.CreateSnapshot(ctx, seed, src, "seed", nil); err != nil {
		t.Fatalf("seeding %q: %v", src, err)
	}

	f := &subpathFixture{ctx: ctx, r: r, src: src}
	f.seeded = f.latest(t)

	return f
}

// latest refreshes the fixture's read handle (sessions commit through their
// own handles) and returns the source's current latest manifest.
func (f *subpathFixture) latest(t *testing.T) gokopiafp.ManifestInfo {
	t.Helper()

	if err := f.r.Refresh(f.ctx); err != nil {
		t.Fatalf("Refresh: %v", err)
	}

	info, err := f.r.LatestSnapshot(f.ctx, f.src)
	if err != nil {
		t.Fatalf("LatestSnapshot(%q): %v", f.src, err)
	}

	return info
}

// files returns every file path under rootJSON (relative, slash separated).
func (f *subpathFixture) files(t *testing.T, rootJSON []byte) []string {
	t.Helper()

	var out []string

	var walk func(dirJSON []byte, prefix string)

	walk = func(dirJSON []byte, prefix string) {
		children, err := f.r.ReadDir(f.ctx, dirJSON)
		if err != nil {
			t.Fatalf("ReadDir(%q): %v", prefix, err)
		}

		for _, childJSON := range children {
			de, err := gokopiafp.DecodeDirEntry(childJSON)
			if err != nil {
				t.Fatal(err)
			}

			p := prefix + de.Name
			if de.Type == snapshot.EntryTypeDirectory {
				walk(childJSON, p+"/")
			} else {
				out = append(out, p)
			}
		}
	}

	walk(rootJSON, "")
	sort.Strings(out)

	return out
}

// topNames returns the immediate child names of rootJSON, sorted.
func (f *subpathFixture) topNames(t *testing.T, rootJSON []byte) []string {
	t.Helper()

	children, err := f.r.ReadDir(f.ctx, rootJSON)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}

	var out []string

	for _, childJSON := range children {
		de, err := gokopiafp.DecodeDirEntry(childJSON)
		if err != nil {
			t.Fatal(err)
		}

		out = append(out, de.Name)
	}

	sort.Strings(out)

	return out
}

func sortedKeys(m map[string]Item) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}

	sort.Strings(out)

	return out
}

func (f *subpathFixture) openArgs(t *testing.T, subpath string) map[string]any {
	return map[string]any{
		"configPath": testConfig, "password": testPassword,
		"source": f.src, "stateDir": t.TempDir(), "subpath": subpath,
	}
}

// openSlice opens a read-write session scoped to subpath of the fixture
// source, through the same repo.open op the extension uses.
func (f *subpathFixture) openSlice(t *testing.T, m *Manager, subpath string) uint64 {
	t.Helper()

	handle := openSliceRaw(t, m, f.openArgs(t, subpath))

	return handle
}

func openSliceRaw(t *testing.T, m *Manager, args map[string]any) uint64 {
	t.Helper()

	res := call(t, m, map[string]any{"op": "repo.open", "args": args})

	var out struct {
		Handle uint64 `json:"handle"`
	}

	mustUnmarshal(t, res, &out)

	// Same as openSession: no auto-snapshot behind the test's back.
	if s, ok := m.session(out.Handle); ok {
		s.deb = newDebouncer(time.Hour, time.Hour, func(string) {})
	}

	t.Cleanup(func() {
		call(t, m, map[string]any{"op": "repo.close", "handle": out.Handle})
	})

	return out.Handle
}

func commit(t *testing.T, m *Manager, handle uint64) {
	t.Helper()

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "manual"}})
}

func rebase(t *testing.T, m *Manager, handle uint64) {
	t.Helper()

	s, ok := m.session(handle)
	if !ok {
		t.Fatal("no session")
	}

	if err := s.rebaseToLatest(context.Background()); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}

	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}

	return true
}

// A slice's mount root is the subpath's subtree: exactly its children, not
// the source's top level, and not the subpath directory itself.
func TestSubpathOpenRootsAtSubtree(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	h := f.openSlice(t, m, "media")

	got := sortedKeys(enumerate(t, m, h, "root"))

	mediaRoot, err := f.r.DescendPath(f.ctx, f.seeded.RootEntry, "media")
	if err != nil {
		t.Fatal(err)
	}

	want := f.topNames(t, mediaRoot)

	if !equalStrings(got, want) {
		t.Fatalf("slice root children = %v, want media's own children %v", got, want)
	}
}

// An edit made at a slice's root must commit to <subpath>/<file> in the
// shared source lineage — never to the source's top level — and change
// nothing else.
func TestSubpathEditLandsInsideSubpath(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	before := f.files(t, f.seeded.RootEntry)

	h := f.openSlice(t, m, "media")
	createFile(t, m, h, "root", "landed.txt", "hello\n")
	commit(t, m, h)

	after := f.latest(t)
	if after.ID == f.seeded.ID {
		t.Fatal("source lineage did not advance")
	}

	got := f.files(t, after.RootEntry)
	want := append(append([]string(nil), before...), "media/landed.txt")
	sort.Strings(want)

	if !equalStrings(got, want) {
		t.Fatalf("tree after commit:\n got %v\nwant %v", got, want)
	}
}

// Two slices share one lineage. After slice B commits, slice A learns of
// B's manifest via rebaseToLatest (the poll path); A's mount root must still
// be its own subtree. Regression for the 2026-09-15 corruption: rebase used
// the manifest's full root, so A's mount root became the whole source.
func TestSubpathRebaseAfterSiblingCommitKeepsSliceRoot(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	hA := f.openSlice(t, m, "media")
	hB := f.openSlice(t, m, "docs")

	wantA := sortedKeys(enumerate(t, m, hA, "root"))

	createFile(t, m, hB, "root", "from-b.txt", "b\n")
	commit(t, m, hB)

	rebase(t, m, hA)

	gotA := sortedKeys(enumerate(t, m, hA, "root"))
	if !equalStrings(gotA, wantA) {
		t.Fatalf("slice A root after rebase = %v, want unchanged %v (rebase re-rooted the slice onto the whole source)", gotA, wantA)
	}
}

// End to end: B commits, A rebases, A edits and commits. The final tree is
// the seed plus exactly the two edits — no nested copy of the source.
func TestSubpathCommitAfterSiblingRebaseDoesNotNest(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	before := f.files(t, f.seeded.RootEntry)
	topBefore := f.topNames(t, f.seeded.RootEntry)

	hA := f.openSlice(t, m, "media")
	hB := f.openSlice(t, m, "docs")

	createFile(t, m, hB, "root", "from-b.txt", "b\n")
	commit(t, m, hB)

	rebase(t, m, hA)

	createFile(t, m, hA, "root", "from-a.txt", "a\n")
	commit(t, m, hA)

	final := f.latest(t)

	if got := f.topNames(t, final.RootEntry); !equalStrings(got, topBefore) {
		t.Errorf("source top level = %v, want %v", got, topBefore)
	}

	want := append(append([]string(nil), before...), "docs/from-b.txt", "media/from-a.txt")
	sort.Strings(want)

	if got := f.files(t, final.RootEntry); !equalStrings(got, want) {
		t.Fatalf("final tree:\n got %v\nwant %v", got, want)
	}
}

// A change made inside the slice's own subtree by another client (here: a
// full-source writer) must appear in the slice after rebase, while the
// slice's mount root stays scoped.
func TestSubpathRebaseSurfacesExternalChangeInsideSlice(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	h := f.openSlice(t, m, "media")

	// External full-source client adds media/external.txt.
	ext, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { ext.Close() }) //nolint:errcheck

	if err := ext.Hydrate(f.seeded.RootEntry, "", f.seeded.ID, f.seeded.StartTime); err != nil {
		t.Fatal(err)
	}

	mediaJSON, err := f.r.DescendPath(f.ctx, f.seeded.RootEntry, "media")
	if err != nil {
		t.Fatal(err)
	}

	mediaID, err := ext.Register(store.RootID, mediaJSON)
	if err != nil {
		t.Fatalf("Register(media): %v", err)
	}

	if _, err := ext.CreateFile(mediaID, "external.txt", strings.NewReader("ext\n"), 0o644, time.Now()); err != nil {
		t.Fatalf("CreateFile: %v", err)
	}

	if _, err := f.r.CreateSnapshot(f.ctx, ext, f.src, "external", nil); err != nil {
		t.Fatalf("external CreateSnapshot: %v", err)
	}

	rebase(t, m, h)

	got := enumerate(t, m, h, "root")
	if _, ok := got["external.txt"]; !ok {
		t.Errorf("external change inside the slice not visible after rebase: %v", sortedKeys(got))
	}

	for _, leak := range []string{"docs", "code", "media"} {
		if _, ok := got[leak]; ok {
			t.Errorf("slice root leaked source-level entry %q: %v", leak, sortedKeys(got))
		}
	}
}

// A source already damaged by the pre-092 bug (its /<subpath> holds a whole
// copy of the source) must still MOUNT: the user needs to reach that data.
// Mounting and committing an edit is legal and must not nest any further —
// the commit puts the slice's own (cluttered) content back at /<subpath>.
func TestSubpathOpensAndCommitsOnAlreadyCorruptedSource(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	f.corruptWithNestedCopy(t, "media")

	damaged := f.latest(t)
	filesBefore := f.files(t, damaged.RootEntry)

	h := f.openSlice(t, m, "media") // must not be refused

	names := enumerate(t, m, h, "root")
	if _, ok := names["docs"]; !ok {
		t.Fatalf("cluttered slice should show its (nested) content, got %v", sortedKeys(names))
	}

	createFile(t, m, h, "root", "landed.txt", "hello\n")
	commit(t, m, h)

	want := append(append([]string(nil), filesBefore...), "media/landed.txt")
	sort.Strings(want)

	if got := f.files(t, f.latest(t).RootEntry); !equalStrings(got, want) {
		t.Fatalf("committing on a cluttered slice changed more than the edit:\n got %v\nwant %v", got, want)
	}
}

// Defense in depth: if a slice's store root ever holds the whole source
// again (any future re-rooting bug), commit must refuse before writing a
// manifest, leaving the shared lineage untouched.
func TestSubpathCommitRefusesNestedRoot(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	h := f.openSlice(t, m, "media")

	s, ok := m.session(h)
	if !ok {
		t.Fatal("no session")
	}

	// Simulate the historical bug: the slice's root becomes the full source
	// (keeping the slice's own root name, as rebase did in production).
	if err := s.st.Hydrate(f.namedRoot(t, "media"), "", f.seeded.ID, f.seeded.StartTime); err != nil {
		t.Fatal(err)
	}

	createFile(t, m, h, "root", "poison.txt", "x\n")

	callExpectError(t, m, map[string]any{
		"op": "snapshot.create", "handle": h, "args": map[string]any{"trigger": "manual"},
	}, CodeOpFailed)

	if after := f.latest(t); after.ID != f.seeded.ID {
		t.Fatalf("a refused commit still advanced the lineage: %s -> %s", f.seeded.ID, after.ID)
	}
}

// corruptWithNestedCopy reproduces the production damage on the fixture
// source: a store holding the WHOLE source, tagged as a slice at subpath,
// commits — splicing the entire source in at /<subpath>.
func (f *subpathFixture) corruptWithNestedCopy(t *testing.T, subpath string) {
	t.Helper()

	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { st.Close() }) //nolint:errcheck

	if err := st.Hydrate(f.namedRoot(t, subpath), "", f.seeded.ID, f.seeded.StartTime); err != nil {
		t.Fatal(err)
	}

	st.SetMeta("subpath", subpath)

	// Bypass the commit-time invariant: this reproduces damage already
	// present in a repo, so the invariant must not be what stops us.
	defer gokopiafp.SetSkipNestedCheckForTest()()

	if _, err := f.r.CreateSnapshot(f.ctx, st, f.src, "corrupt", nil); err != nil {
		t.Fatalf("building nested fixture: %v", err)
	}

	// Sanity: the fixture really is corrupt.
	latest := f.latest(t)

	sub, err := f.r.DescendPath(f.ctx, latest.RootEntry, subpath)
	if err != nil {
		t.Fatal(err)
	}

	if names := f.topNames(t, sub); !containsName(names, "docs") || !containsName(names, "code") {
		t.Fatalf("fixture not corrupt as intended: /%s = %v", subpath, names)
	}
}

// namedRoot returns the whole seeded source's root DirEntry renamed to name —
// what a slice's store root looked like once rebase re-rooted it onto the
// full source: whole-source content under the slice's own root name.
func (f *subpathFixture) namedRoot(t *testing.T, name string) []byte {
	t.Helper()

	de, err := gokopiafp.DecodeDirEntry(f.seeded.RootEntry)
	if err != nil {
		t.Fatal(err)
	}

	de.Name = name

	out, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		t.Fatal(err)
	}

	return out
}

func containsName(names []string, want string) bool {
	for _, n := range names {
		if n == want {
			return true
		}
	}

	return false
}

// prompts/183: a sibling slice's commit advances the shared source but not
// this slice's subtree, so it is not a conflict. A commit that does change
// this slice's subtree still is.
func TestSubpathSiblingCommitIsNotConflict(t *testing.T) {
	f := newSubpathFixture(t)
	m := NewManager()

	hA := f.openSlice(t, m, "media")
	hB := f.openSlice(t, m, "docs")
	hC := f.openSlice(t, m, "media") // a second client on A's slice

	sess := func(h uint64) *Session {
		s, ok := m.session(h)
		if !ok {
			t.Fatal("no session")
		}

		// detectConflict reads through the session's own handle; refresh it
		// so it sees the other sessions' commits, as the poll does live.
		if err := s.repo.Refresh(f.ctx); err != nil {
			t.Fatal(err)
		}

		return s
	}

	createFile(t, m, hB, "root", "from-b.txt", "b\n")
	commit(t, m, hB)

	createFile(t, m, hA, "root", "from-a.txt", "a\n")

	if latest := f.latest(t); latest.ID == f.seeded.ID {
		t.Fatal("B's commit did not advance the source")
	}

	if sess(hA).detectConflict(f.ctx) {
		t.Fatal("slice media: sibling docs's commit reported as a conflict")
	}

	commit(t, m, hA)

	createFile(t, m, hC, "root", "from-c.txt", "c\n")

	if !sess(hC).detectConflict(f.ctx) {
		t.Fatal("slice media (second session): A's commit to the same slice not reported as a conflict")
	}
}
