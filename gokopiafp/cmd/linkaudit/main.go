// linkaudit lists the regular files under a local directory that have more
// than one hard link (prompts/116).
//
// fileproviderd sends no createItem for a new hard link to a file it
// already tracks, so every name but one of a hard-linked file is missing
// from the store, and from the next snapshot. A file in the mount with a
// link count above 1 is therefore at risk. `git clone` from a local path
// is the usual cause: it hard-links .git/objects.
//
// The walk never materializes anything. It uses lstat only, reads no file
// content, and does not list a dataless directory (SF_DATALESS): listing one
// would make fileproviderd enumerate it. A dataless directory holds no local
// files, so it cannot hold a new hard link. Still, point it at a subtree, not
// at the whole mount.
//
// It needs no store and no repository, and is safe to run against a live
// domain.
//
// Usage:
//
//	linkaudit [-json] <dir>
//
// Exit status: 0 when no file has more than one link, 1 when some do,
// 2 on a usage or walk error.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"golang.org/x/sys/unix"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// linked is one inode with more than one link. Names are the names found
// under the walked root, sorted. Fewer names than Nlink means the other
// links are outside the root.
type linked struct {
	Inode    uint64   `json:"inode"`
	Nlink    uint16   `json:"nlink"`
	Dataless bool     `json:"dataless"`
	Names    []string `json:"names"`
}

// report is the result of one walk.
type report struct {
	Root            string   `json:"root"`
	Files           int      `json:"files"`
	SkippedDataless []string `json:"skippedDataless,omitempty"`
	Linked          []linked `json:"linked"`
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("linkaudit", flag.ContinueOnError)
	flags.SetOutput(stderr)
	asJSON := flags.Bool("json", false, "print the report as JSON")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: linkaudit [-json] <dir>")
		return 2
	}

	rep, err := audit(flags.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "linkaudit: %v\n", err)
		return 2
	}

	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(rep); err != nil {
			fmt.Fprintf(stderr, "linkaudit: %v\n", err)
			return 2
		}
	} else {
		printText(stdout, rep)
	}

	if len(rep.Linked) > 0 {
		return 1
	}
	return 0
}

func printText(w io.Writer, rep report) {
	for _, l := range rep.Linked {
		state := ""
		if l.Dataless {
			state = " dataless"
		}
		fmt.Fprintf(w, "inode %d nlink %d%s\n", l.Inode, l.Nlink, state)
		for _, n := range l.Names {
			fmt.Fprintf(w, "  %s\n", n)
		}
		if outside := int(l.Nlink) - len(l.Names); outside > 0 {
			fmt.Fprintf(w, "  (+%d outside %s)\n", outside, rep.Root)
		}
	}
	fmt.Fprintf(w, "%d files, %d with more than one link, %d dataless directories not listed\n",
		rep.Files, len(rep.Linked), len(rep.SkippedDataless))
}

// audit walks root with lstat only. Names in the report are relative to
// root.
func audit(root string) (report, error) {
	rep := report{Root: root, Linked: []linked{}}
	type fileID struct {
		dev int32
		ino uint64
	}
	byInode := map[fileID]*linked{}

	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		var st unix.Stat_t
		if err := unix.Lstat(path, &st); err != nil {
			return fmt.Errorf("lstat %s: %w", path, err)
		}

		rel, _ := filepath.Rel(root, path)

		if d.IsDir() {
			// WalkDir calls this before it reads the directory, so
			// SkipDir here means it is never listed.
			if st.Flags&unix.SF_DATALESS != 0 {
				rep.SkippedDataless = append(rep.SkippedDataless, rel)
				return filepath.SkipDir
			}
			return nil
		}

		if !d.Type().IsRegular() {
			return nil
		}

		rep.Files++
		if st.Nlink < 2 {
			return nil
		}

		id := fileID{st.Dev, st.Ino}
		l := byInode[id]
		if l == nil {
			l = &linked{Inode: st.Ino, Nlink: st.Nlink, Dataless: st.Flags&unix.SF_DATALESS != 0}
			byInode[id] = l
		}
		l.Names = append(l.Names, rel)
		return nil
	})
	if err != nil {
		return rep, err
	}

	for _, l := range byInode {
		sort.Strings(l.Names)
		rep.Linked = append(rep.Linked, *l)
	}
	sort.Slice(rep.Linked, func(i, j int) bool { return rep.Linked[i].Names[0] < rep.Linked[j].Names[0] })
	return rep, nil
}
