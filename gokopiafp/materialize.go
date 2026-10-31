package gokopiafp

import (
	"context"
	"io/fs"
	"log"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/pkg/errors"
	"golang.org/x/sys/unix"

	"github.com/kopia/kopia/snapshot/restore"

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

	refused, err := stripSandboxQuarantine(destDir, sandboxQuarantineAgent())
	if err != nil {
		return err
	}

	if refused > 0 {
		// Live 2026-10-31: the sandbox refuses to remove the quarantine it
		// added (EPERM). The tag is harmless to the restore, so keep going.
		log.Printf("[materialize] %s: sandbox kept com.apple.quarantine on %d entries", id, refused)
	}

	return nil
}

// quarantineXattr is the extended attribute Gatekeeper checks.
const quarantineXattr = "com.apple.quarantine"

// stripSandboxQuarantine removes from root and everything under it (never
// following symlinks) a com.apple.quarantine that agent added. It returns
// how many entries refused with EPERM: the sandbox may refuse to remove a
// quarantine it added (seen live 2026-10-31), and that is not fatal.
//
// The sandbox tags every file the sandboxed Provider creates with a
// quarantine naming the Provider as its agent ("0086;…;Provider;", seen
// live 2026-10-30, prompts/115). Package contents restored by Materialize
// are not downloads: they are the user's own files coming back from the
// repository, and the tag would make Gatekeeper treat a materialized .app
// as downloaded. A quarantine the item really had is in its stored xattrs
// (prompts/112); restore writes it over the sandbox's, so its agent is the
// downloading app's and it stays.
func stripSandboxQuarantine(root, agent string) (int, error) {
	refused := 0

	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if quarantineAgent(p) != agent {
			return nil
		}

		err = removeXattrNoFollow(p, quarantineXattr, d.Type()&fs.ModeSymlink != 0)
		if errors.Is(err, unix.EPERM) {
			refused++
			return nil
		}

		return err
	})

	return refused, err
}

// quarantineAgent is the agent field of p's com.apple.quarantine
// ("flags;time;agent;uuid"), or "" when p has none.
func quarantineAgent(p string) string {
	buf := make([]byte, 1024)

	n, err := unix.Lgetxattr(p, quarantineXattr, buf)
	if err != nil {
		return ""
	}

	fields := strings.Split(string(buf[:n]), ";")
	if len(fields) < 3 {
		return ""
	}

	return fields[2]
}

// sandboxQuarantineAgent is the agent name the sandbox writes into the
// quarantine of a file this process creates: the executable's name.
func sandboxQuarantineAgent() string {
	exe, err := os.Executable()
	if err != nil {
		return filepath.Base(os.Args[0])
	}

	return filepath.Base(exe)
}

// removeXattrNoFollow removes xattr name from p itself (never a symlink's
// target). An absent attribute is not an error. A read-only file or
// directory (git writes its objects 0444) refuses the removal with EACCES,
// so its owner-write bit is added for the removal and the mode put back.
func removeXattrNoFollow(p, name string, isSymlink bool) error {
	err := unix.Lremovexattr(p, name)
	if err == nil || errors.Is(err, unix.ENOATTR) {
		return nil
	}

	if isSymlink || !errors.Is(err, unix.EACCES) {
		return errors.Wrapf(err, "removing %s from %q", name, p)
	}

	fi, serr := os.Lstat(p)
	if serr != nil {
		return errors.Wrapf(err, "removing %s from %q", name, p)
	}

	mode := fi.Mode().Perm()
	if cerr := os.Chmod(p, mode|0o200); cerr != nil {
		return errors.Wrapf(err, "removing %s from %q", name, p)
	}

	err = unix.Lremovexattr(p, name)

	if cerr := os.Chmod(p, mode); cerr != nil && err == nil {
		err = cerr
	}

	if err != nil && !errors.Is(err, unix.ENOATTR) {
		return errors.Wrapf(err, "removing %s from %q", name, p)
	}

	return nil
}
