package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/rjkroege/kopiabrowser/gokopiafp/fpdb"
	"github.com/rjkroege/kopiabrowser/gokopiafp/fswalk"
	"github.com/rjkroege/kopiabrowser/gokopiafp/session"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// maxExamples is how many example paths each check lists.
const maxExamples = 10

// Check is one line of the four-way report: how many items fail it, and up
// to maxExamples of them.
type Check struct {
	Name     string   `json:"name"`
	Desc     string   `json:"desc"`
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
	// Skipped says why the check didn't run (no walk, no store), or "".
	Skipped string `json:"skipped,omitempty"`
	// Info marks a check that is reported but doesn't make the domain
	// inconsistent (exit status 4).
	Info bool `json:"info,omitempty"`
}

func (c *Check) add(example string) {
	c.Count++
	if len(c.Examples) < maxExamples {
		c.Examples = append(c.Examples, example)
	}
}

// Inputs are the four states for one domain: the store's records, the
// fileproviderd tables, and the walk of the mount. Records or Walk may be
// nil when they weren't read; the checks that need them are then skipped.
type Inputs struct {
	Records map[string]store.Record
	Tables  *fpdb.Tables
	Walk    []fswalk.Entry
	// WalkModes is false when Walk came from a capture (no mode bits).
	WalkModes bool
}

// mtimeSlack is how far the structural version's mtime may be from the
// store's: the extension's Date keeps less than nanosecond precision (the
// recorded values have 3 decimals).
const mtimeSlack = 0.0011

// The checks, in report order.
const (
	ckStoreNotFP = "store-not-fp"
	ckFPNotStore = "fp-not-store"
	ckContent    = "content-version"
	ckStructural = "structural-version"
	ckDirVersion = "dir-version"
	ckDiskSize   = "disk-size"
	ckOwnerMode  = "owner-mode"
	ckDataless   = "dataless"
	ckWalkNotFS  = "walk-not-fs"
	ckFSNotWalk  = "fs-not-walk"
)

