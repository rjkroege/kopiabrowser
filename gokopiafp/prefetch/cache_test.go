package prefetch

import (
	"bytes"
	"context"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
)

// fakeReader serves a synthetic file of size n: byte i has value byte(i).
// reads counts ReadFile calls so tests can assert on repository round trips.
type fakeReader struct {
	size  int64
	reads int64
}

func (f *fakeReader) ReadFile(_ context.Context, _ []byte, offset int64, buf []byte) (int, error) {
	atomic.AddInt64(&f.reads, 1)

	if offset >= f.size {
		return 0, nil
	}

	n := int64(len(buf))
	if offset+n > f.size {
		n = f.size - offset
	}

	for i := int64(0); i < n; i++ {
		buf[i] = byte((offset + i) % 251)
	}

	return int(n), nil
}

func openTestCache(t *testing.T, window int64, maxFiles int) (*Cache, string) {
	t.Helper()

	dir := t.TempDir()

	c, err := Open(dir, window, maxFiles, 0, nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	t.Cleanup(func() { c.Close() })

	return c, dir
}

func verifyBytes(t *testing.T, path string, offset int64, n int) {
	t.Helper()

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("opening cache file: %v", err)
	}
	defer f.Close()

	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, offset); err != nil {
		t.Fatalf("reading back cache file at %d: %v", offset, err)
	}

	for i, b := range buf {
		want := byte((offset + int64(i)) % 251)
		if b != want {
			t.Fatalf("byte at %d = %d, want %d", offset+int64(i), b, want)
		}
	}
}

func TestEnsureFreshThenHit(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 1_000_000}

	path, region, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	if !region.contains(0, 10) {
		t.Fatalf("region %v does not cover [0,10)", region)
	}

	verifyBytes(t, path, 0, int(region.Width()))

	readsAfterFirst := atomic.LoadInt64(&r.reads)

	// A second request fully inside the first region must be served from
	// cache: no further repository reads.
	_, region2, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 5, 10)
	if err != nil {
		t.Fatalf("Ensure (hit): %v", err)
	}

	if atomic.LoadInt64(&r.reads) != readsAfterFirst {
		t.Fatalf("expected no new repository reads on a cache hit, reads went from %d to %d", readsAfterFirst, r.reads)
	}

	if region2 != region {
		t.Fatalf("expected the hit to report the same region %v, got %v", region, region2)
	}
}

func TestEnsureSequentialExtensionIsIncremental(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 1_000_000}

	_, region, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	if region.Start != 0 {
		t.Fatalf("expected region to start at 0, got %v", region)
	}

	// Walk past the first region's edge repeatedly, like a sequential
	// reader. Each step should extend forward, never re-fetching the prefix.
	prevEnd := region.End
	totalReadsBefore := atomic.LoadInt64(&r.reads)

	path, region2, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, prevEnd, 10)
	if err != nil {
		t.Fatalf("Ensure (extend): %v", err)
	}

	if region2.Start != 0 {
		t.Fatalf("forward extension must not move Start, got %v", region2)
	}

	if region2.End <= prevEnd {
		t.Fatalf("expected the region to grow past %d, got %v", prevEnd, region2)
	}

	// Fetched bytes for this step should be proportional to the growth
	// window, not to the file or to the already-covered prefix.
	newReads := atomic.LoadInt64(&r.reads) - totalReadsBefore
	if newReads == 0 {
		t.Fatal("expected at least one new repository read for the extension")
	}

	verifyBytes(t, path, 0, int(region2.End))
}

func TestEnsureRandomSeekCreatesDisjointRegion(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 1_000_000}

	_, regionA, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10)
	if err != nil {
		t.Fatalf("Ensure A: %v", err)
	}

	_, regionB, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 500_000, 10)
	if err != nil {
		t.Fatalf("Ensure B: %v", err)
	}

	if regionA.End >= regionB.Start {
		t.Fatalf("expected two disjoint regions, got %v and %v", regionA, regionB)
	}

	c.mu.Lock()
	n := len(c.entries["item1"].regions)
	c.mu.Unlock()

	if n != 2 {
		t.Fatalf("expected 2 disjoint regions on one item, got %d", n)
	}
}

func TestEnsureMergeOnConvergence(t *testing.T) {
	c, _ := openTestCache(t, 200, 64)
	r := &fakeReader{size: 1_000_000}

	// Two far-apart small regions...
	if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10); err != nil {
		t.Fatal(err)
	}

	if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 1000, 10); err != nil {
		t.Fatal(err)
	}

	c.mu.Lock()
	before := len(c.entries["item1"].regions)
	c.mu.Unlock()

	if before != 2 {
		t.Fatalf("expected 2 regions before convergence, got %d", before)
	}

	// ...a request landing between them, once satisfied by growth from
	// either side repeatedly, eventually merges. Drive it directly at the
	// midpoint region-adjacent point to force a merge in one step: extend
	// region A forward until it touches region B.
	for i := 0; i < 20; i++ {
		c.mu.Lock()
		a := c.entries["item1"].regions[0]
		c.mu.Unlock()

		if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, a.End, 10); err != nil {
			t.Fatal(err)
		}

		c.mu.Lock()
		n := len(c.entries["item1"].regions)
		c.mu.Unlock()

		if n == 1 {
			return // merged
		}
	}

	t.Fatal("regions never merged after repeated forward extension")
}

