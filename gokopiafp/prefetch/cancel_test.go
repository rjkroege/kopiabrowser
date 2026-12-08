package prefetch

// prompts/190: a growth stops when its call's ctx is cancelled, whether the
// repository read honours ctx (a blob fetch over the network) or not (a
// read served from a cache), and nothing is cloned into destPath.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// blockingReader's reads block until their ctx ends (a network fetch that
// never completes).
type blockingReader struct {
	entered chan struct{}
	once    sync.Once
}

func (b *blockingReader) ReadFile(ctx context.Context, _ []byte, _ int64, _ []byte) (int, error) {
	b.once.Do(func() { close(b.entered) })
	<-ctx.Done()

	return 0, ctx.Err()
}

// slowReader serves fakeReader's bytes, each read taking delay, and ignores
// ctx (a cache hit, or a storage backend that doesn't look at it).
type slowReader struct {
	fakeReader
	delay   time.Duration
	entered chan struct{}
	once    sync.Once
	calls   atomic.Int64
}

func (s *slowReader) ReadFile(ctx context.Context, de []byte, offset int64, buf []byte) (int, error) {
	s.calls.Add(1)
	s.once.Do(func() { close(s.entered) })
	time.Sleep(s.delay)

	return s.fakeReader.ReadFile(ctx, de, offset, buf)
}

// ensureCancelled runs EnsureInto of [0,size) for "a", cancels it once
// entered is closed, and checks it returns context.Canceled within 1 s and
// leaves nothing at destPath.
func ensureCancelled(t *testing.T, r Reader, size int64, entered <-chan struct{}) {
	t.Helper()

	c, _ := openTestCache(t, 4<<20, 10)
	dest := filepath.Join(t.TempDir(), "clone")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)

	go func() {
		_, err := c.EnsureInto(ctx, r, nil, "a", "obj", size, 0, size, dest)
		done <- err
	}()

	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("the growth never read")
	}

	cancel()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("EnsureInto error = %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("EnsureInto still running 1 s after the cancel")
	}

	if _, err := os.Lstat(dest); !os.IsNotExist(err) {
		t.Errorf("destPath exists after a cancelled ensure (lstat err %v)", err)
	}

	if got := c.Held("a", "obj"); len(got) != 0 {
		t.Errorf("held regions after a cancelled ensure: %v", got)
	}
}

func TestEnsureIntoCancelledWhileReadBlocks(t *testing.T) {
	r := &blockingReader{entered: make(chan struct{})}
	ensureCancelled(t, r, 64<<20, r.entered)
}

func TestEnsureIntoCancelledBetweenChunks(t *testing.T) {
	const size = 64 << 20 // 16 chunks; one reader without a FileOpener

	r := &slowReader{fakeReader: fakeReader{size: size}, delay: 200 * time.Millisecond, entered: make(chan struct{})}
	ensureCancelled(t, r, size, r.entered)

	if n := r.calls.Load(); n >= 16 {
		t.Errorf("%d chunk reads, want the growth to stop before all 16", n)
	}
}