// Consistency compares the four states (080 W7.2). It compares only what
// syncs: sizes, versions, the owner's mode bits and (through the
// structural version's digest) the xattrs the extension reports, which are
// the ones passing xattr_preserve_for_intent(SYNC) (prompts/112).
func Consistency(in Inputs) []Check {
	checks := []*Check{
		{Name: ckStoreNotFP, Desc: "live in the store, not in FP_snapshot (never enumerated, or lost)"},
		{Name: ckFPNotStore, Desc: "in FP_snapshot, not live in the store"},
		{Name: ckContent, Desc: "file or symlink: FP_snapshot content version != what the extension would report now"},
		{Name: ckStructural, Desc: "file or symlink: FP_snapshot structural version != the store's name/size/mtime/mode/xattrs"},
		{Name: ckDirVersion, Info: true, Desc: "directory: FP_snapshot version != the store's (a commit changes a directory's " +
			"object ID, size and mtime, and fileproviderd doesn't re-read the directory item; seen after every 080 commit)"},
		{Name: ckDiskSize, Desc: "materialized file whose size on disk != the store's (a stale content version, 080 E14(a))"},
		{Name: ckOwnerMode, Desc: "owner mode bits on disk != the store's"},
		{Name: ckDataless, Desc: "FS_snapshot.metadata_is_dataless != SF_DATALESS on disk"},
		{Name: ckWalkNotFS, Desc: "on disk, no FS_snapshot row with that inode"},
		{Name: ckFSNotWalk, Desc: "FS_snapshot row whose inode the walk didn't see (under an enumerated directory)"},
	}

	byName := map[string]*Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}

	t := in.Tables

	fpByID := map[string]fpdb.FPItem{}
	for _, f := range t.FP {
		fpByID[f.ID] = f
	}

	fsByID := map[int64]fpdb.FSItem{}
	fsByIno := map[int64]fpdb.FSItem{}

	for _, f := range t.FS {
		fsByID[f.ID] = f
		if f.FileID != 0 {
			fsByIno[f.FileID] = f
		}
	}

	fpOfFS := map[int64]string{}

	for _, r := range t.Recon {
		if r.FSID != nil && r.FPID != nil {
			fpOfFS[*r.FSID] = *r.FPID
		}
	}

	fpPath := func(id string) string {
		var parts []string

		for i := 0; i < 256 && id != fpdb.RootID && id != ""; i++ {
			f, ok := fpByID[id]
			if !ok {
				parts = append(parts, "<"+id+">")
				break
			}

			parts = append(parts, f.Filename)
			id = f.ParentID
		}

		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}

		if len(parts) == 0 {
			return "."
		}

		return path.Join(parts...)
	}

	storePath := func(id string) string {
		var parts []string

		for i := 0; i < 256 && id != store.RootID && id != ""; i++ {
			r, ok := in.Records[id]
			if !ok {
				parts = append(parts, "<"+id+">")
				break
			}

			parts = append(parts, r.Name)
			id = r.ParentID
		}

		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}

		if len(parts) == 0 {
			return "."
		}

		return path.Join(parts...)
	}

	live := func(id string) (store.Record, bool) {
		r, ok := in.Records[id]
		return r, ok && !r.Tombstone
	}

	// Store ↔ FP_snapshot.
	if in.Records == nil {
		for _, n := range []string{ckStoreNotFP, ckFPNotStore, ckContent, ckStructural, ckDirVersion, ckDiskSize, ckOwnerMode} {
			byName[n].Skipped = "store not read"
		}
	} else {
		for _, id := range sortedKeys(in.Records) {
			if _, ok := live(id); !ok {
				continue
			}

			if _, ok := fpByID[toFPID(id)]; !ok {
				byName[ckStoreNotFP].add(storePath(id) + " (" + id + ")")
			}
		}

		for _, f := range t.FP {
			if f.ID == fpdb.TrashID {
				continue
			}

			rec, ok := live(toStoreID(f.ID))
			if !ok {
				byName[ckFPNotStore].add(fpPath(f.ID) + " (" + f.ID + ")")
				continue
			}

			it := session.ItemFromRecord(rec)
			p := storePath(rec.ID)

			var contentDiff string
			if f.ContentVersion != it.Version {
				contentDiff = fmt.Sprintf("content fileproviderd %q, store %q", f.ContentVersion, it.Version)
			}

			structDiff := structuralDiff(f.StructuralVersion, it)

			if it.Type == "d" && it.PackageType == "" {
				if d := joinNonEmpty(contentDiff, structDiff); d != "" {
					byName[ckDirVersion].add(p + ": " + d)
				}

				continue
			}

			if contentDiff != "" {
				byName[ckContent].add(p + ": " + contentDiff)
			}

			if structDiff != "" {
				byName[ckStructural].add(p + ": " + structDiff)
			}
		}
	}

	// Walk ↔ FS_snapshot, and through it to the store.
	if in.Walk == nil {
		for _, n := range []string{ckDiskSize, ckOwnerMode, ckDataless, ckWalkNotFS, ckFSNotWalk} {
			byName[n].Skipped = "mount not walked"
		}
	} else {
		if !in.WalkModes {
			byName[ckOwnerMode].Skipped = "walk has no mode bits (a capture)"
		}

		seen := map[int64]bool{}

		for _, e := range in.Walk {
			ino := int64(e.Ino) //nolint:gosec
			seen[ino] = true

			fs, ok := fsByIno[ino]
			if !ok {
				byName[ckWalkNotFS].add(e.Rel)
				continue
			}

			if (fs.Dataless != 0) != e.Dataless {
				byName[ckDataless].add(fmt.Sprintf("%s: FS_snapshot %d, disk %v", e.Rel, fs.Dataless, e.Dataless))
			}

			if in.Records == nil {
				continue
			}

			rec, ok := live(toStoreID(fpOfFS[fs.ID]))
			if !ok {
				continue // the backlog or fp-not-store covers it
			}

			it := session.ItemFromRecord(rec)

			if e.Kind == 'f' && !e.Dataless && e.Size != it.Size {
				byName[ckDiskSize].add(fmt.Sprintf("%s: disk %d, store %d", e.Rel, e.Size, it.Size))
			}

			if in.WalkModes && e.Kind != 'l' && it.Mode != 0 && e.Mode&0o700 != it.Mode&0o700 {
				byName[ckOwnerMode].add(fmt.Sprintf("%s: disk %#o, store %#o", e.Rel, e.Mode&0o777, it.Mode&0o777))
			}
		}

		// An FS_snapshot row is only expected on disk if its parent
		// directory was walked (the walk doesn't descend into a dataless
		// directory).
		walkedDir := map[int64]bool{}

		for _, e := range in.Walk {
			if e.Kind == 'd' && !e.Dataless {
				walkedDir[int64(e.Ino)] = true //nolint:gosec
			}
		}

		for _, f := range t.FS {
			if f.FileID == 0 || seen[f.FileID] {
				continue
			}

			parent, ok := fsByID[f.ParentID]
			if f.ID != 0 && ok && !walkedDir[parent.FileID] {
				continue
			}

			byName[ckFSNotWalk].add(fmt.Sprintf("%s (inode %d)", fsPath(fsByID, f), f.FileID))
		}
	}

	out := make([]Check, 0, len(checks))
	for _, c := range checks {
		if c.Examples == nil {
			c.Examples = []string{}
		}

		out = append(out, *c)
	}

	return out
}

