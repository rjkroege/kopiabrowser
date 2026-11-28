package session

// prompts/181 part 2: a debounce snapshot leaves a large item that is still
// being written at its committed version; everything else commits.

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
)

// testClock is a hold clock the test moves by hand.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.t
}

func (c *testClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.t = c.t.Add(d)
}

const (
	testHoldSize  = 1 << 20
	testHoldQuiet = 10 * time.Minute
)

// holdSession is a heldSession (no debounce fires on its own) with a 1 MB
// hold size and a clock the test controls.
func holdSession(t *testing.T) (*Manager, uint64, *Session, *testClock) {
	t.Helper()

	m, handle, s := heldSession(t)
	clk := &testClock{t: time.Now()}
	s.hold.size, s.hold.quiet, s.hold.now = testHoldSize, testHoldQuiet, clk.now

	t.Cleanup(s.stopHoldWake)

	return m, handle, s, clk
}

// bigFile writes a 2 MB file (over testHoldSize) starting with head.
func bigFile(t *testing.T, head string) string {
	t.Helper()

	p := filepath.Join(t.TempDir(), "big")
	if err := os.WriteFile(p, []byte(head), 0o644); err != nil {
		t.Fatal(err)
	}

	if err := os.Truncate(p, 2<<20); err != nil {
		t.Fatal(err)
	}

	return p
}

// latestEntry is the entry at p (slash-separated) in the source's latest
// snapshot, or nil when there is none.
func latestEntry(t *testing.T, s *Session, p string) (string, *snapshot.DirEntry) {
	t.Helper()

	latest, err := s.repo.LatestSnapshot(contextForTest(), s.source)
	if err != nil {
		t.Fatal(err)
	}

	cur := latest.RootEntry

	var de *snapshot.DirEntry

	for _, elem := range strings.Split(p, "/") {
		children, err := s.repo.ReadDir(contextForTest(), cur)
		if err != nil {
			t.Fatalf("ReadDir toward %s: %v", p, err)
		}

		de = nil

		for _, c := range children {
			d, err := gokopiafp.DecodeDirEntry(c)
			if err != nil {
				t.Fatal(err)
			}

			if d.Name == elem {
				de, cur = d, c
				break
			}
		}

		if de == nil {
			return latest.ID, nil
		}
	}

	return latest.ID, de
}

func holdCreate(t *testing.T, m *Manager, handle uint64, name, contentPath string) Item {
	t.Helper()

	return itemFrom(t, call(t, m, map[string]any{
		"op": "item.create", "handle": handle,
		"args": map[string]any{"parentID": "root", "name": name, "type": "f", "contentPath": contentPath},
	}))
}

func holdModify(t *testing.T, m *Manager, handle uint64, id, contentPath string) {
	t.Helper()

	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": id, "contentPath": contentPath},
	})
}

func stillModified(t *testing.T, s *Session, id string) {
	t.Helper()

	for _, rec := range s.st.ModifiedRecords() {
		if rec.ID == id {
			return
		}
	}

	t.Fatalf("item %q is no longer modified", id)
}

// A new large file is left out of a debounce snapshot while a small one in
// the same batch commits; once quiet for holdQuiet it goes in.
func TestDebounceHoldsNewLargeFileAndCommitsTheRest(t *testing.T) {
	m, handle, s, clk := holdSession(t)

	big := holdCreate(t, m, handle, "disk.img", bigFile(t, "v1"))
	holdCreate(t, m, handle, "small.txt", writeTemp(t, "small"))

	s.doSnapshot("debounce")

	if _, de := latestEntry(t, s, "small.txt"); de == nil {
		t.Fatal("small.txt isn't in the debounce snapshot")
	}

	if _, de := latestEntry(t, s, "disk.img"); de != nil {
		t.Fatal("the new large file went into the snapshot while it was held")
	}

	stillModified(t, s, big.ID)

	clk.advance(testHoldQuiet)
	s.doSnapshot("debounce")

	if _, de := latestEntry(t, s, "disk.img"); de == nil || de.FileSize != 2<<20 {
		t.Fatalf("disk.img after the hold expired: %+v", de)
	}
}

