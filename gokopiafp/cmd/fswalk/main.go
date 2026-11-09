// fswalk lists a mounted File Provider domain without materializing
// anything (prompts/080 W3). The walk itself is package gokopiafp/fswalk:
// it sets the process-wide I/O policy IOPOL_TYPE_VFS_MATERIALIZE_DATALESS_FILES
// = OFF, never descends into a dataless directory and never reads file
// contents.
//
// Output, one line per item, tab-separated, sorted by path:
//
//	path  ino  kind(f|d|l|?)  dataless(0|1)  size  blocks(512B)  flags(hex)
//
// followed by "# total" lines with the census. -summary prints only those.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
)

func main() {
	summary := flag.Bool("summary", false, "print only the census")
	timeout := flag.Duration("timeout", 60*time.Second, "give up (exit 3) after this long")
	flag.Parse()

	if flag.NArg() != 1 {
		fmt.Fprintln(os.Stderr, "usage: fswalk [-summary] [-timeout d] <mount-root>")
		os.Exit(2)
	}

	if err := fswalk.DatalessOff(); err != nil {
		fmt.Fprintln(os.Stderr, "fswalk:", err)
		os.Exit(1)
	}

	go func() {
		time.Sleep(*timeout)
		fmt.Fprintln(os.Stderr, "fswalk: timeout")
		os.Exit(3)
	}()

	entries, c, errs := fswalk.Walk(flag.Arg(0))
	for _, err := range errs {
		fmt.Fprintln(os.Stderr, "fswalk:", err)
	}

	if !*summary {
		for _, e := range entries {
			fmt.Println(e.Line())
		}
	}

	fmt.Println(c)

	if c.Errors > 0 {
		os.Exit(1)
	}
}
