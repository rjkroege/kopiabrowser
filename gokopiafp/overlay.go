package gokopiafp

// The overlay filesystem (prompts/design.md §7): an fs.Directory tree merging the
// base snapshot with the delta store, handed to kopia's uploader to create
// snapshots. Clean nodes implement snapshot.HasDirEntryOrNil returning the
// stored DirEntry, so the uploader verifies the object and reuses it without
// reading or hashing anything (snapshot/snapshotfs/upload.go short-circuits
// both files and whole directories). Only dirty files are ever opened.

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/snapshotfs"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// OverlayCounters observe uploader behavior; tests use them to prove the
// short-circuit (CleanFileOpens must stay 0 across a snapshot).
type OverlayCounters struct {
	CleanFileOpens int64 // content opens on clean nodes — should never happen
	CleanReuses    int64 // DirEntryOrNil short-circuits served
	DirtyFileOpens int64 // content opens on dirty/new files
}

// frozenContent is a dirty file's content snapshotted at BuildOverlay time: a
// hard link to the delta file (so a concurrent local edit can unlink/replace the
// delta file without pulling the bytes out from under the uploader) plus the
// metadata that must match those frozen bytes.
type frozenContent struct {
	path  string
	size  int64
	mode  uint32
	mtime time.Time
}

type overlay struct {
	rep      repo.Repository
	st       *store.Store
	counters *OverlayCounters

	// dirtyDirs holds item IDs of directories with any modification beneath
	// them; only these are recursed into by the uploader.
	dirtyDirs map[string]bool

	// frozen/captured pin each dirty file's content and generation for the
	// duration of the upload (perf-improvement #3). stageDir holds the hard
	// links; the caller removes it after the snapshot.
	frozen   map[string]frozenContent
	captured map[string]uint64
	stageDir string

	// capturedMeta pins each modified record's MetaGeneration (prompts/112),
	// for CommitSnapshot to spot a metadata change made mid-upload.
	capturedMeta map[string]uint64

	// held are the items this snapshot leaves at their last committed
	// version (prompts/181: a large file or package still being written),
	// and excluded the modified records at or under them. A held item is
	// left out of its parent's store listing without masking its name, so
	// the parent's base listing supplies its committed entry, or nothing if
	// it was never committed; its records don't mark anything dirty.
	held     map[string]bool
	excluded map[string]bool
}

// OverlayResult carries the live upload counters plus the frozen-content
// bookkeeping the caller needs after the upload: the generation captured per
// item (so CommitSnapshot can tell an item edited mid-upload from a clean one)
// and the staging dir to remove.
type OverlayResult struct {
	Counters     *OverlayCounters
	Captured     map[string]uint64
	CapturedMeta map[string]uint64
	StageDir     string
}

// stagingRoot is where BuildOverlay hard-links frozen dirty content for the
// duration of a snapshot (one subdir per snapshot).
func stagingRoot(st *store.Store) string {
	return filepath.Join(filepath.Dir(st.DeltaDir()), "staging")
}

// SweepStaging removes any leftover snapshot staging directory. It is called at
// domain open, when no snapshot is running, so anything present is stale — e.g.
// hard links left pinning frozen content by a run that was killed mid-upload.
func SweepStaging(st *store.Store) error {
	return os.RemoveAll(stagingRoot(st))
}

// BuildOverlay constructs the upload root for the store's current state, and
// freezes every dirty file's content (hard-linked into a staging dir) so a
// local edit during the upload can't corrupt it. The returned counters are live
// during the upload; the caller removes OverlayResult.StageDir afterwards.
func BuildOverlay(rep repo.Repository, st *store.Store) (fs.Directory, *OverlayResult, error) {
	return buildOverlay(rep, st, nil, nil)
}

