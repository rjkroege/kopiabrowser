package prefetch

// Byte-cap tests (prompts/132). window is 100 here, so the 2*window floor
// is 200 bytes, and Ensure(0, 100) on a fresh item makes a 100-byte region.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

const testWindow = 100

func plentyFree(string) (int64, error) { return 1 << 40, nil }

func openCapCache(t *testing.T, maxBytes int64, free FreeSpaceFunc) (*Cache, string) {
	t.Helper()

	dir := t.TempDir()

	c, err := OpenOptions(dir, Options{Window: testWindow, MaxFiles: 64, MaxBytes: maxBytes, FreeSpace: free}, nil)
	if err != nil {
		t.Fatalf("OpenOptions: %v", err)
	}

	t.Cleanup(func() { c.Close() })

	return c, dir
}

func ensure(t *testing.T, c *Cache, r Reader, item string, offset, length int64) string {
	t.Helper()

	path, _, err := c.Ensure(context.Background(), r, nil, item, "obj", 10_000, offset, length)
	if err != nil {
		t.Fatalf("Ensure(%s, %d, %d): %v", item, offset, length, err)
	}

	return path
}

func resident(t *testing.T, dir string, want map[string]bool) {
	t.Helper()

	for item, in := range want {
		_, err := os.Stat(filepath.Join(dir, item))
		if in && err != nil {
			t.Errorf("item %s: want its cache file, stat: %v", item, err)
		}

		if !in && !os.IsNotExist(err) {
			t.Errorf("item %s: want it evicted, stat err = %v", item, err)
		}
	}
}

func TestByteCapEvictsLeastRecentlyUsed(t *testing.T) {
	c, dir := openCapCache(t, 250, plentyFree)
	r := &fakeReader{size: 10_000}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)
	ensure(t, c, r, "a", 0, 10) // hit: a is now the most recent

	if got := c.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes = %d, want 200", got)
	}

	// 300 > 250: b, the least recently used, goes; a stays.
	ensure(t, c, r, "c", 0, 100)

	resident(t, dir, map[string]bool{"a": true, "b": false, "c": true})

	if got := c.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes = %d, want 200", got)
	}

	// Growing an existing entry counts too: a goes to 200 bytes, so c
	// (now the least recent) is evicted.
	ensure(t, c, r, "a", 100, 1)

	resident(t, dir, map[string]bool{"a": true, "c": false})

	if got := c.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes = %d, want 200", got)
	}
}

// Without a clone the caller reads the cache file after Ensure returns, so
// an entry larger than the cap stays and everything else goes. It's the
// first to go once another item is touched.
func TestEntryLargerThanCapKeptAloneUntilNextItem(t *testing.T) {
	c, dir := openCapCache(t, 200, plentyFree)
	r := &fakeReader{size: 10_000}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)

	path := ""
	for off := int64(0); off < 300; off += 100 {
		path = ensure(t, c, r, "big", off, 100)
	}

	resident(t, dir, map[string]bool{"a": false, "b": false, "big": true})
	verifyBytes(t, path, 0, 300)

	if got := c.ResidentBytes(); got != 300 {
		t.Fatalf("resident bytes = %d, want 300 (big alone)", got)
	}

	ensure(t, c, r, "d", 0, 100)

	resident(t, dir, map[string]bool{"big": false, "d": true})

	if got := c.ResidentBytes(); got != 100 {
		t.Fatalf("resident bytes = %d, want 100", got)
	}
}

// With a clone the caller already has the bytes: an entry larger than the
// cap is served and dropped, and the other entries stay.
func TestEntryLargerThanCapServedNotRetained(t *testing.T) {
	c, dir := openCapCache(t, 250, plentyFree)
	r := &fakeReader{size: 10_000}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)

	dest := filepath.Join(t.TempDir(), "clone")

	region, err := c.EnsureInto(context.Background(), r, nil, "big", "obj", r.size, 0, 300, dest)
	if err != nil {
		t.Fatalf("EnsureInto: %v", err)
	}

	if region.Start != 0 || region.End < 300 {
		t.Fatalf("region = %+v, want it to cover [0,300)", region)
	}

	verifyBytes(t, dest, 0, 300)
	resident(t, dir, map[string]bool{"a": true, "b": true, "big": false})

	if got := c.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes = %d, want 200", got)
	}
}

// A clone of an entry under the cap leaves the entry resident, and the
// next request is a hit.
func TestEnsureIntoKeepsEntryUnderCap(t *testing.T) {
	c, dir := openCapCache(t, 0, plentyFree)
	r := &fakeReader{size: 10_000}

	dest := filepath.Join(t.TempDir(), "clone")
	if _, err := c.EnsureInto(context.Background(), r, nil, "a", "obj", r.size, 0, 100, dest); err != nil {
		t.Fatal(err)
	}

	verifyBytes(t, dest, 0, 100)
	resident(t, dir, map[string]bool{"a": true})

	reads := r.reads

	dest2 := filepath.Join(t.TempDir(), "clone2")
	if _, err := c.EnsureInto(context.Background(), r, nil, "a", "obj", r.size, 10, 50, dest2); err != nil {
		t.Fatal(err)
	}

	if r.reads != reads {
		t.Fatalf("second EnsureInto read the repository (%d reads, want %d)", r.reads, reads)
	}

	verifyBytes(t, dest2, 0, 100)
}

