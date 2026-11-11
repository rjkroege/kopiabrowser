// Package fpcheck joins a domain's states (the store, fileproviderd's
// FP_snapshot / FS_snapshot / reconciliation_table, and a walk of the mount)
// and checks them against each other. cmd/fpstate prints the four-way
// report (prompts/145, 080 W7.2); cmd/fpaudit (prompts/151) adds the
// expected-state table, the extension's own items and the snapshot on top
// of the same Index.
package fpcheck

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

// MtimeSlack is how far the structural version's mtime may be from the
// store's: the extension's Date keeps less than nanosecond precision (the
// recorded values have 3 decimals).
const MtimeSlack = 0.0011

// The checks, in report order.
const (
	CkStoreNotFP = "store-not-fp"
	CkFPNotStore = "fp-not-store"
	CkContent    = "content-version"
	CkStructural = "structural-version"
	CkDirVersion = "dir-version"
	CkDiskSize   = "disk-size"
	CkOwnerMode  = "owner-mode"
	CkDataless   = "dataless"
	CkWalkNotFS  = "walk-not-fs"
	CkFSNotWalk  = "fs-not-walk"
)

// Index is the join of the four states: fileproviderd's rows by ID and by
// inode, the reconciliation table's FS → FP mapping, and paths for store
// records and FP_snapshot rows. Consistency and cmd/fpaudit both read the
// states through it, so there is one joiner.
type Index struct {
	in Inputs

	FPByID  map[string]fpdb.FPItem
	FSByID  map[int64]fpdb.FSItem
	FSByIno map[int64]fpdb.FSItem
	// FPOfFS maps an FS_snapshot id to the FP_snapshot id it reconciles with.
	FPOfFS map[int64]string
}

// NewIndex builds the join. in.Tables must be set.
func NewIndex(in Inputs) *Index {
	x := &Index{
		in:      in,
		FPByID:  map[string]fpdb.FPItem{},
		FSByID:  map[int64]fpdb.FSItem{},
		FSByIno: map[int64]fpdb.FSItem{},
		FPOfFS:  map[int64]string{},
	}

	t := in.Tables

	for _, f := range t.FP {
		x.FPByID[f.ID] = f
	}

	for _, f := range t.FS {
		x.FSByID[f.ID] = f
		if f.FileID != 0 {
			x.FSByIno[f.FileID] = f
		}
	}

	for _, r := range t.Recon {
		if r.FSID != nil && r.FPID != nil {
			x.FPOfFS[*r.FSID] = *r.FPID
		}
	}

	return x
}

// Records is the store's records (nil when the store wasn't read).
func (x *Index) Records() map[string]store.Record { return x.in.Records }

// Live is the store record id when it exists and isn't a tombstone.
func (x *Index) Live(id string) (store.Record, bool) {
	r, ok := x.in.Records[id]
	return r, ok && !r.Tombstone
}

// FPPath is an FP_snapshot row's path from the domain root ("." for the
// root). An unknown ancestor shows as "<id>".
func (x *Index) FPPath(id string) string {
	var parts []string

	for i := 0; i < 256 && id != fpdb.RootID && id != ""; i++ {
		f, ok := x.FPByID[id]
		if !ok {
			parts = append(parts, "<"+id+">")
			break
		}

		parts = append(parts, f.Filename)
		id = f.ParentID
	}

	return joinReversed(parts)
}

// StorePath is a store record's path from the domain root ("." for the
// root). An unknown ancestor shows as "<id>".
func (x *Index) StorePath(id string) string {
	var parts []string

	for i := 0; i < 256 && id != store.RootID && id != ""; i++ {
		r, ok := x.in.Records[id]
		if !ok {
			parts = append(parts, "<"+id+">")
			break
		}

		parts = append(parts, r.Name)
		id = r.ParentID
	}

	return joinReversed(parts)
}

// FSPath is an FS_snapshot row's path from the domain root.
func (x *Index) FSPath(f fpdb.FSItem) string {
	var parts []string

	for i := 0; i < 256 && f.ID != 0; i++ {
		parts = append(parts, f.Filename)

		p, ok := x.FSByID[f.ParentID]
		if !ok {
			break
		}

		f = p
	}

	return joinReversed(parts)
}

// OfInode is what fileproviderd knows about the item with inode ino: its
// FS_snapshot row and, when reconciled, the FP_snapshot id.
func (x *Index) OfInode(ino int64) (fs fpdb.FSItem, fpID string, ok bool) {
	fs, ok = x.FSByIno[ino]
	if !ok {
		return fs, "", false
	}

	return fs, x.FPOfFS[fs.ID], true
}