// buildOverlay is BuildOverlay leaving the items in held (and the modified
// records in excluded, HeldSubtree's answer for held) at their last
// committed version.
func buildOverlay(rep repo.Repository, st *store.Store, held, excluded map[string]bool) (fs.Directory, *OverlayResult, error) {
	ov := newOverlay(rep, st)
	ov.held, ov.excluded = held, excluded
	stageBase := filepath.Join(stagingRoot(st), fmt.Sprintf("%d", time.Now().UnixNano()))

	err := ov.markModified(func(rec store.Record) error {
		ov.capturedMeta[rec.ID] = rec.MetaGeneration

		if rec.Type == string(snapshot.EntryTypeFile) && rec.Dirty && rec.ContentFile != "" {
			return ov.freezeContent(stageBase, rec)
		}

		return nil
	})
	if err != nil {
		return nil, nil, err
	}

	root, ok := st.Get(store.RootID)
	if !ok || root.Base == nil {
		return nil, nil, errors.New("store has no hydrated root")
	}

	rootDE, err := DecodeDirEntry(root.Base)
	if err != nil {
		return nil, nil, err
	}

	return &overlayDir{ov: ov, rec: root, baseDE: rootDE},
		&OverlayResult{Counters: ov.counters, Captured: ov.captured, CapturedMeta: ov.capturedMeta, StageDir: ov.stageDir}, nil
}

// OverlayEntry returns item id's subtree as the overlay presents it: the
// same merged base + store view a snapshot uploads, here for reading
// (Repo.Materialize). It freezes nothing, so a local edit racing the read
// can be seen half-applied; the caller fails and fileproviderd retries.
func OverlayEntry(rep repo.Repository, st *store.Store, id string) (fs.Entry, error) {
	ov := newOverlay(rep, st)

	if err := ov.markModified(nil); err != nil {
		return nil, err
	}

	rec, ok := st.Get(id)
	if !ok || rec.Tombstone {
		return nil, errors.Errorf("unknown item %q", id)
	}

	return ov.entryForRecord(rec)
}

func newOverlay(rep repo.Repository, st *store.Store) *overlay {
	return &overlay{
		rep:       rep,
		st:        st,
		counters:  &OverlayCounters{},
		dirtyDirs: map[string]bool{},
		frozen:    map[string]frozenContent{},
		captured:  map[string]uint64{},

		capturedMeta: map[string]uint64{},
	}
}

// markModified marks every directory with a modification beneath it dirty.
// O(delta): it walks upward from each modification with point lookups —
// never a full store scan. visit, if set, is called for each modified record.
func (ov *overlay) markModified(visit func(rec store.Record) error) error {
	for _, rec := range ov.st.ModifiedRecords() {
		if ov.excluded[rec.ID] {
			continue // held at its committed version (prompts/181)
		}

		for pid := rec.ParentID; ; {
			if ov.dirtyDirs[pid] {
				break
			}

			ov.dirtyDirs[pid] = true

			p, ok := ov.st.Get(pid)
			if !ok || pid == store.RootID {
				break
			}

			pid = p.ParentID
		}

		if rec.Type == string(snapshot.EntryTypeDirectory) && !rec.Tombstone {
			ov.dirtyDirs[rec.ID] = true
		}

		if visit != nil {
			if err := visit(rec); err != nil {
				return err
			}
		}
	}

	return nil
}

// HeldSubtree returns the IDs of the modified records that are, or lie
// under, an item in held (tombstones by their placement), for
// CreateSnapshotHolding to leave out of the upload and the commit.
func HeldSubtree(st *store.Store, held map[string]bool) map[string]bool {
	out := map[string]bool{}
	if len(held) == 0 {
		return out
	}

	for _, rec := range st.ModifiedRecords() {
		if held[rec.ID] {
			out[rec.ID] = true
			continue
		}

		for pid, depth := rec.ParentID, 0; pid != "" && depth <= store.MaxAncestorDepth; depth++ {
			if held[pid] {
				out[rec.ID] = true
				break
			}

			if pid == store.RootID {
				break
			}

			p, ok := st.Get(pid)
			if !ok {
				break
			}

			pid = p.ParentID
		}
	}

	return out
}

// freezeLinkHook, if non-nil, runs in freezeContent just before the link, with
// the item's ID: a test models an edit racing the freeze (prompts/166).
var freezeLinkHook func(id string)

