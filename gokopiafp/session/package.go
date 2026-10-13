package session

// Packages (prompts/074, 2026-10-14). fileproviderd treats a bundle
// directory it decided is a package (seen live: an old-style `.nib`
// written by `git clone`) as ONE document-like item: createItem /
// modifyItem arrive once for the bundle with a contents URL that is a
// directory, and the bundle's children are never created, enumerated or
// fetched individually. The store keeps the bundle as an ordinary directory
// tree (so snapshots stay browsable kopia directories) with
// Record.PackageType set on its root; the code here imports a bundle into
// that tree, replaces it on modify, writes it back out for fetchContents,
// and keeps its descendants out of the working-set change feed.

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/kopia/kopia/snapshot"
	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// defaultPackageType is used when the caller did not say which UTType the
// package has.
const defaultPackageType = "com.apple.package"

// createPackage creates directory name under parentID as a package and
// imports the bundle at srcDir into it. All or nothing: if the import fails
// part-way the new directory is removed again, so a retried create starts
// from a clean slate instead of colliding with a half-imported leftover —
// the leftover empty directory is what turned the 2026-10-14 itemKindMismatch
// into an endless already-exists loop.
func (s *Session) createPackage(parentID, name, packageType, srcDir string, mode os.FileMode, modTime time.Time) (string, error) {
	id, err := s.st.CreateDir(parentID, name, mode, modTime)
	if err != nil {
		return "", err
	}

	if err := s.importTree(id, srcDir); err != nil {
		if derr := s.st.Delete(id, true); derr != nil {
			log.Printf("[%s] package create rollback failed: id=%q: %v", tag, id, derr)
		}

		return "", errors.Wrapf(err, "importing package %q", name)
	}

	if err := s.st.MarkPackage(id, orDefaultPackageType(packageType), modTime); err != nil {
		return "", err
	}

	return id, nil
}

// replacePackageContents makes package itemID's tree match the bundle at
// srcDir: every current child is deleted (tombstoned where base-backed) and
// the bundle re-imported. kopia deduplicates unchanged content at the next
// snapshot, so wholesale replacement costs no re-upload of unchanged bytes.
func (s *Session) replacePackageContents(ctx context.Context, itemID, packageType, srcDir string, modTime time.Time) error {
	rec, ok := s.st.Get(itemID)
	if !ok || rec.Tombstone {
		return errors.Errorf("unknown item %q", itemID)
	}

	if err := s.registerBaseChildren(ctx, rec); err != nil {
		return err
	}

	for _, kid := range s.st.ChildrenOf(itemID) {
		if err := s.st.Delete(kid.ID, true); err != nil {
			return errors.Wrapf(err, "clearing %q", kid.Name)
		}
	}

	if err := s.importTree(itemID, srcDir); err != nil {
		return err
	}

	if packageType == "" {
		packageType = rec.PackageType
	}

	return s.st.MarkPackage(itemID, orDefaultPackageType(packageType), modTime)
}

func isDirPath(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func orDefaultPackageType(t string) string {
	if t == "" {
		return defaultPackageType
	}

	return t
}

// importTree creates every entry under srcDir as a child of parentID,
// recursively. Entries that are neither files, directories nor symlinks
// (sockets, fifos) have no kopia equivalent worth keeping and are skipped.
func (s *Session) importTree(parentID, srcDir string) error {
	entries, err := os.ReadDir(srcDir)
	if err != nil {
		return errors.Wrap(err, "reading package directory")
	}

	for _, e := range entries {
		p := filepath.Join(srcDir, e.Name())

		info, err := os.Lstat(p)
		if err != nil {
			return errors.Wrapf(err, "stat %q", p)
		}

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return errors.Wrapf(err, "readlink %q", p)
			}

			if _, err := s.st.CreateSymlink(parentID, e.Name(), target, info.ModTime()); err != nil {
				return err
			}

		case info.IsDir():
			id, err := s.st.CreateDir(parentID, e.Name(), info.Mode().Perm(), info.ModTime())
			if err != nil {
				return err
			}

			if err := s.importTree(id, p); err != nil {
				return err
			}

		case info.Mode().IsRegular():
			f, err := os.Open(p)
			if err != nil {
				return errors.Wrapf(err, "opening %q", p)
			}

			_, err = s.st.CreateFile(parentID, e.Name(), f, info.Mode().Perm(), info.ModTime())

			f.Close() //nolint:errcheck

			if err != nil {
				return err
			}

		default:
			log.Printf("[%s] package import: skipping %q (mode %v)", tag, p, info.Mode())
		}
	}

	return nil
}

