package prefetch

// prompts/187: Cache.EnsurePartialInto — the reply it returns is ReplyRange's,
// its clone holds real bytes over the whole reply, and the held ranges it
// records outlive the cache's own bytes.

import (
	"context"
	"path/filepath"
	"testing"
)

const (
	testChunk  = 64 << 10
	testGrowth = 128 << 10
)

func openPartialCache(t *testing.T, dir string, maxFiles int) *Cache {
	t.Helper()

	c, err := OpenOptions(dir, Options{Window: 32 << 10, MaxFiles: maxFiles, ReplyChunk: testChunk, ReplyGrowth: testGrowth}, nil)
	if err != nil {
		t.Fatalf("OpenOptions: %v", err)
	}

	return c
}

// partial runs one EnsurePartialInto for a 4 KiB read at off and checks the
// reply: accepted by the model given what was held, covering the read, and
// real bytes in the clone. It returns the reply.
func partial(t *testing.T, c *Cache, r *fakeReader, item, oid string, off int64) Region {
	t.Helper()

	const align = 4096

	held := c.Held(item, oid)
	end := min64(off+align, r.size)
	dest := filepath.Join(t.TempDir(), "clone")

	_, rep, err := c.EnsurePartialInto(context.Background(), r, nil, item, oid, r.size, off, end, align, dest)
	if err != nil {
		t.Fatalf("EnsurePartialInto(%s at %d): %v", item, off, err)
	}

	checkReply(t, item, held, rep, r.size, off, end, align, testChunk, testGrowth)
	verifyBytes(t, dest, rep.Start, int(rep.Width()))

	if got, want := c.Held(item, oid), mergeAdjacent(append(held, rep)); !regionsEqual(got, want) {
		t.Fatalf("%s: held %v after reply %v, want %v", item, got, rep, want)
	}

	return rep
}

func regionsEqual(a, b []Region) bool {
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

func TestEnsurePartialIntoFollowsTheRule(t *testing.T) {
	c := openPartialCache(t, t.TempDir(), 8)
	defer c.Close()

	r := &fakeReader{size: 4 << 20}

	// The guest's failing shapes, scaled: down, a hole, forward steps, tail.
	for _, off := range []int64{2 << 20, 0, 1 << 20, 64 << 10, 128 << 10, 4<<20 - 4096, 3 << 20} {
		partial(t, c, r, "a", "oid1", off)
	}

	// A forward step above everything held is one chunk.
	c2 := openPartialCache(t, t.TempDir(), 8)
	defer c2.Close()

	if rep := partial(t, c2, r, "b", "oid1", 1<<20+100); rep != (Region{1 << 20, 1<<20 + testChunk}) {
		t.Fatalf("first reply %v, want one chunk", rep)
	}

	if rep := partial(t, c2, r, "b", "oid1", 3<<20); rep != (Region{3 << 20, 3<<20 + testChunk}) {
		t.Fatalf("seek above %v, want one chunk", rep)
	}

	// A read into the hole between them covers up to the top, not past it.
	if rep := partial(t, c2, r, "b", "oid1", 2<<20); rep != (Region{2 << 20, 3<<20 + testChunk}) {
		t.Fatalf("hole fill %v, want [2 MiB, top)", rep)
	}
}

func TestEnsurePartialHeldSurvivesReopenEvictAndCaps(t *testing.T) {
	dir := t.TempDir()
	c := openPartialCache(t, dir, 1)
	r := &fakeReader{size: 4 << 20}

	partial(t, c, r, "a", "oid1", 2<<20)
	held := c.Held("a", "oid1")

	// "a" is partly held, so it's pinned: a second item doesn't evict it
	// even though the cache holds one file at most.
	if _, _, err := c.Ensure(context.Background(), r, nil, "b", "oid1", r.size, 0, 4096); err != nil {
		t.Fatalf("Ensure b: %v", err)
	}

	if c.ResidentCount() != 2 {
		t.Fatalf("resident %d, want 2: the pinned item was evicted", c.ResidentCount())
	}

	// An explicit Evict drops the bytes but not what fileproviderd holds.
	c.Evict("a")

	if got := c.Held("a", "oid1"); !regionsEqual(got, held) {
		t.Fatalf("held after Evict %v, want %v", got, held)
	}

	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	c = openPartialCache(t, dir, 1)
	defer c.Close()

	if got := c.Held("a", "oid1"); !regionsEqual(got, held) {
		t.Fatalf("held after reopen %v, want %v", got, held)
	}

	// The next reply must cover the held range again, from the repository.
	partial(t, c, r, "a", "oid1", 0)

	// New content: fileproviderd starts a new file, nothing is held.
	if got := c.Held("a", "oid2"); got != nil {
		t.Fatalf("held for a new ObjectID %v, want none", got)
	}

	if rep := partial(t, c, r, "a", "oid2", 0); rep != (Region{0, testChunk}) {
		t.Fatalf("first reply for new content %v, want one chunk", rep)
	}
}

func TestMarkHeldWholeFileUnpins(t *testing.T) {
	c := openPartialCache(t, t.TempDir(), 1)
	defer c.Close()

	r := &fakeReader{size: 4 << 20}

	partial(t, c, r, "a", "oid1", 0)
	c.MarkHeld("a", "oid1", r.size, Region{0, r.size})

	if got := c.Held("a", "oid1"); !regionsEqual(got, []Region{{0, r.size}}) {
		t.Fatalf("held %v, want the whole file", got)
	}

	// Wholly held: evictable again.
	if _, _, err := c.Ensure(context.Background(), r, nil, "b", "oid1", r.size, 0, 4096); err != nil {
		t.Fatalf("Ensure b: %v", err)
	}

	if c.ResidentCount() != 1 {
		t.Fatalf("resident %d, want 1", c.ResidentCount())
	}

	// After an evict, a read inside the whole-file range gets the whole file.
	if rep := partial(t, c, r, "a", "oid1", 1<<20); rep != (Region{0, r.size}) {
		t.Fatalf("reply %v, want the whole file", rep)
	}
}
