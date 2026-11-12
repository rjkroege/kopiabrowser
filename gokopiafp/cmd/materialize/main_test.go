package main

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeFS marks files whose name ends in ".dl" as dataless until they are
// read, and records every read.
type fakeFS struct {
	mu       sync.Mutex
	read     map[string]int
	sticky   map[string]bool // stay dataless after a read
	failRead map[string]bool
}

func newFakeFS() *fakeFS {
	return &fakeFS{read: map[string]int{}, sticky: map[string]bool{}, failRead: map[string]bool{}}
}

func (f *fakeFS) isDataless(path string, _ fs.FileInfo) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !strings.HasSuffix(path, ".dl") {
		return false, nil
	}

	return f.read[path] == 0 || f.sticky[path], nil
}

func (f *fakeFS) readAll(path string, buf []byte) (int64, error) {
	f.mu.Lock()
	fail := f.failRead[path]
	f.mu.Unlock()
	if fail {
		return 0, errors.New("injected read error")
	}
	n, err := readAll(path, buf)
	f.mu.Lock()
	f.read[path]++
	f.mu.Unlock()

	return n, err
}

func writeTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

func TestReadsOnlyDatalessFilesWholly(t *testing.T) {
	root := writeTree(t, map[string]string{
		"a.dl":             "12345",
		"present.txt":      "already here",
		"sub/b.dl":         strings.Repeat("x", 3*readBufSize+7),
		"sub/deep/c.txt":   "z",
		"pkg.app/inner.dl": "pkg", // a package is walked as a directory
	})

	f := newFakeFS()
	m := &Materializer{Jobs: 4, IsDataless: f.isDataless, ReadAll: f.readAll}
	res := m.Run([]string{root})

	want := map[string]int{
		filepath.Join(root, "a.dl"):             1,
		filepath.Join(root, "sub/b.dl"):         1,
		filepath.Join(root, "pkg.app/inner.dl"): 1,
	}
	if len(f.read) != len(want) {
		t.Fatalf("read %v, want %v", f.read, want)
	}
	for p, n := range want {
		if f.read[p] != n {
			t.Errorf("%s read %d times, want %d", p, f.read[p], n)
		}
	}
	if got := res.ReadBytes.Load(); got != 5+3*readBufSize+7+3 {
		t.Errorf("ReadBytes %d", got)
	}
	if res.Present.Load() != 2 || res.Dataless.Load() != 3 || res.Read.Load() != 3 {
		t.Errorf("present %d dataless %d read %d", res.Present.Load(), res.Dataless.Load(), res.Read.Load())
	}
	if res.Failures.Load() != 0 || res.StillDataless.Load() != 0 || m.ExitCode(res) != 0 {
		t.Errorf("failures %d still %d exit %d", res.Failures.Load(), res.StillDataless.Load(), m.ExitCode(res))
	}
}

func TestDryRunReadsNothing(t *testing.T) {
	root := writeTree(t, map[string]string{"a.dl": "123", "b.txt": "4"})
	f := newFakeFS()
	m := &Materializer{Jobs: 2, DryRun: true, IsDataless: f.isDataless, ReadAll: f.readAll}
	res := m.Run([]string{root})
	if len(f.read) != 0 {
		t.Fatalf("dry run read %v", f.read)
	}
	if res.Dataless.Load() != 1 || res.DatalessBytes.Load() != 3 || res.Present.Load() != 1 {
		t.Errorf("dataless %d bytes %d present %d", res.Dataless.Load(), res.DatalessBytes.Load(), res.Present.Load())
	}
	if m.ExitCode(res) != 1 {
		t.Errorf("dry run with dataless files: exit %d, want 1", m.ExitCode(res))
	}

	// A second pass after materializing finds nothing: exit 0.
	m2 := &Materializer{Jobs: 2, IsDataless: f.isDataless, ReadAll: f.readAll}
	m2.Run([]string{root})
	m3 := &Materializer{Jobs: 2, DryRun: true, IsDataless: f.isDataless, ReadAll: f.readAll}
	if res3 := m3.Run([]string{root}); res3.Dataless.Load() != 0 || m3.ExitCode(res3) != 0 {
		t.Errorf("after materialize: dataless %d exit %d", res3.Dataless.Load(), m3.ExitCode(res3))
	}
}

func TestStillDatalessAndReadErrorsFail(t *testing.T) {
	root := writeTree(t, map[string]string{"sticky.dl": "1", "bad.dl": "2", "ok.dl": "3"})
	f := newFakeFS()
	f.sticky[filepath.Join(root, "sticky.dl")] = true
	f.failRead[filepath.Join(root, "bad.dl")] = true
	m := &Materializer{Jobs: 3, IsDataless: f.isDataless, ReadAll: f.readAll}
	res := m.Run([]string{root})
	if res.StillDataless.Load() != 1 || res.Failures.Load() != 1 || res.Read.Load() != 2 {
		t.Errorf("still %d failures %d read %d", res.StillDataless.Load(), res.Failures.Load(), res.Read.Load())
	}
	if m.ExitCode(res) != 1 {
		t.Errorf("exit %d, want 1", m.ExitCode(res))
	}
}

func TestSymlinksNotFollowed(t *testing.T) {
	root := writeTree(t, map[string]string{"real/x.dl": "abc"})
	outside := writeTree(t, map[string]string{"y.dl": "def"})
	if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "real/x.dl"), filepath.Join(root, "filelink.dl")); err != nil {
		t.Fatal(err)
	}
	f := newFakeFS()
	m := &Materializer{Jobs: 2, IsDataless: f.isDataless, ReadAll: f.readAll}
	res := m.Run([]string{root})
	if len(f.read) != 1 || f.read[filepath.Join(root, "real/x.dl")] != 1 {
		t.Errorf("read %v, want only real/x.dl", f.read)
	}
	if res.Failures.Load() != 0 {
		t.Errorf("failures %d", res.Failures.Load())
	}
}

func TestFileRootAndMissingRoot(t *testing.T) {
	root := writeTree(t, map[string]string{"one.dl": "1"})
	f := newFakeFS()
	m := &Materializer{Jobs: 1, IsDataless: f.isDataless, ReadAll: f.readAll}
	res := m.Run([]string{filepath.Join(root, "one.dl"), filepath.Join(root, "missing")})
	if res.Read.Load() != 1 || res.Failures.Load() != 1 || m.ExitCode(res) != 1 {
		t.Errorf("read %d failures %d exit %d", res.Read.Load(), res.Failures.Load(), m.ExitCode(res))
	}
}

// The real check: an ordinary local file is not dataless, by its own lstat
// and by the post-read path (nil FileInfo).
func TestStatDatalessOnLocalFile(t *testing.T) {
	root := writeTree(t, map[string]string{"f": "data"})
	p := filepath.Join(root, "f")
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, info := range []fs.FileInfo{fi, nil} {
		dl, err := statDataless(p, info)
		if err != nil || dl {
			t.Errorf("statDataless = %v, %v; want false, nil", dl, err)
		}
	}
	n, err := readAll(p, make([]byte, 2))
	if err != nil || n != 4 {
		t.Errorf("readAll = %d, %v", n, err)
	}
}
