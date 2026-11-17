package prefetch

// prompts/180: zero runs read from the repository stay holes in the cache
// file and in the clone handed to fileproviderd, so a sparse VM image isn't
// materialized fully allocated.

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// zeroRunReader: pattern bytes except [zeroFrom, zeroTo), which is zero.
type zeroRunReader struct {
	size, zeroFrom, zeroTo int64
}

func (z *zeroRunReader) byteAt(off int64) byte {
	if off >= z.zeroFrom && off < z.zeroTo {
		return 0
	}
	return byte(off%251) | 1 // never 0, so a data run has no zero block
}

func (z *zeroRunReader) ReadFile(_ context.Context, _ []byte, offset int64, buf []byte) (int, error) {
	if offset >= z.size {
		return 0, nil
	}
	n := min(int64(len(buf)), z.size-offset)
	for i := range n {
		buf[i] = z.byteAt(offset + i)
	}
	return int(n), nil
}

func allocated(t *testing.T, path string) (size, alloc int64) {
	t.Helper()
	var st syscall.Stat_t
	if err := syscall.Stat(path, &st); err != nil {
		t.Fatal(err)
	}
	return st.Size, st.Blocks * 512
}

func checkContent(t *testing.T, path string, z *zeroRunReader) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if int64(len(got)) != z.size {
		t.Fatalf("%s: size %d, want %d", path, len(got), z.size)
	}
	want := make([]byte, z.size)
	z.ReadFile(context.Background(), nil, 0, want) //nolint:errcheck
	if !bytes.Equal(got, want) {
		t.Fatalf("%s: content differs from the object", path)
	}
}

func TestZeroRunsStayHoles(t *testing.T) {
	const mib = 1 << 20
	// 8 MiB data, 48 MiB + 100 KiB zeros (not chunk-aligned), data to 64 MiB.
	z := &zeroRunReader{size: 64 * mib, zeroFrom: 8 * mib, zeroTo: 56*mib + 100<<10}

	c, err := OpenOptions(t.TempDir(), Options{Window: 128 * mib, MaxFiles: 4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })

	dest := filepath.Join(t.TempDir(), "clone")
	if _, err := c.EnsureInto(context.Background(), z, nil, "vm", "obj", z.size, 0, z.size, dest); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{c.PathFor("vm"), dest} {
		size, alloc := allocated(t, p)
		if size != z.size {
			t.Fatalf("%s: size %d, want %d", p, size, z.size)
		}
		if alloc > 20*mib {
			t.Errorf("%s: %d bytes allocated for %d bytes of data in a %d-byte file; the zero run wasn't left as a hole",
				p, alloc, z.size-(z.zeroTo-z.zeroFrom), size)
		}
		checkContent(t, p, z)
	}
}

// A file that ends in zeros still has its full length.
func TestTrailingZerosKeepTheLength(t *testing.T) {
	const mib = 1 << 20
	z := &zeroRunReader{size: 12 * mib, zeroFrom: 1 * mib, zeroTo: 12 * mib}

	c, err := OpenOptions(t.TempDir(), Options{Window: 32 * mib, MaxFiles: 4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })

	dest := filepath.Join(t.TempDir(), "clone")
	if _, err := c.EnsureInto(context.Background(), z, nil, "tail", "obj", z.size, 0, z.size, dest); err != nil {
		t.Fatal(err)
	}
	checkContent(t, dest, z)
	if _, alloc := allocated(t, dest); alloc > 2*mib {
		t.Errorf("trailing zero run allocated: %d bytes for 1 MiB of data", alloc)
	}
}

// The byte-copy fallback (no clonefile across volumes) keeps holes too.
func TestCopyFallbackKeepsHoles(t *testing.T) {
	const mib = 1 << 20
	dir := t.TempDir()
	src := filepath.Join(dir, "src")
	f, err := os.Create(src)
	if err != nil {
		t.Fatal(err)
	}
	data := bytes.Repeat([]byte{7}, mib)
	f.WriteAt(data, 0)                  //nolint:errcheck
	f.WriteAt(data, 40*mib)             //nolint:errcheck
	f.WriteAt(data[:4096], 48*mib-4096) //nolint:errcheck
	f.Close()                           //nolint:errcheck

	_, srcAlloc := allocated(t, src)

	dst := filepath.Join(dir, "dst")
	if err := copyKeepingHoles(src, dst); err != nil {
		t.Fatal(err)
	}

	size, alloc := allocated(t, dst)
	if size != 48*mib || alloc > srcAlloc+holeBlock {
		t.Fatalf("copy: size %d alloc %d, want 48 MiB with about the source's %d allocated", size, alloc, srcAlloc)
	}
	a, _ := os.ReadFile(src)
	b, _ := os.ReadFile(dst)
	if !bytes.Equal(a, b) {
		t.Fatal("copy differs")
	}
}

// A partial fetch's clone gets real zeros over its reported range; the
// rest of the clone and the cache file keep their holes.
func TestFillHolesOnlyInTheRange(t *testing.T) {
	const mib = 1 << 20
	z := &zeroRunReader{size: 64 * mib, zeroFrom: 8 * mib, zeroTo: 56 * mib}

	c, err := OpenOptions(t.TempDir(), Options{Window: 128 * mib, MaxFiles: 4}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })

	dest := filepath.Join(t.TempDir(), "partial")
	if _, err := c.EnsureInto(context.Background(), z, nil, "vm", "obj", z.size, 0, z.size, dest); err != nil {
		t.Fatal(err)
	}
	_, before := allocated(t, dest)

	if err := FillHoles(dest, 6*mib, 12*mib); err != nil {
		t.Fatal(err)
	}

	_, after := allocated(t, dest)
	if grew := after - before; grew < 4*mib || grew > 5*mib {
		t.Errorf("FillHoles allocated %d bytes, want the 4 MiB of hole in [6,12) MiB", grew)
	}
	if _, cacheAlloc := allocated(t, c.PathFor("vm")); cacheAlloc > 20*mib {
		t.Errorf("the cache file lost its holes: %d allocated", cacheAlloc)
	}
	checkContent(t, dest, z)
}
