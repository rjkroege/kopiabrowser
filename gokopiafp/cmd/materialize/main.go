// materialize downloads every dataless file under one or more directories of
// a FileProvider mount, so a consumer that cannot trigger materialization
// (a Linux container reading the tree over virtiofs) finds the content
// present (prompts/089).
//
// It walks each tree with readdir (which makes fileproviderd enumerate each
// directory) and lstats every regular file. A file without SF_DATALESS is
// already present and is skipped: never opened, never read. A dataless file
// is read to EOF by a bounded worker pool and the bytes are discarded; the
// read makes fileproviderd fetch the whole file. Afterwards the file is
// lstat'ed again and must no longer be dataless.
//
// Symlinks are not followed. A package is an ordinary directory here.
//
// Usage:
//
//	materialize [-j N] [-n] [-v] <path>...
//
//	-j N  concurrent reads (default 32). Each in-flight read of a dataless
//	      file blocks an OS thread in the kernel until fileproviderd delivers
//	      it, and fileproviderd fetches 8 at a time, so a few times 8 keeps it
//	      busy without piling up threads.
//	-n    report only: count dataless files and bytes, read nothing. Use it
//	      (or a second run) as the check before starting the container.
//	-v    print each file read, and each failure as it happens.
//
// Exit status: 0 nothing left dataless; 1 a walk or read failed, or a file
// was still dataless after its read (or, with -n, any file is dataless);
// 2 usage.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// readBufSize is each worker's read buffer.
const readBufSize = 1 << 20

// Result is the outcome of one run. Counters are updated atomically by the
// workers.
type Result struct {
	Dirs          atomic.Int64 // directories listed
	Present       atomic.Int64 // regular files already materialized: skipped
	Dataless      atomic.Int64 // regular files found dataless
	DatalessBytes atomic.Int64 // their logical size
	Read          atomic.Int64 // dataless files read to EOF
	ReadBytes     atomic.Int64 // bytes read
	StillDataless atomic.Int64 // dataless after a full read
	Failures      atomic.Int64 // walk or read errors
}

// Materializer walks trees and reads their dataless files. The function
// fields are injectable for tests.
type Materializer struct {
	Jobs   int
	DryRun bool
	// Log receives -v lines and failures; nil discards them.
	Log io.Writer

	// IsDataless reports whether a regular file's content is absent.
	IsDataless func(path string, fi fs.FileInfo) (bool, error)
	// ReadAll reads path to EOF and returns the byte count.
	ReadAll func(path string, buf []byte) (int64, error)

	verbose bool
	logMu   sync.Mutex
}

// statDataless is the real IsDataless: the SF_DATALESS bit in st_flags. fi
// comes from lstat (DirEntry.Info), so no extra syscall is made. A nil fi
// (the post-read check) lstats path.
func statDataless(path string, fi fs.FileInfo) (bool, error) {
	if fi == nil {
		var err error
		if fi, err = os.Lstat(path); err != nil {
			return false, err
		}
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false, fmt.Errorf("%s: no stat_t", path)
	}

	return st.Flags&unix.SF_DATALESS != 0, nil
}

// readAll opens path and reads it to EOF into buf, discarding the bytes.
func readAll(path string, buf []byte) (int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, err
	}
	defer f.Close() //nolint:errcheck

	var n int64
	for {
		m, err := f.Read(buf)
		n += int64(m)
		if errors.Is(err, io.EOF) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}

func (m *Materializer) logf(format string, args ...any) {
	if m.Log == nil {
		return
	}
	m.logMu.Lock()
	defer m.logMu.Unlock()
	fmt.Fprintf(m.Log, format+"\n", args...)
}

func (m *Materializer) fail(res *Result, path string, err error) {
	res.Failures.Add(1)
	m.logf("error: %s: %v", path, err)
}

