package session

// prompts/149 (120 sub-prompt F step 1, invariant I8): fetchContents and
// fetchPartialContents (Extension.swift) call item.get first and then read
// the bytes with separate calls (kfp_read chunks, content.ensure). Reads
// are not ordered against writes or rebases, so the item can change in
// between. These tests drive the exact op sequence the Swift side uses and
// show what each interleaving hands fileproviderd:
//
//   - an edit between item.get and the read: the bytes are the new
//     generation's, the item still says the old one;
//   - an edit between two kfp_read chunks: the bytes mix two generations;
//   - an external snapshot rebased in between: the bytes are the new
//     Base's, the item still names the old one;
//   - a commit in between: harmless, the version and the bytes both stay.
//
// In every harmful case an item.get after the read reports a different
// version (or size) from the one before it. That is the check
// Extension.swift's fetch paths make before they complete (prompts/149).

import (
	"os"
	"strings"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/prefetch"
)

// attachTestPrefetch gives a fake session (which has none) a prefetch cache
// with the given growth window (0: the default), as session open does.
func attachTestPrefetch(t *testing.T, s *Session, window int64) {
	t.Helper()

	pf, err := prefetch.Open(t.TempDir(), window, prefetch.DefaultMaxFiles, prefetch.DefaultMaxConcurrentGrowth, s.rec)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { pf.Close() }) //nolint:errcheck

	s.prefetch = pf
}

// readRegion reads [start,end) of the file at p.
func readRegion(t *testing.T, p string, start, end int64) []byte {
	t.Helper()

	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	buf := make([]byte, end-start)
	if _, err := f.ReadAt(buf, start); err != nil {
		t.Fatalf("reading [%d,%d) of %s: %v", start, end, p, err)
	}

	return buf
}

// readChunks reads itemID through kfp_read (Manager.Read), in chunks of chunk
// bytes, up to want bytes: what DomainSession.read does for a dirty item.
// between runs after the first chunk.
func readChunks(t *testing.T, m *Manager, handle uint64, itemID string, want, chunk int64, between func()) []byte {
	t.Helper()

	var out []byte

	for int64(len(out)) < want {
		n := min(chunk, want-int64(len(out)))
		buf := make([]byte, n)

		got := m.Read(handle, itemID, int64(len(out)), buf)
		if got < 0 {
			t.Fatalf("kfp_read %q at %d: %d", itemID, len(out), got)
		}

		if got == 0 {
			break
		}

		out = append(out, buf[:got]...)

		if between != nil {
			between()
			between = nil
		}
	}

	return out
}

func modifyContent(t *testing.T, m *Manager, handle uint64, itemID, content string) Item {
	t.Helper()

	return decodeItem(t, call(t, m, map[string]any{"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": itemID, "contentPath": writeTemp(t, content)}}))
}

func TestFetchRaceEditBetweenItemGetAndRead(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)

	v1 := strings.Repeat("one ", 1000)
	v2 := strings.Repeat("two, longer ", 1000)

	id := createItemForTest(t, m, handle, "root", "edited.txt", "f", writeTemp(t, v1))

	before := getItem(t, m, handle, id)
	if before.Size != int64(len(v1)) || !before.Dirty {
		t.Fatalf("before: %+v", before)
	}

	modifyContent(t, m, handle, id, v2) // fileproviderd's modifyItem lands here

	got := readChunks(t, m, handle, id, before.Size, 4<<20, nil)
	after := getItem(t, m, handle, id)

	// What Swift completes with without the check: before + got.
	if string(got) == v1 {
		t.Fatal("expected the read to see the edit; the race did not happen")
	}

	if string(got) != v2[:before.Size] {
		t.Fatalf("bytes are neither generation: %q...", got[:20])
	}

	t.Logf("CONFIRMED: item says version %s size %d, bytes are the first %d of version %s (size %d)",
		before.Version, before.Size, len(got), after.Version, after.Size)

	if after.Version == before.Version {
		t.Fatalf("item.get after the read did not see the edit: %q both times", after.Version)
	}
}