// A committed large file whose new contents are still being written stays
// at its committed version in a debounce snapshot, and each new write
// restarts the hold.
func TestDebounceHoldsModifiedLargeFileAtCommittedVersion(t *testing.T) {
	m, handle, s, clk := holdSession(t)

	big := holdCreate(t, m, handle, "disk.img", bigFile(t, "v1"))
	snapshotNow(t, m, handle)

	_, v1 := latestEntry(t, s, "disk.img")

	holdModify(t, m, handle, big.ID, bigFile(t, "v2"))
	holdCreate(t, m, handle, "other.txt", writeTemp(t, "x"))
	s.doSnapshot("debounce")

	if _, de := latestEntry(t, s, "disk.img"); de == nil || de.ObjectID != v1.ObjectID {
		t.Fatalf("held disk.img = %+v, want the committed v1 %v", de, v1.ObjectID)
	}

	if _, de := latestEntry(t, s, "other.txt"); de == nil {
		t.Fatal("other.txt isn't in the snapshot")
	}

	stillModified(t, s, big.ID)

	// Another write 9 minutes in restarts the hold.
	clk.advance(9 * time.Minute)
	holdModify(t, m, handle, big.ID, bigFile(t, "v3"))
	clk.advance(2 * time.Minute)

	before, _ := latestEntry(t, s, "disk.img")
	s.doSnapshot("debounce")

	if after, _ := latestEntry(t, s, "disk.img"); after != before {
		t.Fatalf("a debounce run with only the held item modified made snapshot %s", after)
	}

	clk.advance(testHoldQuiet)
	s.doSnapshot("debounce")

	if _, de := latestEntry(t, s, "disk.img"); de == nil || de.ObjectID == v1.ObjectID {
		t.Fatalf("disk.img after the hold expired is still v1: %+v", de)
	}
}

// A package being replaced (a running VM's bundle) stays at its committed
// tree, its deletions included, while the rest commits; then the new tree
// goes in whole.
func TestDebounceHoldsLargePackage(t *testing.T) {
	m, handle, s, clk := holdSession(t)

	files := map[string]string{"Data/disk.img": strings.Repeat("a", 2<<20), "config.plist": "v1\n", "old.txt": "goes away\n"}
	pkg := createPackageItem(t, m, handle, writeBundle(t, files))
	snapshotNow(t, m, handle)

	v2 := map[string]string{"Data/disk.img": strings.Repeat("b", 2<<20), "config.plist": "v2, longer\n"}
	call(t, m, map[string]any{
		"op": "item.modify", "handle": handle,
		"args": map[string]any{"itemID": pkg.ID, "contentPath": writeBundle(t, v2), "packageType": nibType},
	})
	holdCreate(t, m, handle, "other.txt", writeTemp(t, "x"))
	s.doSnapshot("debounce")

	id, _ := latestEntry(t, s, "other.txt")
	sameMap(t, "held package", snapshotTree(t, s, id, "MainMenu.nib"), snapshotWant(files))

	// The deletion of old.txt wasn't in that snapshot, so its tombstone
	// mustn't claim to be captured by it (prompts/047's lineage check).
	pendingTombstone := false
	for _, rec := range s.st.ModifiedRecords() {
		if rec.Tombstone && rec.Name == "old.txt" {
			pendingTombstone = true
		}
	}

	if !pendingTombstone {
		t.Fatal("old.txt's tombstone was marked captured by a snapshot that still has old.txt")
	}

	clk.advance(testHoldQuiet)
	s.doSnapshot("debounce")

	id, _ = latestEntry(t, s, "MainMenu.nib")
	sameMap(t, "package after the hold expired", snapshotTree(t, s, id, "MainMenu.nib"), snapshotWant(v2))
}

// Snapshot Now holds nothing.
func TestManualSnapshotHoldsNothing(t *testing.T) {
	m, handle, s, _ := holdSession(t)

	holdCreate(t, m, handle, "disk.img", bigFile(t, "v1"))
	snapshotNow(t, m, handle)

	if _, de := latestEntry(t, s, "disk.img"); de == nil {
		t.Fatal("Snapshot Now left the large file out")
	}
}

// A small file is never held.
func TestDebounceDoesntHoldSmallFiles(t *testing.T) {
	m, handle, s, _ := holdSession(t)

	holdCreate(t, m, handle, "small.txt", writeTemp(t, "small"))
	s.doSnapshot("debounce")

	if _, de := latestEntry(t, s, "small.txt"); de == nil {
		t.Fatal("small.txt was held")
	}
}

// Closing the session commits a held item, even when the last debounce run
// held everything and so left no burst for the shutdown flush.
func TestCloseCommitsHeldItem(t *testing.T) {
	m := NewManager()

	events := make(chan string, 64)
	m.SetEventSink(func(j string) { events <- j })

	handle := openSession(t, m, false)
	s := retargetSession(t, m, handle) // a 30 ms debouncer that fires on its own
	s.hold.size, s.hold.quiet = testHoldSize, testHoldQuiet

	holdCreate(t, m, handle, "disk.img", bigFile(t, "v1"))

	// Let the debouncer run its pass, which holds everything and commits
	// nothing.
	time.Sleep(300 * time.Millisecond)

	if !s.hasHolds() {
		t.Fatal("disk.img wasn't held")
	}

	select {
	case e := <-events:
		if strings.Contains(e, "snapshot.") {
			t.Fatalf("a snapshot ran while the only change was held: %s", e)
		}
	default:
	}

	s.close(context.Background())

	if !waitForEvent(t, events, `"kind":"snapshot.completed"`, 30*time.Second) {
		t.Fatal("closing the session didn't commit the held item")
	}
}
