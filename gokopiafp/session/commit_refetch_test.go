package session

// prompts/050: a file added to a r/w domain was downloaded back from the
// repository after its own commit uploaded it. Two steps caused that:
//
//  1. The commit changed the item's contentVersion ("local:<gen>" → the kopia
//     ObjectID) although its bytes did not change, and doSnapshot /
//     snapshot.create re-report the item through the working-set feed (to
//     clear the upload badge). fileproviderd takes a new contentVersion on a
//     clean item as new remote content and drops the copy it already has.
//     Fixed: the record keeps the version (store.Record.ContentVersion).
//  2. The commit also deletes the delta file, and nothing puts those bytes in
//     the prefetch cache, so a later fetchContents (content.ensure for the
//     whole file) reads every byte from the repository. With 1 fixed this
//     only happens after fileproviderd evicts its copy; not fixed yet.

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
)

// createAndCommit adds a file at the root, commits it with snapshot.create,
// and returns the Item that item.create handed fileproviderd plus the delta
// file that held its bytes before the commit.
func createAndCommit(t *testing.T, m *Manager, handle uint64, name, content string) (Item, string) {
	t.Helper()

	res := call(t, m, map[string]any{"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": name, "type": "f",
			"contentPath": writeTemp(t, content)}})

	var created struct {
		Item Item `json:"item"`
	}
	if err := json.Unmarshal(res, &created); err != nil {
		t.Fatal(err)
	}

	s, _ := m.session(handle)

	rec, ok := s.st.Get(created.Item.ID)
	if !ok || !rec.Dirty || rec.ContentFile == "" {
		t.Fatalf("created item is not dirty with a delta file: %+v", rec)
	}

	delta := s.st.ContentPath(&rec)

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	if rec, _ := s.st.Get(created.Item.ID); rec.Dirty {
		t.Fatalf("item still dirty after snapshot.create: %+v", rec)
	}

	return created.Item, delta
}

// Step 1: what fileproviderd is told about the item after the commit.
func TestCommitKeepsContentVersionOfUnchangedFile(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)
	s, _ := m.session(handle)

	created, _ := createAndCommit(t, m, handle, "added.bin", strings.Repeat("added on this Mac\n", 1000))

	if !strings.HasPrefix(created.Version, "local:") {
		t.Fatalf("item.create version = %q, want local:<gen>", created.Version)
	}

	ws, err := s.workingSetChanges(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	var after *Item
	for i := range ws.Added {
		if ws.Added[i].ID == created.ID {
			after = &ws.Added[i]
		}
	}

	if after == nil {
		t.Fatalf("committed item not re-reported by the working-set feed: %+v", ws.Added)
	}

	if after.Version != created.Version {
		t.Errorf("commit changed contentVersion %q → %q with the same bytes; "+
			"fileproviderd treats that as new remote content and drops its copy",
			created.Version, after.Version)
	}
}

// Step 2: what the next full read costs.
func TestReadAfterCommitIsServedLocally(t *testing.T) {
	t.Skip("prompts/050 step 2: seeding the prefetch cache from the delta file is not implemented")

	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	pf, err := prefetch.Open(t.TempDir(), prefetch.DefaultWindow, prefetch.DefaultMaxFiles,
		prefetch.DefaultMaxConcurrentGrowth, s.rec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pf.Close() }) //nolint:errcheck
	s.prefetch = pf

	content := strings.Repeat("added on this Mac\n", 100_000) // 1.8 MB
	created, delta := createAndCommit(t, m, handle, "added.bin", content)

	if _, err := os.Stat(delta); err == nil {
		t.Logf("delta file still present after commit: %s", delta)
	} else {
		t.Logf("delta file deleted by the commit: %v", err)
	}

	fake.mu.Lock()
	fake.readFileCalls, fake.readFileBytes = 0, 0
	fake.mu.Unlock()

	// What Swift's fetchContents does for a clean item.
	out := contentEnsure(t, m, handle, created.ID, 0, int64(len(content)))

	got, err := os.ReadFile(out.CachePath)
	if err != nil {
		t.Fatal(err)
	}
	if string(got[:min(len(got), len(content))]) != content {
		t.Fatal("content.ensure cache file does not hold the committed bytes")
	}

	fake.mu.Lock()
	calls, bytes := fake.readFileCalls, fake.readFileBytes
	fake.mu.Unlock()

	if calls != 0 {
		t.Errorf("reading back a file this session just uploaded fetched %d bytes in %d ReadFile calls from the repository; want 0",
			bytes, calls)
	}
}

