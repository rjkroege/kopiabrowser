package gokopiafp

// merge3: the three-way merge of kopia trees that stage 2 of prompts/126
// uses when another client saved a manifest while our commit uploaded. B is
// the latest our commit rebased onto, T the other client's manifest, O ours.
// It reads only directories whose ObjectIDs differ, so it costs the size of
// the changes. The rules (design in prompts/126, "Stage 2") mirror the
// stage 1 rebase rules in rebase.go.

import (
	"bytes"
	"context"
	"os"
	"path"
	"sort"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/snapshot"
)

// merger is one merge3 call's state.
type merger struct {
	ctx       context.Context
	r         DirLister
	ov        *overlay // for entryForBase: entries taken whole
	conflicts []string // paths where both sides changed content (ours kept) or a delete met a change
}

// merge3 merges the trees rooted at bJSON (base), tJSON (theirs) and oJSON
// (ours) and returns the merged root, which the uploader can walk, and the
// paths it recorded as conflicts.
func merge3(ctx context.Context, r DirLister, ov *overlay, bJSON, tJSON, oJSON []byte) (fs.Directory, []string, error) {
	var b, t, o *snapshot.DirEntry

	for _, p := range []struct {
		dst  **snapshot.DirEntry
		data []byte
	}{{&b, bJSON}, {&t, tJSON}, {&o, oJSON}} {
		de, err := DecodeDirEntry(p.data)
		if err != nil {
			return nil, nil, err
		}

		*p.dst = de
	}

	m := &merger{ctx: ctx, r: r, ov: ov}

	e, err := m.entry("", b, t, o)
	if err != nil {
		return nil, nil, err
	}

	d, ok := e.(fs.Directory)
	if !ok || e == nil {
		return nil, nil, errors.New("merge3: the merged root is not a directory")
	}

	return d, m.conflicts, nil
}

// entry merges one name. b, t, o are its entries in each tree, nil where
// absent. A nil result means the name is absent from the merge.
func (m *merger) entry(p string, b, t, o *snapshot.DirEntry) (fs.Entry, error) {
	switch {
	case sameEntry(o, b): // we didn't touch it: theirs (incl. their delete)
		return m.whole(t), nil
	case sameEntry(t, b): // they didn't: ours (incl. our delete)
		return m.whole(o), nil
	case sameEntry(t, o):
		return m.whole(o), nil
	case o == nil: // we deleted; they changed it (decision 3)
		m.conflicts = append(m.conflicts, p)

		if isDirEntry(b) && isDirEntry(t) {
			return m.onlyChanged(p, b, t)
		}

		return m.whole(t), nil
	case t == nil: // they deleted; we changed it (decision 2)
		if b != nil && b.ObjectID == o.ObjectID {
			return nil, nil // our change was metadata only: it gives way
		}

		m.conflicts = append(m.conflicts, p)

		if isDirEntry(b) && isDirEntry(o) {
			return m.onlyChanged(p, b, o)
		}

		return m.whole(o), nil
	}

	// Both present, both changed.
	if b != nil && o.ObjectID == b.ObjectID {
		return m.whole(t), nil // ours is metadata only
	}

	if b != nil && t.ObjectID == b.ObjectID {
		return m.whole(o), nil // theirs is metadata only
	}

	if isDirEntry(t) && isDirEntry(o) {
		if !isDirEntry(b) {
			b = nil
		}

		return m.dir(p, b, t, o)
	}

	m.conflicts = append(m.conflicts, p) // content on both sides: ours (decision 1)

	return m.whole(o), nil
}

// dir merges three directories (b may be nil) child by child.
func (m *merger) dir(p string, b, t, o *snapshot.DirEntry) (fs.Entry, error) {
	bKids, err := m.children(b)
	if err != nil {
		return nil, err
	}

	tKids, err := m.children(t)
	if err != nil {
		return nil, err
	}

	oKids, err := m.children(o)
	if err != nil {
		return nil, err
	}

	names := map[string]bool{}
	for _, kids := range []map[string]*snapshot.DirEntry{bKids, tKids, oKids} {
		for n := range kids {
			names[n] = true
		}
	}

	var entries []fs.Entry

	for n := range names {
		e, err := m.entry(path.Join(p, n), bKids[n], tKids[n], oKids[n])
		if err != nil {
			return nil, err
		}

		if e != nil {
			entries = append(entries, e)
		}
	}

	return newMergedDir(o, entries), nil
}