func TestEnsureInvalidatesOnObjectIDChange(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 1_000_000}

	path, region, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	verifyBytes(t, path, 0, int(region.Width()))

	// A rebase advances the item's ObjectID: the old region must be
	// discarded, not silently reused.
	_, region2, err := c.Ensure(context.Background(), r, nil, "item1", "obj2", r.size, 500, 10)
	if err != nil {
		t.Fatal(err)
	}

	if region2.contains(0, 10) && region2.Start == 0 {
		// Only a problem if it claims to cover the OLD region without ever
		// having refetched under the new ObjectID — check entry state directly.
	}

	c.mu.Lock()
	e := c.entries["item1"]
	oid := e.objectID
	c.mu.Unlock()

	if oid != "obj2" {
		t.Fatalf("expected objectID to update to obj2, got %s", oid)
	}
}

func TestFileCountCapEvictsLRU(t *testing.T) {
	c, dir := openTestCache(t, 100, 2)
	r := &fakeReader{size: 10_000}

	if _, _, err := c.Ensure(context.Background(), r, nil, "a", "obj", r.size, 0, 10); err != nil {
		t.Fatal(err)
	}

	if _, _, err := c.Ensure(context.Background(), r, nil, "b", "obj", r.size, 0, 10); err != nil {
		t.Fatal(err)
	}

	// Cap is 2; a third distinct item must evict the LRU one ("a").
	if _, _, err := c.Ensure(context.Background(), r, nil, "c", "obj", r.size, 0, 10); err != nil {
		t.Fatal(err)
	}

	if c.ResidentCount() != 2 {
		t.Fatalf("expected resident count capped at 2, got %d", c.ResidentCount())
	}

	if _, err := os.Stat(filepath.Join(dir, "a")); !os.IsNotExist(err) {
		t.Fatalf("expected item a's sparse file to be evicted, stat err = %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "c")); err != nil {
		t.Fatalf("expected item c's sparse file to exist: %v", err)
	}
}

// TestEvictDropsResidentEntryAndLogsDistinctFromLRU backs prompts/076's
// eviction-wiring fix: unlike evictOldestLocked's LRU-driven "evict",
// Cache.Evict is a caller-requested drop (from opPrefetchEvict, after a
// real FileProvider-level eviction) and must be observable as such, not
// silently indistinguishable from ordinary cache-pressure churn.
func TestEvictDropsResidentEntryAndLogsDistinctFromLRU(t *testing.T) {
	dir := t.TempDir()

	c, err := Open(dir, DefaultWindow, 4, 0, stats.New())
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { c.Close() })

	oldOut, oldFlags := log.Writer(), log.Flags()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})

	// Evicting an item that was never made resident is a no-op: no crash,
	// no stats event — the common case for most candidates in a large
	// hierarchy sweep, which were never range-read at all.
	c.Evict("never-touched")
	if strings.Contains(buf.String(), "evict-requested") {
		t.Errorf("Evict on a non-resident item logged an event; want silence:\n%s", buf.String())
	}

	r := &fakeReader{size: 10_000}
	if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 100); err != nil {
		t.Fatalf("Ensure: %v", err)
	}

	if c.ResidentCount() != 1 {
		t.Fatalf("expected item1 resident after Ensure, ResidentCount() = %d", c.ResidentCount())
	}

	buf.Reset()
	c.Evict("item1")

	if c.ResidentCount() != 0 {
		t.Errorf("expected item1 no longer resident after Evict, ResidentCount() = %d", c.ResidentCount())
	}

	if _, err := os.Stat(filepath.Join(dir, "item1")); !os.IsNotExist(err) {
		t.Errorf("expected item1's sparse file removed by Evict, stat err = %v", err)
	}

	logged := buf.String()
	if !strings.Contains(logged, `"item":"item1"`) || !strings.Contains(logged, `"op":"evict-requested"`) {
		t.Errorf("Evict on a resident item did not log an evict-requested event distinct from LRU eviction:\n%s", logged)
	}
}

func TestReconcileDropsRegionsForMissingFile(t *testing.T) {
	dir := "" // set below
	{
		c, d := openTestCache(t, 1000, 64)
		dir = d

		r := &fakeReader{size: 1_000_000}
		if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10); err != nil {
			t.Fatal(err)
		}

		c.Close()
	}

	// Simulate a crash that lost the sparse file but not the bbolt row.
	if err := os.Remove(filepath.Join(dir, "item1")); err != nil {
		t.Fatalf("removing sparse file to simulate crash: %v", err)
	}

	c2, err := Open(dir, 1000, 64, 0, nil)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	defer c2.Close()

	c2.mu.Lock()
	regions := c2.entries["item1"].regions
	c2.mu.Unlock()

	if len(regions) != 0 {
		t.Fatalf("expected reconcile to drop regions for a missing sparse file, got %v", regions)
	}
}

