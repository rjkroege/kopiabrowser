package session

// Packages (prompts/074, 2026-10-14). fileproviderd treats a bundle
// directory it decided is a package (seen live: an old-style `.nib`
// written by `git clone`) as ONE document-like item: createItem /
// modifyItem arrive once for the bundle with a contents URL that is a
// directory, and the bundle's children are never created, enumerated or
// fetched individually. The store keeps the bundle as an ordinary directory
// tree (so snapshots stay browsable kopia directories) with
// Record.PackageType set on its root.
//
// Entry by entry, a package goes through the same code as any other item:
// importTree creates each entry with createEntry (item.create's store
// side), and package.materialize hands the package's overlay subtree (the
// view a snapshot uploads) to kopia's own restore (Repo.Materialize,
// prompts/113). Only the wrapping is package specific: the whole bundle in
// one call, all-or-nothing create, wholesale replace on modify, the package
// mark, and keeping descendants out of the working-set change feed.

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/kopia/kopia/snapshot"
	"github.com/pkg/errors"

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
	id, err := s.createEntry(parentID, name, string(snapshot.EntryTypeDirectory), "", "", mode, modTime)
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

	if _, err := s.registerBaseChildren(ctx, rec, nil, nil); err != nil {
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

		var typ, target string

		switch {
		case info.Mode()&os.ModeSymlink != 0:
			typ = string(snapshot.EntryTypeSymlink)

			if target, err = os.Readlink(p); err != nil {
				return errors.Wrapf(err, "readlink %q", p)
			}

		case info.IsDir():
			typ = string(snapshot.EntryTypeDirectory)

		case info.Mode().IsRegular():
			typ = string(snapshot.EntryTypeFile)

		default:
			log.Printf("[%s] package import: skipping %q (mode %v)", tag, p, info.Mode())
			continue
		}

		id, err := s.createEntry(parentID, e.Name(), typ, p, target, info.Mode().Perm(), info.ModTime())
		if err != nil {
			return err
		}

		if typ == string(snapshot.EntryTypeDirectory) {
			if err := s.importTree(id, p); err != nil {
				return err
			}
		}
	}

	return nil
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

	rec, ok := s.st.Get(a.ItemID)
	if !ok || rec.Tombstone || rec.Type != string(snapshot.EntryTypeDirectory) {
		return errResponse(CodeNotFound, "no directory item %q", a.ItemID)
	}

	if err := s.repo.Materialize(ctx, s.st, a.ItemID, a.DestPath); err != nil {
		log.Printf("[%s] package.materialize failed: id=%q: %v", tag, a.ItemID, err)
		return errResponse(CodeOpFailed, "materializing package: %v", err)
	}

	return okResponse(map[string]any{"item": s.itemFromRecordLive(ctx, rec)})
}
