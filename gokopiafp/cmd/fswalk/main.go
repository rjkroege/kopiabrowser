// fswalk lists a mounted File Provider domain without materializing
// anything (prompts/080 W3). It sets the process-wide I/O policy
// IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES = OFF, so a readdir or read of a
// dataless item fails with EDEADLK instead of asking fileproviderd to
// enumerate or download it. Process scope, not thread scope: goroutines
// move between OS threads, so a per-thread policy wouldn't stick.
//
// It doesn't descend into a dataless directory at all (its children aren't
// known locally), and never reads file contents. stat/lstat of a dataless
// item doesn't fetch anything (verified on macOS 27.2, 2026-11-09).
//
// Output, one line per item, tab-separated, sorted by path:
//
//	path  ino  kind(f|d|l|?)  dataless(0|1)  size  blocks(512B)  flags(hex)
//
// followed by "# total" lines with the census. -summary prints only those.
package main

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
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

const sfDataless = 0x40000000

type entry struct {
	rel    string
	ino    uint64
	kind   byte
	dl     bool
	size   int64
	blocks int64
	flags  uint32
}

type census struct {
	files, filesDL, dirs, dirsDL, links, other, errs int
	bytesOnDisk                                      int64
}

func main() {
	summary := flag.Bool("summary", false, "print only the census")
	timeout := flag.Duration("timeout", 60*time.Second, "give up (exit 3) after this long")
	flag.Parse()
	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: fswalk [-summary] [-timeout d] <mount-root>")
		os.Exit(2)
	}
	if rc, err := C.dataless_off(); rc != 0 {
		fmt.Fprintln(os.Stderr, "fswalk: setiopolicy_np:", err)
		os.Exit(1)
	}
	go func() {
		time.Sleep(*timeout)
		fmt.Fprintln(os.Stderr, "fswalk: timeout")
		os.Exit(3)
	}()

	root := flag.Arg(0)
	var out []entry
	var c census
	var walk func(rel string)
	walk = func(rel string) {
		p := filepath.Join(root, rel)
		var st syscall.Stat_t
		if err := syscall.Lstat(p, &st); err != nil {
			fmt.Fprintf(os.Stderr, "fswalk: lstat %s: %v\n", rel, err)
			c.errs++
			return
		}
		e := entry{rel: rel, ino: st.Ino, dl: st.Flags&sfDataless != 0, size: st.Size, blocks: st.Blocks, flags: st.Flags}
		c.bytesOnDisk += st.Blocks * 512
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFREG:
			e.kind = 'f'
			c.files++
			if e.dl {
				c.filesDL++
			}
		case syscall.S_IFDIR:
			e.kind = 'd'
			c.dirs++
			if e.dl {
				c.dirsDL++
			}
		case syscall.S_IFLNK:
			e.kind = 'l'
			c.links++
		default:
			e.kind = '?'
			c.other++
		}
		out = append(out, e)
		if e.kind != 'd' || e.dl {
			return
		}
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fswalk: open %s: %v\n", rel, err)
			c.errs++
			return
		}
		names, err := f.Readdirnames(-1)
		f.Close()
		if err != nil {
			if errors.Is(err, syscall.EDEADLK) {
				err = fmt.Errorf("%w (dataless, not flagged by stat?)", err)
			}
			fmt.Fprintf(os.Stderr, "fswalk: readdir %s: %v\n", rel, err)
			c.errs++
		}
		for _, n := range names {
			walk(filepath.Join(rel, n))
		}
	}
	walk(".")

	if !*summary {
		sort.Slice(out, func(i, j int) bool { return out[i].rel < out[j].rel })
		for _, e := range out {
			b := 0
			if e.dl {
				b = 1
			}
			fmt.Printf("%s\t%d\t%c\t%d\t%d\t%d\t%#x\n", e.rel, e.ino, e.kind, b, e.size, e.blocks, e.flags)
		}
	}
	fmt.Printf("# total files=%d files_dataless=%d dirs=%d dirs_dataless=%d symlinks=%d other=%d bytes_on_disk=%d errors=%d\n",
		c.files, c.filesDL, c.dirs, c.dirsDL, c.links, c.other, c.bytesOnDisk, c.errs)
	if c.errs > 0 {
		os.Exit(1)
	}
}
