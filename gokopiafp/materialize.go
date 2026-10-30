package gokopiafp

import (
	"context"
	"math"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot/restore"
	"golang.org/x/sys/unix"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// Materialize writes item id's subtree into destDir (created if missing)
// with kopia's restore, from the overlay's merged base + store view — the
// tree a snapshot taken now would hold. fetchContents for a package
// (prompts/074, prompts/113).
func (r *Repo) Materialize(ctx context.Context, st *store.Store, id, destDir string) error {
	root, err := OverlayEntry(r.read, st, id)
	if err != nil {
		return err
	}

	out := &restore.FilesystemOutput{
		TargetPath: destDir,
		// The sandboxed extension cannot chown, and fileproviderd hands
		// back a fresh scratch directory each time.
		SkipOwners: true,
	}

	if err := out.Init(ctx); err != nil {
		return errors.Wrap(err, "initializing restore output")
	}

	// RestoreDirEntryAtDepth bounds the depth restored as real content;
	// anything deeper becomes a kopia shallow placeholder. 0 would restore
	// only the top level, so ask for everything.
	if _, err := restore.Entry(ctx, r.read, out, root, restore.Options{RestoreDirEntryAtDepth: math.MaxInt32}); err != nil {
		return errors.Wrapf(err, "restoring %q", id)
	}

	// restore wrote the package root's xattrs onto destDir, the package mark
	// among them; it is ours, not the user's (prompts/110).
	if err := unix.Lremovexattr(destDir, store.PackageTypeXattr); err != nil && !errors.Is(err, unix.ENOATTR) {
		return errors.Wrapf(err, "removing %s from %q", store.PackageTypeXattr, destDir)
	}

	return nil
}
