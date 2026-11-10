package prefetch

// prompts/149 (120 sub-prompt G step 1): a property test over sequences of
// Ensure calls. Whatever order requests arrive in, every returned region
// must cover the request, lie within [0, size], and the cache file must
// hold the item's real bytes over the whole region. The Swift side reports
// that region to fileproviderd as the fetched range, so a byte in it that
// was never read from the repository is a byte of wrong content on disk.

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"testing"
)

func TestEnsurePropertyRegionsHoldRealBytes(t *testing.T) {
	const iterations = 120

	rng := rand.New(rand.NewSource(149))

	// One cache, one window, a fresh item per iteration: opening a cache per
	// iteration costs more than the test itself.
	const window = 8 << 10

	c, _ := openTestCache(t, window, iterations+1)

	for it := 0; it < iterations; it++ {
		size := int64(rng.Intn(8 * window))
		item := fmt.Sprintf("item-%d", it)
		r := &fakeReader{size: size}

		var history [][2]int64

		for step := 0; step < 1+rng.Intn(8); step++ {
			// A request somewhere in the file, now and then the whole file
			// (fetchContents asks for [0, size)).
			var off, length int64

			if size > 0 && rng.Intn(4) == 0 {
				off, length = 0, size
			} else if size > 0 {
				off = rng.Int63n(size)
				length = rng.Int63n(size-off) + 1
			}

			history = append(history, [2]int64{off, length})

			path, reg, err := c.Ensure(context.Background(), r, nil, item, "oid", size, off, length)
			if err != nil {
				t.Fatalf("iteration %d (size %d, window %d, requests %v): Ensure: %v", it, size, window, history, err)
			}

			if reg.Start > off || reg.End < off+length {
				t.Fatalf("iteration %d (size %d, window %d, requests %v): region [%d,%d) does not cover [%d,%d)",
					it, size, window, history, reg.Start, reg.End, off, off+length)
			}

			if reg.Start < 0 || reg.End > size {
				t.Fatalf("iteration %d (size %d, window %d, requests %v): region [%d,%d) outside [0,%d]",
					it, size, window, history, reg.Start, reg.End, size)
			}

			checkRegionBytes(t, path, reg, func() string {
				return "requests " + formatHistory(history)
			})
		}
	}
}

func checkRegionBytes(t *testing.T, path string, reg Region, what func() string) {
	t.Helper()

	if reg.Width() == 0 {
		return
	}

	buf := make([]byte, reg.Width())

	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("%s: opening cache file: %v", what(), err)
	}
	defer f.Close()

	if _, err := f.ReadAt(buf, reg.Start); err != nil {
		t.Fatalf("%s: reading region [%d,%d): %v", what(), reg.Start, reg.End, err)
	}

	for i, b := range buf {
		at := reg.Start + int64(i)
		if want := byte(at % 251); b != want {
			t.Fatalf("%s: region [%d,%d): byte at %d = %d, want %d (never read from the repository)",
				what(), reg.Start, reg.End, at, b, want)
		}
	}
}

func formatHistory(h [][2]int64) string {
	s := ""
	for _, r := range h {
		s += fmt.Sprintf("[%d,%d) ", r[0], r[0]+r[1])
	}

	return s
}

// The shape the property test found (prompts/149): a partial fetch deep in a
// file makes a region that starts past 0 (Quick Look reading near the end of
// a large video), then fetchContents asks for the whole file. Growth used to
// claim [0, size) after reading only [region end, size), so the clone handed
// to fileproviderd held zeros in [0, region start).
func TestEnsureWholeFileAfterSeekReadsBothSides(t *testing.T) {
	c, _ := openTestCache(t, 1000, 64)
	r := &fakeReader{size: 100_000}

	_, seek, err := c.Ensure(context.Background(), r, nil, "item", "obj", r.size, 50_000, 10)
	if err != nil {
		t.Fatalf("Ensure seek: %v", err)
	}

	if seek.Start == 0 || seek.End == r.size {
		t.Fatalf("seek region %v should be strictly inside the file", seek)
	}

	path, whole, err := c.Ensure(context.Background(), r, nil, "item", "obj", r.size, 0, r.size)
	if err != nil {
		t.Fatalf("Ensure whole file: %v", err)
	}

	if whole != (Region{0, r.size}) {
		t.Fatalf("whole-file region = %v, want [0,%d)", whole, r.size)
	}

	verifyBytes(t, path, 0, int(r.size))
}