// InsidePackage is whether store record id lies under a package
// (Record.PackageType on an ancestor). fileproviderd knows a package as one
// item and never sees its descendants (prompts/074).
func (x *Index) InsidePackage(id string) bool {
	r, ok := x.in.Records[id]

	for i := 0; ok && i < 256 && r.ParentID != ""; i++ {
		if r, ok = x.in.Records[r.ParentID]; ok && r.PackageType != "" && !r.Tombstone {
			return true
		}
	}

	return false
}

// PackagePaths are the paths (from the domain root) of the live packages.
func (x *Index) PackagePaths() []string {
	var out []string

	for id, r := range x.in.Records {
		if r.PackageType != "" && !r.Tombstone {
			out = append(out, x.StorePath(id))
		}
	}

	return out
}

// UnderAny is whether p lies strictly below one of dirs.
func UnderAny(p string, dirs []string) bool {
	for _, d := range dirs {
		if strings.HasPrefix(p, d+"/") {
			return true
		}
	}

	return false
}

func joinReversed(parts []string) string {
	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	if len(parts) == 0 {
		return "."
	}

	return path.Join(parts...)
}

// Consistency compares the four states (080 W7.2). It compares only what
// syncs: sizes, versions, the owner's mode bits and (through the
// structural version's digest) the xattrs the extension reports, which are
// the ones passing xattr_preserve_for_intent(SYNC), minus NO_EXPORT names,
// plus the Info.plist's additional syncable names (prompts/112, 169).
func Consistency(in Inputs) []Check {
	checks := []*Check{
		{Name: CkStoreNotFP, Desc: "live in the store, not in FP_snapshot (never enumerated, or lost)"},
		{Name: CkFPNotStore, Desc: "in FP_snapshot, not live in the store"},
		{Name: CkContent, Desc: "file or symlink: FP_snapshot content version != what the extension would report now"},
		{Name: CkStructural, Desc: "file or symlink: FP_snapshot structural version != the store's name/size/mtime/mode/xattrs"},
		// A package is fetched, so it is compared under content-version and
		// structural-version instead (prompts/164 decision 12, 157).
		{Name: CkDirVersion, Info: true, Desc: "directory, not a package: FP_snapshot version != the store's (a commit changes a directory's " +
			"object ID, size and mtime, and fileproviderd doesn't re-read the directory item; seen after every 080 commit)"},
		{Name: CkDiskSize, Desc: "materialized file whose size on disk != the store's (a stale content version, 080 E14(a))"},
		{Name: CkOwnerMode, Desc: "owner mode bits on disk != the store's"},
		{Name: CkDataless, Desc: "FS_snapshot.metadata_is_dataless != SF_DATALESS on disk"},
		{Name: CkWalkNotFS, Desc: "on disk, no FS_snapshot row with that inode"},
		{Name: CkFSNotWalk, Desc: "FS_snapshot row whose inode the walk didn't see (under an enumerated directory)"},
	}

	byName := map[string]*Check{}
	for _, c := range checks {
		byName[c.Name] = c
	}

	t := in.Tables
	x := NewIndex(in)

	// Store ↔ FP_snapshot.
	if in.Records == nil {
		for _, n := range []string{CkStoreNotFP, CkFPNotStore, CkContent, CkStructural, CkDirVersion, CkDiskSize, CkOwnerMode} {
			byName[n].Skipped = "store not read"
		}
	} else {
		for _, id := range sortedKeys(in.Records) {
			if _, ok := x.Live(id); !ok || x.InsidePackage(id) {
				continue
			}

			if _, ok := x.FPByID[ToFPID(id)]; !ok {
				byName[CkStoreNotFP].add(x.StorePath(id) + " (" + id + ")")
			}
		}

		for _, f := range t.FP {
			if f.ID == fpdb.TrashID {
				continue
			}

			rec, ok := x.Live(ToStoreID(f.ID))
			if !ok {
				byName[CkFPNotStore].add(x.FPPath(f.ID) + " (" + f.ID + ")")
				continue
			}

			it := session.ItemFromRecord(rec)
			p := x.StorePath(rec.ID)

			var contentDiff string
			if f.ContentVersion != it.Version {
				contentDiff = fmt.Sprintf("content fileproviderd %q, store %q", f.ContentVersion, it.Version)
			}

			structDiff := StructuralDiff(f.StructuralVersion, it)

			if it.Type == "d" && it.PackageType == "" {
				if d := joinNonEmpty(contentDiff, structDiff); d != "" {
					byName[CkDirVersion].add(p + ": " + d)
				}

				continue
			}

			if contentDiff != "" {
				byName[CkContent].add(p + ": " + contentDiff)
			}

			if structDiff != "" {
				byName[CkStructural].add(p + ": " + structDiff)
			}
		}
	}

	// Walk ↔ FS_snapshot, and through it to the store.
	if in.Walk == nil {
		for _, n := range []string{CkDiskSize, CkOwnerMode, CkDataless, CkWalkNotFS, CkFSNotWalk} {
			byName[n].Skipped = "mount not walked"
		}
	} else {
		if !in.WalkModes {
			byName[CkOwnerMode].Skipped = "walk has no mode bits (a capture)"
		}

		seen := map[int64]bool{}

		var pkgs []string
		if in.Records != nil {
			pkgs = x.PackagePaths()
		}

		for _, e := range in.Walk {
			ino := int64(e.Ino) //nolint:gosec
			seen[ino] = true

			if UnderAny(e.Rel, pkgs) {
				continue // a materialized package's contents: not items
			}

			fs, fpID, ok := x.OfInode(ino)
			if !ok {
				byName[CkWalkNotFS].add(e.Rel)
				continue
			}

			if (fs.Dataless != 0) != e.Dataless {
				byName[CkDataless].add(fmt.Sprintf("%s: FS_snapshot %d, disk %v", e.Rel, fs.Dataless, e.Dataless))
			}

			if in.Records == nil {
				continue
			}

			rec, ok := x.Live(ToStoreID(fpID))
			if !ok {
				continue // the backlog or fp-not-store covers it
			}

			it := session.ItemFromRecord(rec)

			if e.Kind == 'f' && !e.Dataless && e.Size != it.Size {
				byName[CkDiskSize].add(fmt.Sprintf("%s: disk %d, store %d", e.Rel, e.Size, it.Size))
			}

			if in.WalkModes && e.Kind != 'l' && it.Mode != 0 && e.Mode&0o700 != it.Mode&0o700 {
				byName[CkOwnerMode].add(fmt.Sprintf("%s: disk %#o, store %#o", e.Rel, e.Mode&0o777, it.Mode&0o777))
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

			parent, ok := x.FSByID[f.ParentID]
			if f.ID != 0 && ok && !walkedDir[parent.FileID] {
				continue
			}

			byName[CkFSNotWalk].add(fmt.Sprintf("%s (inode %d)", x.FSPath(f), f.FileID))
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

// ToFPID maps a store ID to fileproviderd's (the root differs).
func ToFPID(storeID string) string {
	if storeID == store.RootID {
		return fpdb.RootID
	}

	return storeID
}

// ToStoreID maps a fileproviderd ID to the store's.
func ToStoreID(fpID string) string {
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

// StructuralVersion is an FP_snapshot structural version (Item.swift's
// metadataVersion, "name|size|mtime|mode|xattrsDigest") split into fields.
type StructuralVersion struct {
	Name   string
	Size   int64
	Mtime  float64
	Mode   uint32
	Digest string
}

// ParseStructural splits a recorded structural version. The name may
// contain '|': the other four fields are split off the right.
func ParseStructural(recorded string) (StructuralVersion, error) {
	f := strings.Split(recorded, "|")
	if len(f) < 5 {
		return StructuralVersion{}, fmt.Errorf("unparseable %q", recorded)
	}

	n := len(f)
	v := StructuralVersion{Name: strings.Join(f[:n-4], "|"), Digest: f[n-1]}

	var err error
	if v.Size, err = strconv.ParseInt(f[n-4], 10, 64); err != nil {
		return v, fmt.Errorf("size in %q: %w", recorded, err)
	}

	if v.Mtime, err = strconv.ParseFloat(f[n-3], 64); err != nil {
		return v, fmt.Errorf("mtime in %q: %w", recorded, err)
	}

	m, err := strconv.ParseUint(f[n-2], 10, 32)
	if err != nil {
		return v, fmt.Errorf("mode in %q: %w", recorded, err)
	}

	v.Mode = uint32(m)

	return v, nil
}

// StructuralDiff compares an FP_snapshot structural version with the
// metadata version the extension builds from it (Item.swift itemVersion):
// "name|size|mtime|mode|xattrsDigest". The mtime is compared within
// MtimeSlack. "" when they agree.
func StructuralDiff(recorded string, it session.Item) string {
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
	if got, err := strconv.ParseFloat(mtime, 64); err != nil || math.Abs(got-want) > MtimeSlack {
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