// freezeContent hard-links rec's delta content into the staging dir (creating
// it lazily) and records the frozen generation. The link is made under the
// store lock against the item's current record (Store.LinkContent), so an
// edit that landed since ModifiedRecords is frozen at its newer generation
// rather than leaving a path that no longer exists (prompts/166). Only if the
// link itself fails does it fall back to the live delta path; the item is
// still captured, so CommitSnapshot keeps a racing edit dirty.
func (ov *overlay) freezeContent(stageBase string, rec store.Record) error {
	if ov.stageDir == "" {
		if err := os.MkdirAll(stageBase, 0o700); err != nil {
			return errors.Wrap(err, "creating snapshot staging dir")
		}

		ov.stageDir = stageBase
	}

	linkPath := filepath.Join(ov.stageDir, rec.ID)

	if freezeLinkHook != nil {
		freezeLinkHook(rec.ID)
	}

	path := filepath.Join(ov.st.DeltaDir(), rec.ContentFile)

	if cur, err := ov.st.LinkContent(rec.ID, linkPath); err == nil {
		if cur.Generation != rec.Generation {
			log.Printf("[snapshot] freeze: id=%q was edited since the modified set was read; froze gen %d (was %d)",
				rec.ID, cur.Generation, rec.Generation)
		}

		rec, path = cur, linkPath
		ov.capturedMeta[rec.ID] = rec.MetaGeneration
	} else {
		log.Printf("[snapshot] freeze: id=%q gen %d: %v; using the live delta path", rec.ID, rec.Generation, err)
	}

	ov.captured[rec.ID] = rec.Generation
	ov.frozen[rec.ID] = frozenContent{path: path, size: rec.Size, mode: rec.Mode, mtime: rec.EffectiveModTime()}

	return nil
}

// ---------------------------------------------------------------- entries

// deBacked adapts a snapshot.DirEntry to the fs.Entry metadata surface.
type deBacked struct {
	de *snapshot.DirEntry
}

func (e deBacked) Name() string       { return e.de.Name }
func (e deBacked) Size() int64        { return e.de.FileSize }
func (e deBacked) ModTime() time.Time { return e.de.ModTime.ToTime() }

func (e deBacked) Mode() os.FileMode {
	m := os.FileMode(e.de.Permissions) //nolint:gosec

	switch e.de.Type {
	case snapshot.EntryTypeDirectory:
		m |= os.ModeDir
	case snapshot.EntryTypeSymlink:
		m |= os.ModeSymlink
	}

	return m
}
func (e deBacked) IsDir() bool { return e.de.Type == snapshot.EntryTypeDirectory }
func (e deBacked) Sys() any    { return nil }
func (e deBacked) Owner() fs.OwnerInfo {
	return fs.OwnerInfo{UserID: e.de.UserID, GroupID: e.de.GroupID}
}
func (e deBacked) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (e deBacked) LocalFilesystemPath() string { return "" }
func (e deBacked) Close()                      {}

// ExtendedAttributes reports the metadata the snapshot recorded. The uploader
// stores whatever an entry reports here, even for an entry it short-circuited
// through HasDirEntryOrNil, so returning nil would erase the attributes of
// every untouched entry. kopia's own placeholders (fs/localfs/shallow_fs.go,
// snapshotfs/repofs.go) answer the same way (prompts/112).
func (e deBacked) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return e.de.Attributes.Filtered(opts), nil
}

// EffectiveAttributes returns a record's extended metadata: what its base
// snapshot recorded, with its xattrs replaced by the local ones for a created
// or metadata-modified record (prompts/112), and its BSD flags and birth time
// by the ones read from disk when a package was imported (prompts/113). The
// ACL always comes from the base. nil means none.
func EffectiveAttributes(rec store.Record) *fs.ExtendedAttributes {
	var a *fs.ExtendedAttributes

	if rec.Base != nil {
		if de, err := DecodeDirEntry(rec.Base); err == nil {
			a = de.Attributes
		}
	}

	if !rec.LocalMetadata() {
		return a
	}

	if a == nil {
		a = &fs.ExtendedAttributes{}
	} else {
		a = a.Clone()
	}

	a.Xattrs = nil
	if x := rec.EffectiveXattrs(); len(x) > 0 {
		a.Xattrs = x
	}

	if rec.BSDFlags != 0 {
		a.BSDFlags = rec.BSDFlags
	}

	if rec.BirthTime != 0 {
		a.BirthTime = fs.UTCTimestamp(rec.BirthTime)
	}

	if a.IsEmpty() {
		return nil
	}

	return a
}

