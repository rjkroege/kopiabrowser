package main

/*
#include <stdlib.h>
#include <xattr_flags.h>
static int syncs(const char *name) {
	return xattr_preserve_for_intent(name, XATTR_OPERATION_INTENT_SYNC) != 0 &&
		(xattr_flags_from_name(name) & XATTR_FLAG_NO_EXPORT) == 0;
}
*/
import "C"

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
)

// userTagsXattr carries Finder tags on disk (Item.swift userTagsXattr).
const userTagsXattr = "com.apple.metadata:_kMDItemUserTags"

// carriedElsewhere are xattrs fileproviderd carries as item properties,
// never in extendedAttributes (Item.swift xattrsCarriedElsewhere).
var carriedElsewhere = map[string]bool{
	"com.apple.FinderInfo": true, userTagsXattr: true, "com.apple.lastuseddate#PS": true, "com.apple.ResourceFork": true,
}

// additionalSyncable is Item.swift's additionalSyncableXattrs: the names
// app/Provider/Info.plist lists under
// NSExtensionFileProviderAdditionalSyncableExtendedAttributes (prompts/169).
// TestAdditionalSyncableMatchesInfoPlist keeps the three lists equal.
var additionalSyncable = map[string]bool{
	"com.apple.metadata:kMDItemWhereFroms":    true,
	"com.apple.metadata:kMDItemFinderComment": true,
}

// fileProviderSyncs is Item.swift's fileProviderSyncs: the names the
// Info.plist lists, else the system's sync rule minus NO_EXPORT names
// (fileproviderd never sends those, 164 decision 22), minus the xattrs
// carried some other way.
func fileProviderSyncs(name string) bool {
	if carriedElsewhere[name] {
		return false
	}

	if additionalSyncable[name] {
		return true
	}

	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))

	return C.syncs(cs) != 0
}

// DiskEntry is one item on disk with what fpaudit compares. Rel is relative
// to the mount (the domain root).
type DiskEntry struct {
	Rel      string
	Kind     byte // f, d, l
	Size     int64
	Mode     uint32
	Mtime    time.Time
	Btime    time.Time
	Gid      uint32
	Dataless bool
	Xattrs   map[string][]byte
	Link     string
}

// readDisk adds lstat, xattrs and the link target to the walk's entries
// under prefix (relative to mount; "." for everything). The walk set the
// dataless-materialization policy off for the process, so none of this
// downloads or enumerates anything.
func readDisk(mount, prefix string, walk []fswalk.Entry) ([]DiskEntry, []error) {
	var (
		out  []DiskEntry
		errs []error
	)

	for _, e := range walk {
		if prefix != "." && e.Rel != prefix && !strings.HasPrefix(e.Rel, prefix+"/") {
			continue
		}

		full := filepath.Join(mount, e.Rel)

		var st unix.Stat_t
		if err := unix.Lstat(full, &st); err != nil {
			errs = append(errs, err)
			continue
		}

		d := DiskEntry{
			Rel:      e.Rel,
			Kind:     e.Kind,
			Size:     st.Size,
			Mode:     uint32(st.Mode) & 0o7777,
			Mtime:    time.Unix(st.Mtim.Unix()),
			Btime:    time.Unix(st.Btim.Unix()),
			Gid:      st.Gid,
			Dataless: st.Flags&fswalk.SFDataless != 0,
		}

		var err error
		if d.Xattrs, err = listXattrs(full); err != nil {
			errs = append(errs, err)
		}

		if e.Kind == 'l' {
			if d.Link, err = os.Readlink(full); err != nil {
				errs = append(errs, err)
			}
		}

		out = append(out, d)
	}

	return out, errs
}

func listXattrs(p string) (map[string][]byte, error) {
	buf := make([]byte, 4096)

	n, err := unix.Llistxattr(p, buf)
	if errors.Is(err, syscall.ERANGE) {
		buf = make([]byte, 1<<20)
		n, err = unix.Llistxattr(p, buf)
	}

	if err != nil {
		return nil, err
	}

	out := map[string][]byte{}

	for _, name := range strings.Split(strings.TrimRight(string(buf[:n]), "\x00"), "\x00") {
		if name == "" {
			continue
		}

		v := make([]byte, 64<<10)

		m, err := unix.Lgetxattr(p, name, v)
		if err != nil {
			return nil, err
		}

		out[name] = v[:m]
	}

	return out, nil
}

// xattrNames is the xattrs field's value: the names that sync (or that the
// table names), sorted, joined with ","; "none" for none.
func xattrNames(x map[string][]byte, keep func(string) bool) string {
	var names []string

	for n := range x {
		if keep(n) {
			names = append(names, n)
		}
	}

	if len(names) == 0 {
		return "none"
	}

	sort.Strings(names)

	return strings.Join(names, ",")
}
