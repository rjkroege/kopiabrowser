package prefetch

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// openerReader is fakeReader plus FileOpener (prompts/128): its object holds
// objSize bytes of fakeReader's pattern. It counts opens, ReadFile calls and
// the most reads in flight at once.
type openerReader struct {
	fakeReader
	objSize  int64
	openErr  error
	delay    time.Duration
	opens    atomic.Int64
	inflight atomic.Int64
	maxIn    atomic.Int64
}

func (o *openerReader) OpenFile(context.Context, []byte) (io.ReadSeekCloser, error) {
	if o.openErr != nil {
		return nil, o.openErr
	}
	o.opens.Add(1)

	return &patternReader{o: o}, nil
}

type patternReader struct {
	o   *openerReader
	pos int64
}

func (p *patternReader) Seek(off int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, errors.New("only SeekStart")
	}
	p.pos = off

	return off, nil
}

func (p *patternReader) Read(buf []byte) (int, error) {
	n := p.o.inflight.Add(1)
	defer p.o.inflight.Add(-1)
	for {
		m := p.o.maxIn.Load()
		if n <= m || p.o.maxIn.CompareAndSwap(m, n) {
			break
		}
	}
	time.Sleep(p.o.delay)

	if p.pos >= p.o.objSize {
		return 0, io.EOF
	}
	k := min(int64(len(buf)), p.o.objSize-p.pos)
	for i := range k {
		buf[i] = byte((p.pos + i) % 251)
	}
	p.pos += k

	return int(k), nil
}

func (p *patternReader) Close() error { return nil }

func openParallelCache(t *testing.T, readers int) *Cache {
	t.Helper()
	c, err := OpenOptions(t.TempDir(), Options{Window: 64 << 20, MaxFiles: 4, GrowReaders: readers}, nil)
	if err != nil {
		t.Fatalf("OpenOptions: %v", err)
	}
	t.Cleanup(func() { c.Close() })

	return c
}

// A whole-file growth with a FileOpener opens the object once per reader,
// never calls ReadFile, overlaps reads, and writes the right bytes.
func TestGrowWithOpenerReadsInParallel(t *testing.T) {
	const size = 10*growChunk + 12345
	r := &openerReader{objSize: size, delay: 5 * time.Millisecond}
	r.size = size
	c := openParallelCache(t, 4)

	path, cov, err := c.Ensure(context.Background(), r, nil, "i1", "obj1", size, 0, size)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if cov.Start != 0 || cov.End != size {
		t.Fatalf("covered %+v, want [0,%d)", cov, size)
	}
	verifyBytes(t, path, 0, size)

	if got := r.opens.Load(); got != 4 {
		t.Errorf("opens = %d, want 4 (one per reader)", got)
	}
	if got := atomic.LoadInt64(&r.reads); got != 0 {
		t.Errorf("ReadFile calls = %d, want 0 with a FileOpener", got)
	}
	if got := r.maxIn.Load(); got < 2 || got > 4 {
		t.Errorf("max reads in flight = %d, want 2..4", got)
	}
}

// A small growth uses only as many readers as it has chunks.
func TestGrowWithOpenerOneChunkOneOpen(t *testing.T) {
	const size = 1000
	r := &openerReader{objSize: size}
	r.size = size
	c := openParallelCache(t, 4)

	path, _, err := c.Ensure(context.Background(), r, nil, "i1", "obj1", size, 0, size)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	verifyBytes(t, path, 0, size)
	if got := r.opens.Load(); got != 1 {
		t.Errorf("opens = %d, want 1", got)
	}
}

// An object shorter than the DirEntry's size is an error, not zeros.
func TestGrowWithOpenerShortObject(t *testing.T) {
	const size = 3*growChunk + 10
	r := &openerReader{objSize: 2*growChunk + 5}
	c := openParallelCache(t, 4)

	_, _, err := c.Ensure(context.Background(), r, nil, "i1", "obj1", size, 0, size)
	if err == nil || !strings.Contains(err.Error(), "short repository read") {
		t.Fatalf("Ensure err = %v, want short repository read", err)
	}
	if c.ResidentBytes() != 0 {
		t.Errorf("resident bytes %d after a failed growth, want 0", c.ResidentBytes())
	}
}

func TestGrowWithOpenerOpenError(t *testing.T) {
	r := &openerReader{objSize: growChunk, openErr: errors.New("boom")}
	c := openParallelCache(t, 2)

	_, _, err := c.Ensure(context.Background(), r, nil, "i1", "obj1", growChunk, 0, growChunk)
	if err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("Ensure err = %v, want boom", err)
	}
}