// recordAttributes is the metadata of a node built from a store record.
func recordAttributes(rec store.Record, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return EffectiveAttributes(rec).Filtered(opts), nil
}

// withLocalMetadata returns de, the record's decoded Base, carrying the
// record's effective mode and attributes, so a clean node built from it
// reports a local chmod or xattr change. de's ObjectID is untouched: the
// content is unchanged, so the uploader still short-circuits it.
func withLocalMetadata(rec store.Record, de *snapshot.DirEntry) *snapshot.DirEntry {
	if !rec.MetaModified {
		return de
	}

	if m := rec.EffectiveMode(); m != 0 {
		de.Permissions = snapshot.Permissions(m)
	}

	if t, ok := rec.LocalModTime(); ok {
		// A date set on its own (prompts/143).
		de.ModTime = fs.UTCTimestamp(t.UnixNano())
	}

	de.Attributes = EffectiveAttributes(rec)

	return de
}

// cleanFile is an unmodified file: the uploader takes its DirEntry and never
// opens it. Open falls back to the repository (correctness safety net) but
// counts as a CleanFileOpen.
type cleanFile struct {
	deBacked
	ov *overlay
}

func (f *cleanFile) DirEntryOrNil(_ context.Context) (*snapshot.DirEntry, error) {
	atomic.AddInt64(&f.ov.counters.CleanReuses, 1)
	return f.de, nil
}

func (f *cleanFile) Open(ctx context.Context) (fs.Reader, error) {
	atomic.AddInt64(&f.ov.counters.CleanFileOpens, 1)

	file, ok := snapshotfs.EntryFromDirEntry(f.ov.rep, f.de).(fs.File)
	if !ok {
		return nil, errors.Errorf("clean entry %q is not a file", f.de.Name)
	}

	return file.Open(ctx) //nolint:wrapcheck
}

var (
	_ fs.File                   = (*cleanFile)(nil)
	_ snapshot.HasDirEntryOrNil = (*cleanFile)(nil)
)

// cleanDir is a directory with no modifications beneath it: the uploader
// takes its DirEntry for the whole subtree.
type cleanDir struct {
	deBacked
	ov *overlay
}

func (d *cleanDir) DirEntryOrNil(_ context.Context) (*snapshot.DirEntry, error) {
	atomic.AddInt64(&d.ov.counters.CleanReuses, 1)
	return d.de, nil
}

func (d *cleanDir) SupportsMultipleIterations() bool { return true }

func (d *cleanDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	return fs.IterateEntriesAndFindChild(ctx, d, name) //nolint:wrapcheck
}

func (d *cleanDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	// not reached during upload (short-circuited); serve from the repo
	dir, ok := snapshotfs.EntryFromDirEntry(d.ov.rep, d.de).(fs.Directory)
	if !ok {
		return nil, errors.Errorf("clean entry %q is not a directory", d.de.Name)
	}

	return dir.Iterate(ctx) //nolint:wrapcheck
}

var (
	_ fs.Directory              = (*cleanDir)(nil)
	_ snapshot.HasDirEntryOrNil = (*cleanDir)(nil)
)

// cleanSymlink serves an unmodified symlink; the uploader re-reads the
// target (tiny) and dedup makes the write free.
type cleanSymlink struct {
	deBacked
	ov *overlay
}

func (l *cleanSymlink) Readlink(ctx context.Context) (string, error) {
	sym, ok := snapshotfs.EntryFromDirEntry(l.ov.rep, l.de).(fs.Symlink)
	if !ok {
		return "", errors.Errorf("clean entry %q is not a symlink", l.de.Name)
	}

	return sym.Readlink(ctx) //nolint:wrapcheck
}

