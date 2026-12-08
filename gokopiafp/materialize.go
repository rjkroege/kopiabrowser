package gokopiafp

import (
	"context"
	"math"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/fs"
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
	if _, err := restore.Entry(ctx, r.read, cancellableOutput{out}, root, restore.Options{RestoreDirEntryAtDepth: math.MaxInt32}); err != nil {
		return errors.Wrapf(err, "restoring %q", id)
	}

	// PLATFORM-SPECIAL (prompts/118, README "Platform-specific: the
	// quarantine exception"): every file restore just created is free of
	// the sandbox's com.apple.quarantine only because Provider.appex
	// carries the "(allow qtn-user)" sandbox exception together with
	// com.apple.security.files.user-selected.executable (each alone still
	// leaves a tag), which is macOS Developer ID only. Without it (iOS, a store build) each file here is
	// tagged "0086;…;Provider;" and the sandbox refuses removal (EPERM), so
	// stripping it in code doesn't work. Either way the sandbox refuses to
	// write a quarantine, so a stored one inside a package is only a
	// restore warning and doesn't come back.

	// restore wrote the package root's xattrs onto destDir, the package mark
	// among them; it is ours, not the user's (prompts/110).
	if err := unix.Lremovexattr(destDir, store.PackageTypeXattr); err != nil && !errors.Is(err, unix.ENOATTR) {
		return errors.Wrapf(err, "removing %s from %q", store.PackageTypeXattr, destDir)
	}

	return nil
}

// cancellableOutput stops a restore inside a file when ctx ends
// (prompts/190). restore.Entry checks ctx between entries, and kopia's
// blob fetches use it, but a file's copy (iocopy.Copy) runs to its end
// otherwise, and reads served from a cache never look at ctx: a package
// holding one VM disk image kept downloading for hours after its caller
// was gone. Each read of a file's content checks ctx first.
type cancellableOutput struct {
	*restore.FilesystemOutput
}

func (o cancellableOutput) WriteFile(ctx context.Context, relativePath string, f fs.File, progressCb restore.FileWriteProgress) error {
	return o.FilesystemOutput.WriteFile(ctx, relativePath, cancellableFile{File: f}, progressCb) //nolint:wrapcheck
}

// cancellableFile is f whose readers check the ctx Open was given. Every
// other method is f's own, so restore sets the same attributes.
type cancellableFile struct {
	fs.File
}

func (f cancellableFile) Open(ctx context.Context) (fs.Reader, error) {
	r, err := f.File.Open(ctx)
	if err != nil {
		return nil, err //nolint:wrapcheck
	}

	return cancellableReader{Reader: r, ctx: ctx}, nil
}

type cancellableReader struct {
	fs.Reader
	ctx context.Context //nolint:containedctx
}

func (r cancellableReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err //nolint:wrapcheck
	}

	if materializeReadHook != nil {
		materializeReadHook()
	}

	return r.Reader.Read(p) //nolint:wrapcheck
}

// materializeReadHook, if non-nil, runs before each content read of a
// materialize (tests: a slow repository).
var materializeReadHook func()

// SetMaterializeReadHookForTest sets materializeReadHook and returns a
// function that clears it. Tests only.
func SetMaterializeReadHookForTest(hook func()) func() {
	materializeReadHook = hook

	return func() { materializeReadHook = nil }
}