// registerBaseChildren makes sure every base-snapshot child of directory rec
// has a store record, so ChildrenOf lists the directory completely. Same
// registration dir.enumerate does, including its EnumeratedObjectID cache.
func (s *Session) registerBaseChildren(ctx context.Context, rec store.Record) error {
	if rec.Base == nil {
		return nil
	}

	baseDE, err := gokopiafp.DecodeDirEntry(rec.Base)
	if err != nil {
		return errors.Wrap(err, "decoding base directory")
	}

	objID := baseDE.ObjectID.String()
	if objID != "" && rec.EnumeratedObjectID == objID {
		return nil
	}

	children, err := s.repo.ReadDir(ctx, rec.Base)
	if err != nil {
		return errors.Wrap(err, "reading base directory")
	}

	known := map[string]bool{}
	for _, kid := range s.st.ChildrenOf(rec.ID) {
		known[kid.Name] = true
	}

	tombstoned := s.st.TombstonesUnder(rec.ID)

	for _, childJSON := range children {
		de, err := gokopiafp.DecodeDirEntry(childJSON)
		if err != nil {
			return errors.Wrap(err, "decoding base child")
		}

		if known[de.Name] || tombstoned[de.Name] {
			continue
		}

		if _, err := s.st.Register(rec.ID, childJSON); err != nil {
			return errors.Wrapf(err, "registering %q", de.Name)
		}
	}

	return s.st.MarkEnumerated(rec.ID, objID)
}

// materializeTree writes directory itemID's whole subtree into destDir
// (created if missing) — fetchContents for a package.
func (s *Session) materializeTree(ctx context.Context, itemID, destDir string) error {
	rec, ok := s.st.Get(itemID)
	if !ok || rec.Tombstone {
		return errors.Errorf("unknown item %q", itemID)
	}

	if rec.Type != string(snapshot.EntryTypeDirectory) {
		return errors.Errorf("item %q is not a directory", itemID)
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return errors.Wrap(err, "creating destination")
	}

	if err := s.registerBaseChildren(ctx, rec); err != nil {
		return err
	}

	for _, kid := range s.st.ChildrenOf(itemID) {
		if kid.Tombstone {
			continue
		}

		it := s.itemFromRecordLive(ctx, kid)
		p := filepath.Join(destDir, kid.Name)

		switch kid.Type {
		case string(snapshot.EntryTypeDirectory):
			if err := s.materializeTree(ctx, kid.ID, p); err != nil {
				return err
			}

		case string(snapshot.EntryTypeSymlink):
			if err := os.Symlink(it.SymlinkTarget, p); err != nil {
				return errors.Wrapf(err, "symlink %q", p)
			}

			continue // Chtimes would follow the link

		case string(snapshot.EntryTypeFile):
			if err := s.materializeFile(&kid, p); err != nil {
				return err
			}

		default:
			continue
		}

		if err := os.Chtimes(p, it.ModTime, it.ModTime); err != nil {
			return errors.Wrapf(err, "setting times on %q", p)
		}
	}

	return nil
}

func (s *Session) materializeFile(rec *store.Record, path string) error {
	mode := os.FileMode(0o644)
	if rec.Mode != 0 {
		mode = os.FileMode(rec.Mode).Perm()
	} else if de, err := gokopiafp.DecodeDirEntry(rec.Base); rec.Base != nil && err == nil {
		mode = os.FileMode(de.Permissions).Perm()
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return errors.Wrapf(err, "creating %q", path)
	}

	buf := make([]byte, 1<<20)

	for off := int64(0); ; {
		n := s.readContent(rec, off, buf)
		if n < 0 {
			f.Close() //nolint:errcheck
			return errors.Errorf("reading %q: code %d", rec.Name, n)
		}

		if n == 0 {
			break
		}

		if _, err := f.Write(buf[:n]); err != nil {
			f.Close() //nolint:errcheck
			return errors.Wrapf(err, "writing %q", path)
		}

		off += n
	}

	return f.Close()
}

// packageRootOf returns the ID of the package that itemID lies inside, if
// any. Walks the parent chain; packages are rare and shallow so no cache.
func (s *Session) packageRootOf(itemID string) (string, bool) {
	for id := itemID; id != "" && id != store.RootID; {
		rec, ok := s.st.Get(id)
		if !ok {
			return "", false
		}

		if rec.ID != itemID && rec.PackageType != "" {
			return rec.ID, true
		}

		id = rec.ParentID
	}

	return "", false
}

func (s *Session) opPackageMaterialize(ctx context.Context, args json.RawMessage) []byte {
	var a struct {
		ItemID   string `json:"itemID"`
		DestPath string `json:"destPath"`
	}

	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" || a.DestPath == "" {
		return errResponse(CodeInvalidRequest, "package.materialize needs itemID, destPath")
	}

	if err := s.materializeTree(ctx, a.ItemID, a.DestPath); err != nil {
		log.Printf("[%s] package.materialize failed: id=%q: %v", tag, a.ItemID, err)
		return errResponse(CodeOpFailed, "materializing package: %v", err)
	}

	rec, _ := s.st.Get(a.ItemID)

	return okResponse(map[string]any{"item": s.itemFromRecordLive(ctx, rec)})
}