func (l *cleanSymlink) Resolve(ctx context.Context) (fs.Entry, error) {
	sym, ok := snapshotfs.EntryFromDirEntry(l.ov.rep, l.de).(fs.Symlink)
	if !ok {
		return nil, errors.Errorf("clean entry %q is not a symlink", l.de.Name)
	}

	return sym.Resolve(ctx) //nolint:wrapcheck
}

var _ fs.Symlink = (*cleanSymlink)(nil)

// dirtyFile reads modified/new content from the delta area.
type dirtyFile struct {
	rec  store.Record
	path string
	ov   *overlay
}

func (f *dirtyFile) Name() string       { return f.rec.Name }
func (f *dirtyFile) Size() int64        { return f.rec.Size }
func (f *dirtyFile) ModTime() time.Time { return f.rec.EffectiveModTime() }
func (f *dirtyFile) IsDir() bool        { return false }
func (f *dirtyFile) Sys() any           { return nil }
func (f *dirtyFile) Mode() os.FileMode {
	if m := f.rec.EffectiveMode(); m != 0 {
		return os.FileMode(m)
	}

	return 0o644
}
func (f *dirtyFile) Owner() fs.OwnerInfo {
	// a modified base file keeps its owner; created files have none
	if f.rec.Base != nil {
		if de, err := DecodeDirEntry(f.rec.Base); err == nil {
			return fs.OwnerInfo{UserID: de.UserID, GroupID: de.GroupID}
		}
	}

	return fs.OwnerInfo{}
}
func (f *dirtyFile) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return recordAttributes(f.rec, opts)
}
func (f *dirtyFile) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (f *dirtyFile) LocalFilesystemPath() string { return f.path }
func (f *dirtyFile) Close()                      {}

type dirtyFileReader struct {
	*os.File
	entry fs.Entry
}

func (r *dirtyFileReader) Entry() (fs.Entry, error) { return r.entry, nil }

func (f *dirtyFile) Open(_ context.Context) (fs.Reader, error) {
	atomic.AddInt64(&f.ov.counters.DirtyFileOpens, 1)

	file, err := os.Open(f.path)
	if err != nil {
		return nil, errors.Wrapf(err, "opening delta content for %q", f.rec.Name)
	}

	return &dirtyFileReader{file, f}, nil
}

var _ fs.File = (*dirtyFile)(nil)

// dirtySymlink serves a locally created, not-yet-snapshotted symlink. Unlike
// dirtyFile, its content is the target string held directly on the record
// (store.Record.SymlinkTarget) — no delta-dir content file is ever created
// for a symlink write, so there is nothing to freeze or open.
type dirtySymlink struct {
	rec store.Record
}

func (l *dirtySymlink) Name() string       { return l.rec.Name }
func (l *dirtySymlink) Size() int64        { return int64(len(l.rec.SymlinkTarget)) }
func (l *dirtySymlink) ModTime() time.Time { return l.rec.EffectiveModTime() }
func (l *dirtySymlink) IsDir() bool        { return false }
func (l *dirtySymlink) Sys() any           { return nil }
func (l *dirtySymlink) Mode() os.FileMode {
	m := os.FileMode(0o777)
	if l.rec.Mode != 0 {
		m = os.FileMode(l.rec.Mode)
	}

	return m | os.ModeSymlink
}
func (l *dirtySymlink) Owner() fs.OwnerInfo { return fs.OwnerInfo{} }
func (l *dirtySymlink) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return recordAttributes(l.rec, opts)
}
func (l *dirtySymlink) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (l *dirtySymlink) LocalFilesystemPath() string { return "" }
func (l *dirtySymlink) Close()                      {}

func (l *dirtySymlink) Readlink(_ context.Context) (string, error) {
	return l.rec.SymlinkTarget, nil
}