// Run walks each root and materializes its dataless files. It returns when
// every read has finished.
func (m *Materializer) Run(roots []string) *Result {
	if m.IsDataless == nil {
		m.IsDataless = statDataless
	}
	if m.ReadAll == nil {
		m.ReadAll = readAll
	}
	jobs := m.Jobs
	if jobs < 1 {
		jobs = 1
	}

	res := &Result{}
	work := make(chan string, jobs*4)
	var wg sync.WaitGroup
	if !m.DryRun {
		for range jobs {
			wg.Go(func() {
				buf := make([]byte, readBufSize)
				for p := range work {
					m.materialize(res, p, buf)
				}
			})
		}
	}

	for _, root := range roots {
		fi, err := os.Lstat(root)
		if err != nil {
			m.fail(res, root, err)
			continue
		}
		m.visit(res, root, fi, work)
	}
	close(work)
	wg.Wait()

	return res
}

// visit handles one path: recurse into a directory, check a regular file,
// skip anything else (symlinks included).
func (m *Materializer) visit(res *Result, path string, fi fs.FileInfo, work chan<- string) {
	switch {
	case fi.IsDir():
		m.walkDir(res, path, work)
	case fi.Mode().IsRegular():
		dl, err := m.IsDataless(path, fi)
		if err != nil {
			m.fail(res, path, err)
			return
		}
		if !dl {
			res.Present.Add(1)
			return
		}
		res.Dataless.Add(1)
		res.DatalessBytes.Add(fi.Size())
		if !m.DryRun {
			work <- path
		} else if m.verbose {
			m.logf("dataless %s (%d bytes)", path, fi.Size())
		}
	}
}

func (m *Materializer) walkDir(res *Result, dir string, work chan<- string) {
	entries, err := os.ReadDir(dir)
	res.Dirs.Add(1)
	if err != nil {
		// ReadDir returns what it read before the error; keep going with it.
		m.fail(res, dir, err)
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		fi, err := e.Info() // lstat
		if err != nil {
			m.fail(res, p, err)
			continue
		}
		m.visit(res, p, fi, work)
	}
}

func (m *Materializer) materialize(res *Result, path string, buf []byte) {
	n, err := m.ReadAll(path, buf)
	res.ReadBytes.Add(n)
	if err != nil {
		m.fail(res, path, err)
		return
	}
	res.Read.Add(1)
	dl, err := m.IsDataless(path, nil)
	if err != nil {
		m.fail(res, path, err)
		return
	}
	if dl {
		res.StillDataless.Add(1)
		m.logf("error: %s: still dataless after reading %d bytes", path, n)
		return
	}
	if m.verbose {
		m.logf("read %s (%d bytes)", path, n)
	}
}

// ExitCode is the process status for res (see the package comment).
func (m *Materializer) ExitCode(res *Result) int {
	if res.Failures.Load() > 0 || res.StillDataless.Load() > 0 {
		return 1
	}
	if m.DryRun && res.Dataless.Load() > 0 {
		return 1
	}

	return 0
}

func main() {
	jobs := flag.Int("j", 32, "concurrent reads")
	dry := flag.Bool("n", false, "report dataless files only; read nothing")
	verbose := flag.Bool("v", false, "print each file read")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: materialize [-j N] [-n] [-v] <path>...\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 || *jobs < 1 {
		flag.Usage()
		os.Exit(2)
	}

	m := &Materializer{Jobs: *jobs, DryRun: *dry, Log: os.Stderr, verbose: *verbose}
	start := time.Now()
	res := m.Run(flag.Args())
	elapsed := time.Since(start)

	fmt.Printf("dirs %d, files present %d, dataless %d (%d bytes)\n",
		res.Dirs.Load(), res.Present.Load(), res.Dataless.Load(), res.DatalessBytes.Load())
	if !*dry {
		rate := float64(res.Read.Load()) / elapsed.Seconds()
		fmt.Printf("read %d files, %d bytes in %s (%.1f files/s); still dataless %d\n",
			res.Read.Load(), res.ReadBytes.Load(), elapsed.Round(time.Millisecond), rate, res.StillDataless.Load())
	}
	fmt.Printf("failures %d\n", res.Failures.Load())
	os.Exit(m.ExitCode(res))
}