func TestFetchRaceEditBetweenReadChunksMixesGenerations(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)

	v1 := strings.Repeat("a", 64)
	v2 := strings.Repeat("b", 64)

	id := createItemForTest(t, m, handle, "root", "mixed.txt", "f", writeTemp(t, v1))
	before := getItem(t, m, handle, id)

	got := readChunks(t, m, handle, id, before.Size, 16, func() { modifyContent(t, m, handle, id, v2) })
	after := getItem(t, m, handle, id)

	if string(got) == v1 || string(got) == v2 {
		t.Fatalf("expected a mix of both generations, got %q", got)
	}

	t.Logf("CONFIRMED: one read returned %q", got)

	if after.Version == before.Version {
		t.Fatalf("item.get after the read did not see the edit: %q both times", after.Version)
	}
}

func TestFetchRaceRebaseBetweenItemGetAndEnsure(t *testing.T) {
	m := NewManager()
	handleA, fake := newFakeSession(t, m)
	sA, _ := m.session(handleA)
	attachTestPrefetch(t, sA, 0)

	v1 := strings.Repeat("from A ", 500)
	v2 := strings.Repeat("from B, another Mac ", 500)

	id := createItemForTest(t, m, handleA, "root", "shared.txt", "f", writeTemp(t, v1))
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleA, "args": map[string]any{"trigger": "seed"}})

	// Another client edits the same file and commits.
	handleB := openOnFake(t, m, fake, sA.source)
	bID := resolvePath(t, m, handleB, "shared.txt")
	modifyContent(t, m, handleB, bID, v2)
	call(t, m, map[string]any{"op": "snapshot.create", "handle": handleB, "args": map[string]any{"trigger": "other mac"}})

	before := getItem(t, m, handleA, id)
	if before.Dirty || before.Size != int64(len(v1)) {
		t.Fatalf("before: %+v", before)
	}

	// The working-set feed (or a poll) rebases A while the fetch is between
	// item.get and content.ensure.
	if err := sA.rebaseToLatest(contextForTest()); err != nil {
		t.Fatalf("rebaseToLatest: %v", err)
	}

	out := contentEnsure(t, m, handleA, id, 0, before.Size)
	got := readRegion(t, out.CachePath, 0, before.Size)
	after := getItem(t, m, handleA, id)

	if string(got) == v1 {
		t.Fatal("expected content.ensure to serve the rebased bytes; the race did not happen")
	}

	t.Logf("CONFIRMED: item says version %s size %d, bytes are version %s (size %d)",
		before.Version, before.Size, after.Version, after.Size)

	if after.Version == before.Version {
		t.Fatalf("item.get after the read did not see the rebase: %q both times", after.Version)
	}
}

// A commit between item.get and the read is harmless: the version
// fileproviderd got while the file was dirty stays (prompts/050), and the
// bytes, now read from the repository, are the same. The Swift check must
// not see a change here, or every commit during a fetch would retry it.
func TestFetchCommitBetweenItemGetAndReadKeepsVersionAndBytes(t *testing.T) {
	m := NewManager()
	handle, _ := newFakeSession(t, m)

	v1 := strings.Repeat("committed mid-fetch ", 500)
	id := createItemForTest(t, m, handle, "root", "commit.txt", "f", writeTemp(t, v1))

	before := getItem(t, m, handle, id)
	if !before.Dirty {
		t.Fatalf("before: %+v", before)
	}

	call(t, m, map[string]any{"op": "snapshot.create", "handle": handle, "args": map[string]any{"trigger": "manual"}})

	got := readChunks(t, m, handle, id, before.Size, 4<<20, nil)
	after := getItem(t, m, handle, id)

	if after.Dirty {
		t.Fatalf("still dirty after the commit: %+v", after)
	}

	if string(got) != v1 {
		t.Fatal("bytes after the commit differ from the committed content")
	}

	if after.Version != before.Version || after.Size != before.Size {
		t.Fatalf("commit changed the item fileproviderd would check: %s/%d -> %s/%d",
			before.Version, before.Size, after.Version, after.Size)
	}
}