// onlyChanged is directory x holding only what x added or changed in
// content against b, recursively (decisions 2 and 3); nil when that is
// nothing.
func (m *merger) onlyChanged(p string, b, x *snapshot.DirEntry) (fs.Entry, error) {
	bKids, err := m.children(b)
	if err != nil {
		return nil, err
	}

	xKids, err := m.children(x)
	if err != nil {
		return nil, err
	}

	var entries []fs.Entry

	for n, xk := range xKids {
		bk := bKids[n]
		if bk != nil && bk.ObjectID == xk.ObjectID {
			continue
		}

		if isDirEntry(bk) && isDirEntry(xk) {
			sub, err := m.onlyChanged(path.Join(p, n), bk, xk)
			if err != nil {
				return nil, err
			}

			if sub != nil {
				entries = append(entries, sub)
			}

			continue
		}

		entries = append(entries, m.whole(xk))
	}

	if len(entries) == 0 {
		return nil, nil
	}

	return newMergedDir(x, entries), nil
}

// whole is de taken as it is: the uploader reuses its object. nil for nil.
func (m *merger) whole(de *snapshot.DirEntry) fs.Entry {
	if de == nil {
		return nil
	}

	return m.ov.entryForBase(de)
}

func (m *merger) children(de *snapshot.DirEntry) (map[string]*snapshot.DirEntry, error) {
	out := map[string]*snapshot.DirEntry{}

	if de == nil {
		return out, nil
	}

	data, err := EncodeDirEntry(de)
	if err != nil {
		return nil, err
	}

	kids, err := m.r.ReadDir(m.ctx, data)
	if err != nil {
		return nil, err
	}

	for _, k := range kids {
		kd, err := DecodeDirEntry(k)
		if err != nil {
			return nil, err
		}

		out[kd.Name] = kd
	}

	return out, nil
}

func isDirEntry(de *snapshot.DirEntry) bool {
	return de != nil && de.Type == snapshot.EntryTypeDirectory
}

// sameEntry reports whether a and b are the same entry, content and
// metadata, or both absent.
func sameEntry(a, b *snapshot.DirEntry) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}

	if a.ObjectID != b.ObjectID {
		return false
	}

	ea, err1 := EncodeDirEntry(a)
	eb, err2 := EncodeDirEntry(b)

	return err1 == nil && err2 == nil && bytes.Equal(ea, eb)
}

// mergedDir is a directory whose children merge3 chose: each either taken
// whole or itself merged. Its own metadata is meta's.
type mergedDir struct {
	meta    *snapshot.DirEntry
	entries []fs.Entry
}

func newMergedDir(meta *snapshot.DirEntry, entries []fs.Entry) *mergedDir {
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })

	return &mergedDir{meta: meta, entries: entries}
}

func (d *mergedDir) Name() string       { return d.meta.Name }
func (d *mergedDir) Size() int64        { return 0 }
func (d *mergedDir) ModTime() time.Time { return d.meta.ModTime.ToTime() }
func (d *mergedDir) IsDir() bool        { return true }
func (d *mergedDir) Sys() any           { return nil }

func (d *mergedDir) Mode() os.FileMode {
	return os.FileMode(d.meta.Permissions) | os.ModeDir //nolint:gosec
}

func (d *mergedDir) Owner() fs.OwnerInfo {
	return fs.OwnerInfo{UserID: d.meta.UserID, GroupID: d.meta.GroupID}
}

func (d *mergedDir) ExtendedAttributes(_ context.Context, opts fs.AttributeOptions) (*fs.ExtendedAttributes, error) {
	return d.meta.Attributes.Filtered(opts), nil
}

func (d *mergedDir) Device() fs.DeviceInfo       { return fs.DeviceInfo{} }
func (d *mergedDir) LocalFilesystemPath() string { return "" }
func (d *mergedDir) Close()                      {}

// DirEntryOrNil forces the uploader to recurse: the merged listing is new.
func (d *mergedDir) DirEntryOrNil(_ context.Context) (*snapshot.DirEntry, error) {
	return nil, nil
}

func (d *mergedDir) SupportsMultipleIterations() bool { return true }

func (d *mergedDir) Child(ctx context.Context, name string) (fs.Entry, error) {
	return fs.IterateEntriesAndFindChild(ctx, d, name) //nolint:wrapcheck
}

func (d *mergedDir) Iterate(_ context.Context) (fs.DirectoryIterator, error) {
	return fs.StaticIterator(append([]fs.Entry(nil), d.entries...), nil), nil
}

var (
	_ fs.Directory              = (*mergedDir)(nil)
	_ snapshot.HasDirEntryOrNil = (*mergedDir)(nil)
)