func (l *dirtySymlink) Resolve(_ context.Context) (fs.Entry, error) {
	return nil, errors.Errorf("cannot resolve unsnapshotted symlink %q", l.rec.Name)
}

var _ fs.Symlink = (*dirtySymlink)(nil)

// overlayDir is a directory with modifications beneath it: the uploader
// recurses into it, seeing base children merged with store overrides.
type overlayDir struct {
	ov     *overlay
	rec    store.Record
	baseDE *snapshot.DirEntry // nil for locally created directories
}

func (d *overlayDir) Name() string { return d.rec.Name }
func (d *overlayDir) Size() int64  { return 0 }
func (d *overlayDir) IsDir() bool  { return true }
func (d *overlayDir) Sys() any     { return nil }

func (d *overlayDir) Mode() os.FileMode {
	if m := d.rec.EffectiveMode(); m != 0 {
		return os.FileMode(m) | os.ModeDir
	}

	return 0o755 | os.ModeDir
}

func (d *overlayDir) ModTime() time.Time {
	if d.baseDE != nil {
		return d.baseDE.ModTime.ToTime()
	}

	return d.rec.EffectiveModTime()
}

func (d *overlayDir) Owner() fs.OwnerInfo {
	if d.baseDE != nil {
		return fs.OwnerInfo{UserID: d.baseDE.UserID, GroupID: d.baseDE.GroupID}
	}

	return fs.OwnerInfo{}
}

func (d *overlayDir) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return recordAttributes(d.rec, opts)
}

func (d *overlayDir) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (d *overlayDir) LocalFilesystemPath() string { return "" }
func (d *overlayDir) Close()                      {}

func (d *overlayDir) DirEntryOrNil(_ context.Context) (*snapshot.DirEntry, error) {
	return nil, nil // modified beneath: force the uploader to recurse
}

func (d *overlayDir) SupportsMultipleIterations() bool { return true }

func (d *overlayDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	return fs.IterateEntriesAndFindChild(ctx, d, name) //nolint:wrapcheck
}

func (d *overlayDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	entries, err := d.buildEntries(ctx)
	if err != nil {
		return nil, err
	}

	return fs.StaticIterator(entries, nil), nil
}