func TestByteCapFromFreeSpace(t *testing.T) {
	free := int64(3000)
	freeFn := func(string) (int64, error) { return free, nil }

	c, dir := openCapCache(t, 0, freeFn)
	r := &fakeReader{size: 10_000}

	if got := c.ByteCap(); got != 300 {
		t.Fatalf("cap at open = %d, want 300 (10%% of 3000 free)", got)
	}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)
	ensure(t, c, r, "c", 0, 100)

	// The cache's own bytes count as available: (3000+300)/10 = 330.
	if got := c.ByteCap(); got != 330 {
		t.Fatalf("cap = %d, want 330", got)
	}

	resident(t, dir, map[string]bool{"a": true, "b": true, "c": true})

	// Free space drops: (1500+400)/10 = 190, under the 200 floor, so the
	// cap is 200 and only the two most recent entries fit.
	free = 1500

	ensure(t, c, r, "d", 0, 100)

	if got := c.ByteCap(); got != 200 {
		t.Fatalf("cap = %d, want the 200 floor", got)
	}

	resident(t, dir, map[string]bool{"a": false, "b": false, "c": true, "d": true})
}

func TestByteCapNeverAboveMaxBytes(t *testing.T) {
	c, _ := openCapCache(t, 250, plentyFree)

	if got := c.ByteCap(); got != 250 {
		t.Fatalf("cap = %d, want MaxBytes 250", got)
	}
}

func TestByteCapFreeSpaceErrorFallsBackToMaxBytes(t *testing.T) {
	c, _ := openCapCache(t, 1234, func(string) (int64, error) { return 0, errors.New("statfs failed") })

	if got := c.ByteCap(); got != 1234 {
		t.Fatalf("cap = %d, want MaxBytes 1234", got)
	}
}

func TestDefaultByteCapUsesStatfs(t *testing.T) {
	dir := t.TempDir()

	c, err := Open(dir, 0, 0, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	free, err := StatfsFree(dir)
	if err != nil {
		t.Fatal(err)
	}

	want := min64(DefaultMaxBytes, max64(2*DefaultWindow, free/FreeSpaceDivisor))
	if got := c.ByteCap(); got != want {
		t.Fatalf("cap = %d, want %d (free %d)", got, want, free)
	}
}

// A cache reopened over its cap (left by an older build, or a smaller
// cap) is trimmed at Open.
func TestOpenTrimsOverCapCache(t *testing.T) {
	dir := t.TempDir()
	r := &fakeReader{size: 10_000}

	c, err := OpenOptions(dir, Options{Window: testWindow, FreeSpace: plentyFree}, nil)
	if err != nil {
		t.Fatal(err)
	}

	for _, item := range []string{"a", "b", "c"} {
		ensure(t, c, r, item, 0, 100)
	}

	c.Close()

	c2, err := OpenOptions(dir, Options{Window: testWindow, MaxBytes: 200, FreeSpace: plentyFree}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()

	if got := c2.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes after reopen = %d, want 200", got)
	}

	resident(t, dir, map[string]bool{"a": false, "b": true, "c": true})
}

// gatedReader blocks every read until gate is closed.
type gatedReader struct {
	fakeReader
	entered chan struct{}
	gate    chan struct{}
}

func newGatedReader() *gatedReader {
	return &gatedReader{fakeReader: fakeReader{size: 10_000}, entered: make(chan struct{}, 1), gate: make(chan struct{})}
}

// A growth's bytes are reserved before the fetch: room is made first, so
// the disk peak stays near the cap.
func TestGrowthMakesRoomBeforeFetching(t *testing.T) {
	c, dir := openCapCache(t, 250, plentyFree)
	r := &fakeReader{size: 10_000}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)

	g := newGatedReader()
	done := make(chan error, 1)

	go func() {
		_, _, err := c.Ensure(context.Background(), g, nil, "c", "obj", g.size, 0, 100)
		done <- err
	}()

	<-g.entered

	// c's fetch hasn't written a byte yet, and a is already gone.
	resident(t, dir, map[string]bool{"a": false, "b": true})

	close(g.gate)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if got := c.ResidentBytes(); got != 200 {
		t.Fatalf("resident bytes = %d, want 200", got)
	}
}

func (g *gatedReader) ReadFile(ctx context.Context, de []byte, offset int64, buf []byte) (int, error) {
	select {
	case g.entered <- struct{}{}:
	default:
	}

	<-g.gate

	return g.fakeReader.ReadFile(ctx, de, offset, buf)
}

// An entry mid-growth is never evicted, even at the front of the LRU list:
// its file must not vanish under the growth or the clone that follows.
func TestBusyEntryNotEvicted(t *testing.T) {
	c, dir := openCapCache(t, 350, plentyFree)
	r := &fakeReader{size: 10_000}

	ensure(t, c, r, "a", 0, 100)
	ensure(t, c, r, "b", 0, 100)

	g := newGatedReader()
	dest := filepath.Join(t.TempDir(), "clone")
	done := make(chan error, 1)

	go func() { // grows a to [0,200): 200 resident + 100 reserved
		_, err := c.EnsureInto(context.Background(), g, nil, "a", "obj", g.size, 100, 1, dest)
		done <- err
	}()

	<-g.entered

	ensure(t, c, r, "b", 0, 10)  // hit: LRU order is now a, b
	ensure(t, c, r, "c", 0, 100) // 400 > 350: a is first but busy, so b goes

	resident(t, dir, map[string]bool{"a": true, "b": false, "c": true})

	close(g.gate)

	if err := <-done; err != nil {
		t.Fatalf("EnsureInto: %v", err)
	}

	verifyBytes(t, dest, 0, 200)
}