func joinNonEmpty(parts ...string) string {
	var out []string

	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}

	return strings.Join(out, "; ")
}

// fsPath is an FS_snapshot row's path from the domain root.
func fsPath(byID map[int64]fpdb.FSItem, f fpdb.FSItem) string {
	var parts []string

	for i := 0; i < 256 && f.ID != 0; i++ {
		parts = append(parts, f.Filename)

		p, ok := byID[f.ParentID]
		if !ok {
			break
		}

		f = p
	}

	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	if len(parts) == 0 {
		return "."
	}

	return path.Join(parts...)
}

func toFPID(storeID string) string {
	if storeID == store.RootID {
		return fpdb.RootID
	}

	return storeID
}

func toStoreID(fpID string) string {
	if fpID == fpdb.RootID {
		return store.RootID
	}

	return fpID
}

func sortedKeys(m map[string]store.Record) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}

	sort.Strings(keys)

	return keys
}

// structuralDiff compares an FP_snapshot structural version with the
// metadata version the extension builds from it (Item.swift itemVersion):
// "name|size|mtime|mode|xattrsDigest". The mtime is compared within
// mtimeSlack. "" when they agree.
func structuralDiff(recorded string, it session.Item) string {
	// The name may contain '|': split the other four fields off the right.
	f := strings.Split(recorded, "|")
	if len(f) < 5 {
		return fmt.Sprintf("unparseable %q", recorded)
	}

	n := len(f)
	name := strings.Join(f[:n-4], "|")
	size, mtime, mode, digest := f[n-4], f[n-3], f[n-2], f[n-1]

	var diffs []string

	if name != it.Name {
		diffs = append(diffs, fmt.Sprintf("name %q != %q", name, it.Name))
	}

	if size != strconv.FormatInt(it.Size, 10) {
		diffs = append(diffs, fmt.Sprintf("size %s != %d", size, it.Size))
	}

	want := float64(it.ModTime.UnixNano()) / 1e9
	if got, err := strconv.ParseFloat(mtime, 64); err != nil || math.Abs(got-want) > mtimeSlack {
		diffs = append(diffs, fmt.Sprintf("mtime %s != %.6f", mtime, want))
	}

	if mode != strconv.FormatUint(uint64(it.Mode), 10) {
		diffs = append(diffs, fmt.Sprintf("mode %s != %d", mode, it.Mode))
	}

	if d := XattrsDigest(it.Xattrs); digest != d {
		diffs = append(diffs, fmt.Sprintf("xattrs digest %q != %q", digest, d))
	}

	return strings.Join(diffs, ", ")
}

// XattrsDigest is Item.swift's xattrsDigest: SHA-256 over the sorted names,
// each name and value followed by a NUL, first 8 bytes in hex; "" for none.
func XattrsDigest(x map[string][]byte) string {
	if len(x) == 0 {
		return ""
	}

	names := make([]string, 0, len(x))
	for n := range x {
		names = append(names, n)
	}

	sort.Strings(names)

	h := sha256.New()
	for _, n := range names {
		h.Write([]byte(n))
		h.Write([]byte{0})
		h.Write(x[n])
		h.Write([]byte{0})
	}

	return hex.EncodeToString(h.Sum(nil)[:8])
}