func (d *overlayDir) buildEntries(ctx context.Context) ([]fs.Entry, error) {
	overridden := map[string]bool{} // names served from the store
	tombstoned := d.ov.st.TombstonesUnder(d.rec.ID)

	var entries []fs.Entry

	// store children (registered, dirty, created, renamed-in)
	for _, rec := range d.ov.st.ChildrenOf(d.rec.ID) {
		if d.ov.held[rec.ID] {
			// Held at its last committed version (prompts/181): not
			// overridden, so the base listing below supplies that entry, or
			// nothing for an item never committed.
			continue
		}

		if rec.ParkedFrom != "" {
			// Parked under a temporary name until its own rename arrives
			// (prompts/158, decision 23): not in snapshots. Its temporary
			// name is in no base listing, so nothing else needs masking.
			continue
		}

		overridden[rec.Name] = true

		e, err := d.ov.entryForRecord(rec)
		if err != nil {
			return nil, err
		}

		entries = append(entries, e)
	}

	// base children not overridden or tombstoned
	if d.baseDE != nil {
		baseJSON, err := EncodeDirEntry(d.baseDE)
		if err != nil {
			return nil, err
		}

		children, err := readDirWith(ctx, d.ov.rep, baseJSON)
		if err != nil {
			return nil, err
		}

		for _, childJSON := range children {
			de, err := DecodeDirEntry(childJSON)
			if err != nil {
				return nil, err
			}

			if overridden[de.Name] || tombstoned[de.Name] {
				continue
			}

			entries = append(entries, d.ov.entryForBase(de))
		}
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	return entries, nil
}

// entryForBase wraps an untouched base child.
func (ov *overlay) entryForBase(de *snapshot.DirEntry) fs.Entry {
	switch de.Type {
	case snapshot.EntryTypeDirectory:
		return &cleanDir{deBacked{de}, ov}
	case snapshot.EntryTypeSymlink:
		return &cleanSymlink{deBacked{de}, ov}
	default:
		return &cleanFile{deBacked{de}, ov}
	}
}

// entryForRecord wraps a store record (which may still be clean, e.g. merely
// registered during enumeration).
func (ov *overlay) entryForRecord(rec store.Record) (fs.Entry, error) {
	if rec.Type == string(snapshot.EntryTypeDirectory) {
		var baseDE *snapshot.DirEntry

		if rec.Base != nil {
			de, err := DecodeDirEntry(rec.Base)
			if err != nil {
				return nil, err
			}

			de.Name = rec.Name // renames adjust the presented name
			de = withLocalMetadata(rec, de)

			if !ov.dirtyDirs[rec.ID] {
				return &cleanDir{deBacked{de}, ov}, nil
			}

			baseDE = de
		}

		return &overlayDir{ov: ov, rec: rec, baseDE: baseDE}, nil
	}

	if rec.Type == string(snapshot.EntryTypeSymlink) {
		if rec.Base == nil {
			// Locally created, not yet snapshotted: served straight from the
			// record's stored target, not a delta-dir file (symlinks never get
			// one — see dirtySymlink and Store.CreateSymlink).
			return &dirtySymlink{rec: rec}, nil
		}

		de, err := DecodeDirEntry(rec.Base)
		if err != nil {
			return nil, err
		}

		de.Name = rec.Name

		return &cleanSymlink{deBacked{withLocalMetadata(rec, de)}, ov}, nil
	}

	if rec.Dirty {
		path := filepath.Join(ov.st.DeltaDir(), rec.ContentFile)

		// Serve the frozen content (and its matching metadata) rather than the
		// live delta file, which a concurrent edit may have already replaced.
		if fz, ok := ov.frozen[rec.ID]; ok {
			path = fz.path
			rec.Size = fz.size
			rec.ModTime = fz.mtime
			rec.MetaModTime = time.Time{} // fz.mtime is the effective one

			if fz.mode != 0 {
				rec.Mode = fz.mode
			}
		}

		return &dirtyFile{rec: rec, path: path, ov: ov}, nil
	}

	if rec.Base == nil {
		return nil, errors.Errorf("record %q has neither base nor content", rec.ID)
	}

	de, err := DecodeDirEntry(rec.Base)
	if err != nil {
		return nil, err
	}

	de.Name = rec.Name

	return &cleanFile{deBacked{withLocalMetadata(rec, de)}, ov}, nil
}

var (
	_ fs.Directory              = (*overlayDir)(nil)
	_ snapshot.HasDirEntryOrNil = (*overlayDir)(nil)
)

// ---------------------------------------------------- subpath splice (091)

// splicedDir represents a directory identical to base except that its
// child named childName is replaced by replacement — prompts/091's Task 4
// shallow-placeholder mechanism, grafting a subpath-scoped domain's own
// freshly built overlay subtree back into the shared lineage's *current*
// tree at commit time, without touching any other child. Every other child
// of base is served as an unmodified clean placeholder (entryForBase),
// read lazily from the repo only if the uploader ever actually needs to
// recurse into it — which kopia's own short-circuit means it never does
// for an untouched subtree (cleanDir/cleanFile/cleanSymlink all implement
// HasDirEntryOrNil).
type splicedDir struct {
	ov          *overlay
	base        *snapshot.DirEntry // the directory being patched, from the shared lineage's current manifest
	childName   string
	replacement fs.Entry
}

func (d *splicedDir) Name() string       { return d.base.Name }
func (d *splicedDir) Size() int64        { return 0 }
func (d *splicedDir) ModTime() time.Time { return d.base.ModTime.ToTime() }
func (d *splicedDir) IsDir() bool        { return true }
func (d *splicedDir) Sys() any           { return nil }

func (d *splicedDir) Mode() os.FileMode {
	return os.FileMode(d.base.Permissions) | os.ModeDir //nolint:gosec
}

func (d *splicedDir) Owner() fs.OwnerInfo {
	return fs.OwnerInfo{UserID: d.base.UserID, GroupID: d.base.GroupID}
}

func (d *splicedDir) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return d.base.Attributes.Filtered(opts), nil
}

