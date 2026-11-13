package gokopiafp

import (
	"context"
	"strings"
	"sync/atomic"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
)

// ResolvePath descends from source's latest snapshot root through path (a
// slash-separated path relative to the source root, no leading slash),
// returning the placeholder-compatible DirEntry JSON of the directory at
// that path. An empty path returns the source's own root. Used by the
// subpath picker (prompts/091) to browse a source before any domain/session
// exists, and by session hydrate to root a subpath-scoped domain.
func (r *Repo) ResolvePath(ctx context.Context, source, path string) ([]byte, error) {
	info, err := r.LatestSnapshot(ctx, source)
	if err != nil {
		return nil, err
	}

	return r.DescendPath(ctx, info.RootEntry, path)
}

// DescendPath descends from an already-resolved root DirEntry JSON (e.g. a
// specific manifest's root, not necessarily the latest — session.go's
// opRepoOpen uses this against a pinned historical manifest's root too, for
// a subpath-scoped pinned/restore domain) through path, one segment at a
// time via ReadDir against the read handle. Exported for session.go's
// hydrate path (prompts/091).
func (r *Repo) DescendPath(ctx context.Context, rootJSON []byte, path string) ([]byte, error) {
	return DescendVia(ctx, r, rootJSON, path)
}

// ErrPathNotFound: a path segment is not in the tree being descended. The
// listing succeeded, so this is the tree's content, not an I/O failure
// (prompts/142: a subpath domain's slice deleted from the source).
var ErrPathNotFound = errors.New("path not found")

// DirLister is the single directory-listing capability path descent needs;
// *Repo and session's repoBackend both satisfy it.
type DirLister interface {
	ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error)
}

// DescendVia descends from rootJSON through path (slash-separated, relative,
// "" returns rootJSON itself) using any DirLister. session.rebaseToLatest
// uses it to re-root a subpath domain onto each new manifest's slice rather
// than the manifest's whole-source root (prompts/092: rebasing onto the full
// root nested the source inside the slice).
func DescendVia(ctx context.Context, dl DirLister, rootJSON []byte, path string) ([]byte, error) {
	cur := rootJSON

	path = strings.Trim(path, "/")
	if path == "" {
		return cur, nil
	}

	for _, seg := range strings.Split(path, "/") {
		children, err := dl.ReadDir(ctx, cur)
		if err != nil {
			return nil, err
		}

		next, found, err := childNamed(children, seg)
		if err != nil {
			return nil, err
		}

		if !found {
			return nil, errors.Wrapf(ErrPathNotFound, "path segment %q", seg)
		}

		cur = next
	}

	return cur, nil
}

// descendPathWith is DescendPath against a specific handle — used by
// CreateSnapshot's post-upload commit step (createsnapshot.go) to resolve a
// subpath within the just-uploaded manifest through the upload handle,
// which already has the new content, mirroring readDirWith's read/upload
// split.
func descendPathWith(ctx context.Context, rep repo.Repository, rootJSON []byte, path string) ([]byte, error) {
	cur := rootJSON

	path = strings.Trim(path, "/")
	if path == "" {
		return cur, nil
	}

	for _, seg := range strings.Split(path, "/") {
		children, err := readDirWith(ctx, rep, cur)
		if err != nil {
			return nil, err
		}

		next, found, err := childNamed(children, seg)
		if err != nil {
			return nil, err
		}

		if !found {
			return nil, errors.Errorf("path segment %q not found", seg)
		}

		cur = next
	}

	return cur, nil
}

// childNamed returns the child DirEntry JSON whose Name matches seg.
func childNamed(children [][]byte, seg string) (found []byte, ok bool, err error) {
	for _, childJSON := range children {
		de, derr := DecodeDirEntry(childJSON)
		if derr != nil {
			return nil, false, derr
		}

		if de.Name == seg {
			return childJSON, true, nil
		}
	}

	return nil, false, nil
}

// ListDirChildren lists the immediate subdirectories of path within
// source's latest snapshot, without needing an open Session/Store — the
// subpath picker's (prompts/091) browsing primitive, used before a domain
// for the chosen subpath exists. Directories only, since the picker is
// choosing a mount root, not a file.
func (r *Repo) ListDirChildren(ctx context.Context, source, path string) ([][]byte, error) {
	dirJSON, err := r.ResolvePath(ctx, source, path)
	if err != nil {
		return nil, err
	}

	children, err := r.ReadDir(ctx, dirJSON)
	if err != nil {
		return nil, err
	}

	dirs := make([][]byte, 0, len(children))

	for _, childJSON := range children {
		de, derr := DecodeDirEntry(childJSON)
		if derr != nil {
			return nil, derr
		}

		if de.Type == snapshot.EntryTypeDirectory {
			dirs = append(dirs, childJSON)
		}
	}

	return dirs, nil
}

// skipNestedCheck disables the nested-copy invariant. Test-only escape
// hatch: building a corrupt fixture requires committing one.
var skipNestedCheck atomic.Bool

// SetSkipNestedCheckForTest disables the nested-copy invariant until the
// returned restore func is called.
func SetSkipNestedCheckForTest() (restore func()) {
	skipNestedCheck.Store(true)

	return func() { skipNestedCheck.Store(false) }
}

// CheckSliceRootNotWholeSource is the commit-time invariant (prompts/092):
// a subpath slice's store root must never be the WHOLE source's root object.
// That is exactly the pre-092 rebase bug (the slice re-rooted onto the full
// manifest root), and committing it splices the entire source in at
// /<subpath>, nesting the source inside itself.
//
// It compares object identity — the slice root's ObjectID against the root of
// the manifest the store is based on — not names or contents, so a slice that
// merely contains clutter (even a leftover nested copy from earlier damage)
// is unaffected: mounting and committing it stays legal. Returns nil for a
// full-source domain (empty subpath) or a store with no base manifest.
func CheckSliceRootNotWholeSource(ctx context.Context, ml ManifestLoader, baseManifestID string, sliceRootJSON []byte, subpath string) error {
	if subpath == "" || baseManifestID == "" || skipNestedCheck.Load() {
		return nil
	}

	base, err := ml.LoadManifestInfo(ctx, baseManifestID)
	if err != nil {
		return err
	}

	baseRoot, err := DecodeDirEntry(base.RootEntry)
	if err != nil {
		return err
	}

	sliceRoot, err := DecodeDirEntry(sliceRootJSON)
	if err != nil {
		return err
	}

	if sliceRoot.ObjectID == baseRoot.ObjectID {
		return errors.Errorf("slice %q root is the whole source's root object (manifest %s): refusing to commit, it would nest the source inside itself", subpath, baseManifestID)
	}

	return nil
}