// An xattr-only edit of a clean file must not look like a content change,
// neither when it is made nor when its commit goes out on the working-set
// feed. If either did, fileproviderd would drop and refetch the file.
func TestXattrEditKeepsContentVersion(t *testing.T) {
	m := NewManager()
	handle, fake := newFakeSession(t, m)
	s, _ := m.session(handle)

	id := committedFile(t, m, handle, "tagged.txt", "bytes that never change\n")
	before := enumerate(t, m, handle, "root")["tagged.txt"].Version

	modified := itemFrom(t, call(t, m, map[string]any{"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": id,
			"xattrs": map[string]string{"com.apple.metadata:_kMDItemUserTags": "cmVk"}}}))

	if modified.Version != before {
		t.Errorf("item.modify (xattrs only) returned version %q, want %q", modified.Version, before)
	}

	creates := fake.creates()

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	if fake.creates() == creates {
		t.Fatal("snapshot.create did not commit the xattr change")
	}

	ws, err := s.workingSetChanges(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, it := range ws.Added {
		if it.ID == id && it.Version != before {
			t.Errorf("after committing the xattr change the feed reports version %q, want %q", it.Version, before)
		}
	}

	if got := enumerate(t, m, handle, "root")["tagged.txt"].Version; got != before {
		t.Errorf("version after commit = %q, want %q", got, before)
	}
}

// fileFeedVersion returns the version the working-set feed reports for id,
// and whether the feed reported it at all.
func fileFeedVersion(t *testing.T, s *Session, id string) (string, bool) {
	t.Helper()

	ws, err := s.workingSetChanges(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for _, it := range ws.Added {
		if it.ID == id {
			return it.Version, true
		}
	}

	return "", false
}

// A new write after the commit gets a new version, and that version in turn
// survives its own commit.
func TestOverwriteAfterCommitChangesVersionOnce(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)
	s, _ := m.session(handle)

	created, _ := createAndCommit(t, m, handle, "doc.txt", "first\n")
	fileFeedVersion(t, s, created.ID) // drain the commit's re-report

	modified := itemFrom(t, call(t, m, map[string]any{"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": created.ID, "contentPath": writeTemp(t, "second\n")}}))

	if modified.Version == created.Version {
		t.Fatalf("new content kept version %q", modified.Version)
	}

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle,
		"args": map[string]any{"trigger": "manual"}})

	if v, ok := fileFeedVersion(t, s, created.ID); !ok || v != modified.Version {
		t.Errorf("after committing the overwrite the feed reports %q (reported: %v), want %q",
			v, ok, modified.Version)
	}

	if got := readAll(t, m, handle, "doc.txt"); got != "second\n" {
		t.Errorf("content = %q", got)
	}
}

// Another client's snapshot that changes the bytes ends the kept version: the
// file reports the new ObjectID, so fileproviderd fetches the new content. One
// that leaves the bytes alone keeps it.
func TestExternalContentChangeEndsKeptVersion(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)
	sA, _ := m.session(handleA)

	changed, _ := createAndCommit(t, m, handleA, "changed.txt", "from A\n")
	same, _ := createAndCommit(t, m, handleA, "same.txt", "untouched\n")

	handleB := openOnFake(t, m, fake, sA.source)
	call(t, m, map[string]any{"op": "item.modify", "handle": handleB,
		"args": map[string]any{"itemID": resolvePath(t, m, handleB, "changed.txt"),
			"contentPath": writeTemp(t, "from B\n")}})
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB,
		"args": map[string]any{"trigger": "external"}})

	if err := sA.rebaseToLatest(context.Background()); err != nil {
		t.Fatal(err)
	}

	root := enumerate(t, m, handleA, "root")

	if v := root["changed.txt"].Version; v == changed.Version || strings.HasPrefix(v, "local:") {
		t.Errorf("changed.txt after B's edit has version %q, want B's ObjectID", v)
	}

	if got := readAll(t, m, handleA, "changed.txt"); got != "from B\n" {
		t.Errorf("changed.txt = %q, want B's content", got)
	}

	if v := root["same.txt"].Version; v != same.Version {
		t.Errorf("same.txt, unchanged by B, has version %q, want %q", v, same.Version)
	}
}