func (d *splicedDir) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (d *splicedDir) LocalFilesystemPath() string { return "" }
func (d *splicedDir) Close()                      {}

// DirEntryOrNil always forces the uploader to recurse: this directory's
// content genuinely differs from base's own stored DirEntry (one child is
// replaced), so base's ObjectID must never be reused verbatim for it.
func (d *splicedDir) DirEntryOrNil(_ context.Context) (*snapshot.DirEntry, error) {
	return nil, nil
}

func (d *splicedDir) SupportsMultipleIterations() bool { return true }

func (d *splicedDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	return fs.IterateEntriesAndFindChild(ctx, d, name) //nolint:wrapcheck
}

func (d *splicedDir) Iterate(ctx context.Context) (fs.DirectoryIterator, error) {
	baseJSON, err := EncodeDirEntry(d.base)
	if err != nil {
		return nil, err
	}

	children, err := readDirWith(ctx, d.ov.rep, baseJSON)
	if err != nil {
		return nil, err
	}

	entries := make([]fs.Entry, 0, len(children)+1)
	replaced := false

	for _, childJSON := range children {
		de, derr := DecodeDirEntry(childJSON)
		if derr != nil {
			return nil, derr
		}

		if de.Name == d.childName {
			entries = append(entries, d.replacement)
			replaced = true

			continue
		}

		entries = append(entries, d.ov.entryForBase(de))
	}

	if !replaced {
		// The subpath's leaf didn't exist yet under base — the very first
		// snapshot introducing this path. Still correct: the replacement
		// is simply a new child rather than a swapped one.
		entries = append(entries, d.replacement)
	}

	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	return fs.StaticIterator(entries, nil), nil
}

var (
	_ fs.Directory              = (*splicedDir)(nil)
	_ snapshot.HasDirEntryOrNil = (*splicedDir)(nil)
)

// buildSpliceRoot grafts overlayRoot (a subpath-scoped domain's own freshly
// built overlay tree, from BuildOverlay) back into currentRootJSON — the
// shared lineage's current latest manifest's root — at the position named
// by subpath (a slash-separated relative path, no leading slash), so the
// resulting tree the uploader walks is once again a complete, correct
// whole-source tree.
func buildSpliceRoot(ctx context.Context, ov *overlay, currentRootJSON []byte, subpath string, overlayRoot fs.Directory) (fs.Directory, error) {
	segs := strings.Split(strings.Trim(subpath, "/"), "/")
	if len(segs) == 0 || segs[0] == "" {
		return nil, errors.New("buildSpliceRoot needs a non-empty subpath")
	}

	return spliceLevel(ctx, ov, currentRootJSON, segs, overlayRoot)
}

// spliceLevel recursively wraps each ancestor of subpath (from dirJSON down
// to, but not including, overlayRoot's own level) in a splicedDir, so only
// the single chain of directories actually on the path to subpath is ever
// patched — every sibling subtree at every level is left as an untouched,
// lazily-resolved clean placeholder.
func spliceLevel(ctx context.Context, ov *overlay, dirJSON []byte, segs []string, replacement fs.Entry) (*splicedDir, error) {
	de, err := DecodeDirEntry(dirJSON)
	if err != nil {
		return nil, err
	}

	if len(segs) == 1 {
		return &splicedDir{ov: ov, base: de, childName: segs[0], replacement: replacement}, nil
	}

	children, err := readDirWith(ctx, ov.rep, dirJSON)
	if err != nil {
		return nil, err
	}

	childJSON, found, err := childNamed(children, segs[0])
	if err != nil {
		return nil, err
	}

	if !found {
		return nil, errors.Errorf("path segment %q not found while splicing", segs[0])
	}

	inner, err := spliceLevel(ctx, ov, childJSON, segs[1:], replacement)
	if err != nil {
		return nil, err
	}

	return &splicedDir{ov: ov, base: de, childName: segs[0], replacement: inner}, nil
}
