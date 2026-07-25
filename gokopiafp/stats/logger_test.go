package stats

// Tests for the timestamped diagnostic Logger: line formatting (tag + clock +
// message), the atomic sink swap the FFI layer relies on to redirect output to
// the durable app-group log, and race-freedom of that swap under -race.

import (
	"bytes"
	"regexp"
	"sync"
	"testing"
)

// A logged line is "[<tag> HH:MM:SS.mmm] <formatted message>\n".
func TestLogfFormat(t *testing.T) {
	var buf bytes.Buffer
	l := NewLogger("ffi", &buf)

	l.Logf("connected to %s in %dms", "repo", 12)

	want := regexp.MustCompile(`^\[ffi \d{2}:\d{2}:\d{2}\.\d{3}\] connected to repo in 12ms\n$`)
	if got := buf.String(); !want.MatchString(got) {
		t.Errorf("Logf wrote %q, want match %v", got, want)
	}
}

// SetSink atomically redirects subsequent output; Sink reports the current one.
// Lines written before the swap stay in the old sink.
func TestSetSinkRedirects(t *testing.T) {
	var first, second bytes.Buffer
	l := NewLogger("op", &first)

	l.Logf("before")
	l.SetSink(&second)
	l.Logf("after")

	if l.Sink() != &second {
		t.Errorf("Sink() did not report the swapped-in writer")
	}
	if !bytes.Contains(first.Bytes(), []byte("before")) || bytes.Contains(first.Bytes(), []byte("after")) {
		t.Errorf("first sink = %q, want only \"before\"", first.String())
	}
	if !bytes.Contains(second.Bytes(), []byte("after")) || bytes.Contains(second.Bytes(), []byte("before")) {
		t.Errorf("second sink = %q, want only \"after\"", second.String())
	}
}

// The sink pointer swap is atomic: concurrent Logf and SetSink must be race-free
// under -race. (Logf serializes on the sink pointer, not on the writer, so the
// writers here are mutex-guarded to keep the test itself honest.)
func TestSetSinkConcurrent(t *testing.T) {
	l := NewLogger("op", &lockedWriter{})

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			l.Logf("tick %d", i)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 200; i++ {
			l.SetSink(&lockedWriter{})
		}
	}()
	wg.Wait()
}

type lockedWriter struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (w *lockedWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.Write(p)
}
