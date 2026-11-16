package prefetch

// prompts/179: EvictHierarchy's prefetch.evict on an item still being
// downloaded unlinked its cache file under the growth, so EnsureInto's
// final clone failed ("cloning prefetch cache file: no such file") and
// fileproviderd restarted the whole download.

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

// An Evict while the item is busy waits for the download: the clone still
// succeeds, and the file goes when the last holder releases it.
func TestEvictDuringGrowthDefersTheDrop(t *testing.T) {
	c, dir := openCapCache(t, 1<<30, plentyFree)

	g := newGatedReader()
	dest := filepath.Join(t.TempDir(), "clone")
	done := make(chan error, 1)

	go func() {
		_, err := c.EnsureInto(context.Background(), g, nil, "big", "obj", g.size, 0, 300, dest)
		done <- err
	}()

	<-g.entered

	c.Evict("big") // the user's EvictHierarchy, mid-download

	resident(t, dir, map[string]bool{"big": true})

	close(g.gate)

	if err := <-done; err != nil {
		t.Fatalf("EnsureInto after a mid-download Evict: %v", err)
	}

	verifyBytes(t, dest, 0, 300)

	resident(t, dir, map[string]bool{"big": false})

	if n := c.ResidentCount(); n != 0 {
		t.Fatalf("ResidentCount = %d after release, want 0", n)
	}
}

// A new request for the item after the Evict, but before the download
// that was running finishes, wants the content again: it is kept.
func TestEnsureAfterDeferredEvictKeepsTheEntry(t *testing.T) {
	c, dir := openCapCache(t, 1<<30, plentyFree)

	g := newGatedReader()
	dest := filepath.Join(t.TempDir(), "clone")
	done := make(chan error, 1)

	go func() {
		_, err := c.EnsureInto(context.Background(), g, nil, "big", "obj", g.size, 0, 300, dest)
		done <- err
	}()

	<-g.entered

	c.Evict("big")

	second := make(chan error, 1)

	go func() { // waits on e.lock behind the first
		_, _, err := c.Ensure(context.Background(), &fakeReader{size: 10_000}, nil, "big", "obj", 10_000, 0, 100)
		second <- err
	}()

	waitBusy(t, c, "big", 2)
	close(g.gate)

	if err := <-done; err != nil {
		t.Fatal(err)
	}

	if err := <-second; err != nil {
		t.Fatal(err)
	}

	resident(t, dir, map[string]bool{"big": true})
}

func waitBusy(t *testing.T, c *Cache, item string, n int) {
	t.Helper()

	for i := 0; i < 2000; i++ {
		c.mu.Lock()
		e := c.entries[item]
		ok := e != nil && e.busy >= n
		c.mu.Unlock()

		if ok {
			return
		}

		time.Sleep(time.Millisecond)
	}

	t.Fatalf("%s never reached busy %d", item, n)
}
