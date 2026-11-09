// Package fswalk lists a mounted File Provider domain without materializing
// anything (prompts/080 W3).
//
// DatalessOff sets the process-wide I/O policy
// IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES = OFF, so a readdir or read of a
// dataless item fails with EDEADLK instead of asking fileproviderd to
// enumerate or download it. Process scope, not thread scope: goroutines move
// between OS threads, so a per-thread policy wouldn't stick. Walk refuses to
// run until it has been set.
//
// Walk doesn't descend into a dataless directory (its children aren't known
// locally) and never reads file contents. lstat of a dataless item doesn't
// fetch anything (verified on macOS 27.2, 2026-11-09).
package fswalk

/*
#include <sys/resource.h>
static int dataless_off(void) {
	return setiopolicy_np(IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES,
		IOPOL_SCOPE_PROCESS, IOPOL_MATERIALIZE_DATALESS_FILES_OFF);
}
*/
import "C"

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
)

// SFDataless is st_flags' SF_DATALESS.
const SFDataless = 0x40000000

var policyOff atomic.Bool

// DatalessOff turns dataless materialization off for the whole process.
func DatalessOff() error {
	if rc, err := C.dataless_off(); rc != 0 {
		return fmt.Errorf("setiopolicy_np: %w", err)
	}

	policyOff.Store(true)

	return nil
}

// Entry is one item. Rel is relative to the walk root ("." for the root).
type Entry struct {
	Rel      string
	Ino      uint64
	Kind     byte // 'f', 'd', 'l', '?'
	Dataless bool
	Size     int64
	Blocks   int64 // 512-byte blocks
	Flags    uint32
	// Mode is st_mode's permission bits; 0 when unknown (an entry parsed
	// from a capture's fs.txt, which doesn't record it).
	Mode uint32
}

// Census counts what a walk saw.
type Census struct {
	Files, FilesDataless, Dirs, DirsDataless, Symlinks, Other, Errors int
	BytesOnDisk                                                       int64
}

// Dataless is every dataless item (files and directories).
func (c Census) Dataless() int { return c.FilesDataless + c.DirsDataless }

// Materialized is the number of regular files that aren't dataless.
func (c Census) Materialized() int { return c.Files - c.FilesDataless }

// String is fswalk's "# total" census line.
func (c Census) String() string {
	return fmt.Sprintf("# total files=%d files_dataless=%d dirs=%d dirs_dataless=%d symlinks=%d other=%d bytes_on_disk=%d errors=%d",
		c.Files, c.FilesDataless, c.Dirs, c.DirsDataless, c.Symlinks, c.Other, c.BytesOnDisk, c.Errors)
}

func (c *Census) add(e Entry) {
	c.BytesOnDisk += e.Blocks * 512

	switch e.Kind {
	case 'f':
		c.Files++
		if e.Dataless {
			c.FilesDataless++
		}
	case 'd':
		c.Dirs++
		if e.Dataless {
			c.DirsDataless++
		}
	case 'l':
		c.Symlinks++
	default:
		c.Other++
	}
}

// CensusOf counts entries.
func CensusOf(entries []Entry) Census {
	var c Census
	for _, e := range entries {
		c.add(e)
	}

	return c
}

// Walk lists root. Errors on individual items are collected, counted in the
// census, and the walk goes on. Entries are sorted by path.
func Walk(root string) ([]Entry, Census, []error) {
	var (
		out  []Entry
		c    Census
		errs []error
	)

	if !policyOff.Load() {
		return nil, c, []error{errors.New("fswalk: DatalessOff not called; refusing to walk a File Provider mount")}
	}

	fail := func(err error) {
		errs = append(errs, err)
		c.Errors++
	}

	var walk func(rel string)
	walk = func(rel string) {
		p := filepath.Join(root, rel)

		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			fail(fmt.Errorf("lstat %s: %w", rel, err))
			return
		}

		e := Entry{Rel: rel, Ino: st.Ino, Dataless: st.Flags&SFDataless != 0, Size: st.Size, Blocks: st.Blocks,
			Flags: st.Flags, Mode: uint32(st.Mode) & 0o7777}

		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFREG:
			e.Kind = 'f'
		case syscall.S_IFDIR:
			e.Kind = 'd'
		case syscall.S_IFLNK:
			e.Kind = 'l'
		default:
			e.Kind = '?'
		}

		c.add(e)
		out = append(out, e)

		if e.Kind != 'd' || e.Dataless {
			return
		}

		f, err := os.Open(p)
		if err != nil {
			fail(fmt.Errorf("open %s: %w", rel, err))
			return
		}

		names, err := f.Readdirnames(-1)
		f.Close() //nolint:errcheck

		if err != nil {
			if errors.Is(err, syscall.EDEADLK) {
				err = fmt.Errorf("%w (dataless, not flagged by stat?)", err)
			}

			fail(fmt.Errorf("readdir %s: %w", rel, err))
		}

		for _, n := range names {
			walk(filepath.Join(rel, n))
		}
	}
	walk(".")

	sort.Slice(out, func(i, j int) bool { return out[i].Rel < out[j].Rel })

	return out, c, errs
}

// Line is an entry in fswalk's output format:
// path ino kind dataless size blocks flags, tab-separated.
func (e Entry) Line() string {
	b := 0
	if e.Dataless {
		b = 1
	}

	return fmt.Sprintf("%s\t%d\t%c\t%d\t%d\t%d\t%#x", e.Rel, e.Ino, e.Kind, b, e.Size, e.Blocks, e.Flags)
}

// Parse reads fswalk output (a capture's fs.txt) back into entries and the
// census they add up to. "#" lines are skipped.
func Parse(text string) ([]Entry, Census, error) {
	var (
		out []Entry
		c   Census
	)

	for n, line := range strings.Split(text, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		f := strings.Split(line, "\t")
		if len(f) != 7 || len(f[2]) != 1 {
			return nil, c, fmt.Errorf("line %d: want 7 tab-separated fields: %q", n+1, line)
		}

		var e Entry

		var err error

		e.Rel, e.Kind, e.Dataless = f[0], f[2][0], f[3] == "1"

		if e.Ino, err = strconv.ParseUint(f[1], 10, 64); err != nil {
			return nil, c, fmt.Errorf("line %d: %w", n+1, err)
		}

		if e.Size, err = strconv.ParseInt(f[4], 10, 64); err != nil {
			return nil, c, fmt.Errorf("line %d: %w", n+1, err)
		}

		if e.Blocks, err = strconv.ParseInt(f[5], 10, 64); err != nil {
			return nil, c, fmt.Errorf("line %d: %w", n+1, err)
		}

		flags, err := strconv.ParseUint(f[6], 0, 32)
		if err != nil {
			return nil, c, fmt.Errorf("line %d: %w", n+1, err)
		}

		e.Flags = uint32(flags)
		c.add(e)
		out = append(out, e)
	}

	return out, c, nil
}