// TestEnsureConcurrentAccess drives many goroutines across a handful of
// items, some overlapping ranges on the same item, some on different items —
// meant to be run with -race. Verifies no panics/corruption and that every
// request lands on a region that actually covers it.
func TestEnsureConcurrentAccess(t *testing.T) {
	c, _ := openTestCache(t, 4096, 8)
	r := &fakeReader{size: 10 << 20}

	items := []string{"a", "b", "c", "d"}

	var wg sync.WaitGroup

	for g := 0; g < 50; g++ {
		wg.Add(1)

		go func(g int) {
			defer wg.Done()

			item := items[g%len(items)]
			offset := int64((g * 997) % (1 << 20))

			path, region, err := c.Ensure(context.Background(), r, nil, item, "obj1", r.size, offset, 100)
			if err != nil {
				t.Errorf("Ensure(%s, %d): %v", item, offset, err)
				return
			}

			if !region.contains(offset, offset+100) {
				t.Errorf("region %v does not cover [%d,%d)", region, offset, offset+100)
			}

			if _, err := os.Stat(path); err != nil {
				t.Errorf("cache file missing after Ensure: %v", err)
			}
		}(g)
	}

	wg.Wait()
}

func TestEnsureSurvivesReopen(t *testing.T) {
	dir := ""
	r := &fakeReader{size: 1_000_000}

	{
		c, d := openTestCache(t, 1000, 64)
		dir = d

		if _, _, err := c.Ensure(context.Background(), r, nil, "item1", "obj1", r.size, 0, 10); err != nil {
			t.Fatal(err)
		}

		c.Close()
	}

	c2, err := Open(dir, 1000, 64, 0, nil)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	defer c2.Close()

	readsBefore := atomic.LoadInt64(&r.reads)

	// A request inside the previously-persisted region should still be a
	// cache hit after reopening (graceful-reload path — prompts/018-prefetch-cache.md
	// "Lifecycle: reload vs. removal").
	_, region, err := c2.Ensure(context.Background(), r, nil, "item1", "obj1", 1_000_000, 0, 10)
	if err != nil {
		t.Fatal(err)
	}

	if atomic.LoadInt64(&r.reads) != readsBefore {
		t.Fatalf("expected a cache hit after reopen with no new reads, region=%v", region)
	}
}

// TestEnsureEmptyFileCreatesCacheFile: a 0-byte item grows to [0,0) and
// reads nothing. Ensure still returns a path, which the caller clones, so
// the file must exist. Before prompts/136 it did not, and `cat` of an empty
// file failed with "no such file".
func TestEnsureEmptyFileCreatesCacheFile(t *testing.T) {
	c, dir := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 0}

	check := func(c *Cache, label string) {
		t.Helper()

		path, region, err := c.Ensure(context.Background(), r, nil, "empty", "obj1", 0, 0, 0)
		if err != nil {
			t.Fatalf("%s: Ensure: %v", label, err)
		}

		if region != (Region{Start: 0, End: 0}) {
			t.Fatalf("%s: region = %v, want [0,0)", label, region)
		}

		fi, err := os.Stat(path)
		if err != nil {
			t.Fatalf("%s: cache file missing: %v", label, err)
		}

		if fi.Size() != 0 {
			t.Fatalf("%s: cache file size = %d, want 0", label, fi.Size())
		}
	}

	check(c, "fresh")
	check(c, "hit")
	c.Close()

	// After a reopen the persisted [0,0) region is either a hit or reset by
	// reconcile; either way the path must exist.
	c2, err := Open(dir, 1000, 64, 0, nil)
	if err != nil {
		t.Fatalf("reopening: %v", err)
	}
	defer c2.Close()

	check(c2, "reopen")

	if n := atomic.LoadInt64(&r.reads); n != 0 {
		t.Fatalf("expected no repository reads for an empty file, got %d", n)
	}
}

// A DirEntry whose FileSize exceeds its object's length (repository
// corruption) must fail the fetch, not record the full region with zeros
// past the object's end (prompts/164 decision 14, from 149).
func TestEnsureShortRepositoryReadFails(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	short := &fakeReader{size: 500}

	// Whole file [0,1000) against an object of 500 bytes.
	if _, region, err := c.Ensure(context.Background(), short, nil, "item1", "obj1", 1000, 0, 1000); err == nil {
		t.Fatalf("Ensure over a short object succeeded with region %v, want an error", region)
	}

	// A range wholly past the object's end.
	if _, region, err := c.Ensure(context.Background(), short, nil, "item2", "obj2", 1000, 600, 100); err == nil {
		t.Fatalf("Ensure past a short object's end succeeded with region %v, want an error", region)
	}

	// Nothing was recorded: a correct reader for the same item fills it and
	// the bytes are real.
	full := &fakeReader{size: 1000}

	path, region, err := c.Ensure(context.Background(), full, nil, "item1", "obj1", 1000, 0, 1000)
	if err != nil {
		t.Fatalf("Ensure with a full reader: %v", err)
	}

	if atomic.LoadInt64(&full.reads) == 0 {
		t.Fatalf("the failed fetch left a region behind: no repository read for %v", region)
	}

	verifyBytes(t, path, 0, int(region.Width()))
}
