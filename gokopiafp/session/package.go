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
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/kopia/kopia/fs"
	"github.com/kopia/kopia/fs/localfs"
	"github.com/kopia/kopia/snapshot"
	"github.com/pkg/errors"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// afterPackageClearedHook, if non-nil, runs in replacePackageContents after
// the old children are gone and before the imported ones move in. Tests
// only.
var afterPackageClearedHook func()

// importEntryHook, if non-nil, runs in importTree before each entry is
// created; an error fails the import there. Tests only (prompts/189).
var importEntryHook func(path string) error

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

	if err := s.markPackage(id, orDefaultPackageType(packageType), srcDir, modTime); err != nil {
		return "", err
	}

	return id, nil
}

// replacePackageContents makes package itemID's tree match the bundle at
// srcDir. All or nothing (prompts/189): the bundle is imported into a
// hidden staging directory inside the package first, and only once that
// has worked are the current children deleted (tombstoned where
// base-backed) and the staged ones moved up. A failed import removes the
// staging tree and leaves the package as it was; before, the children
// were cleared first, and a member that failed to import (EPERM on the
// host, 2026-11-27) left a half-imported package that the next snapshot
// committed. kopia deduplicates unchanged content at the next snapshot, so
// wholesale replacement costs no re-upload of unchanged bytes.
//
// It holds muPackage for writing throughout. Snapshots hold it for
// reading (createSnapshotChecked), so none sees the staging directory or
// a package between clearing and moving in, and neither does
// package.materialize.
func (s *Session) replacePackageContents(ctx context.Context, itemID, packageType, srcDir string, modTime time.Time) error {
	s.muPackage.Lock()
	defer s.muPackage.Unlock()

	rec, ok := s.st.Get(itemID)
	if !ok || rec.Tombstone {
		return errors.Errorf("unknown item %q", itemID)
	}

	if _, err := s.registerBaseChildren(ctx, rec, nil, nil); err != nil {
		return err
	}

	stageID, err := s.st.CreateDir(itemID, s.stagingName(itemID), 0o700, time.Now())
	if err != nil {
		return errors.Wrap(err, "creating the package staging directory")
	}

	if err := s.importTree(stageID, srcDir); err != nil {
		if derr := s.st.Delete(stageID, true); derr != nil {
			log.Printf("[%s] package replace: removing the staging tree of %q failed: %v", tag, itemID, derr)
		}

		return err
	}

	for _, kid := range s.st.ChildrenOf(itemID) {
		if kid.ID == stageID {
			continue
		}

		if err := s.st.Delete(kid.ID, true); err != nil {
			return errors.Wrapf(err, "clearing %q", kid.Name)
		}
	}

	if afterPackageClearedHook != nil {
		afterPackageClearedHook()
	}

	for _, kid := range s.st.ChildrenOf(stageID) {
		if err := s.st.Rename(kid.ID, itemID, kid.Name); err != nil {
			return errors.Wrapf(err, "moving %q into the package", kid.Name)
		}
	}

	if err := s.st.Delete(stageID, false); err != nil {
		return errors.Wrap(err, "removing the package staging directory")
	}

	if packageType == "" {
		packageType = rec.PackageType
	}

	return s.markPackage(itemID, orDefaultPackageType(packageType), srcDir, modTime)
}

// packageStagingPrefix starts the name of the directory a package's new
// tree is imported into before it replaces the old one.
const packageStagingPrefix = ".kopiabrowser-replacing-"

// stagingName is a name for that directory that no child of package
// itemID has.
func (s *Session) stagingName(itemID string) string {
	for i := 0; ; i++ {
		name := fmt.Sprintf("%s%d-%d", packageStagingPrefix, time.Now().UnixNano(), i)
		if _, taken := s.st.ChildID(itemID, name); !taken {
			return name
		}
	}
}

// markPackage gives package root id the bundle root's own xattrs (its
// com.apple.FinderInfo carries the bundle bit) plus store.PackageTypeXattr,
// which carries the mark into the snapshot (prompts/110), and marks it.
func (s *Session) markPackage(id, packageType, srcDir string, modTime time.Time) error {
	x, err := s.importDiskAttributes(id, srcDir)
	if err != nil {
		return err
	}

	x[store.PackageTypeXattr] = []byte(packageType)

	if _, err := s.st.SetMetadata(id, x, true, 0); err != nil {
		return errors.Wrapf(err, "storing xattrs of package %q", id)
	}

	return s.st.MarkPackage(id, packageType, modTime)
}

// importDiskAttributes stores p's BSD flags and birth time on item id when id
// is new (a re-imported package root keeps its Base's), and returns p's
// xattrs for the caller to store (prompts/113).
func (s *Session) importDiskAttributes(id, p string) (map[string][]byte, error) {
	x, a, err := bundleAttributes(p)
	if err != nil {
		return nil, err
	}

	if rec, ok := s.st.Get(id); ok && rec.Base == nil && a != nil {
		if err := s.st.SetDiskAttributes(id, a.BSDFlags, int64(a.BirthTime)); err != nil {
			return nil, errors.Wrapf(err, "storing flags and birth time of %q", p)
		}
	}

	return x, nil
}

// bundleAttributes reads the xattrs, BSD flags and birth time of p (not a
// symlink's target) through kopia's localfs, the same reader its uploader
// uses. fileproviderd's own bookkeeping xattrs (com.apple.fileprovider.*) and
// our private ones are left out: restore would otherwise write them back onto
// a materialized package.
func bundleAttributes(p string) (map[string][]byte, *fs.ExtendedAttributes, error) {
	e, err := localfs.NewEntry(p)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "reading %q", p)
	}

	a, err := fs.ReadExtendedAttributes(context.Background(), e,
		fs.AttributeOptions{Xattrs: fs.XattrsAll, BSDFlags: true, BirthTime: true})
	if err != nil {
		return nil, nil, errors.Wrapf(err, "reading xattrs of %q", p)
	}

	x := map[string][]byte{}

	if a != nil {
		for name, v := range a.Xattrs {
			if !strings.HasPrefix(name, fileProviderXattrPrefix) && !isPrivateXattr(name) {
				x[name] = v
			}
		}
	}

	return x, a, nil
}

const fileProviderXattrPrefix = "com.apple.fileprovider."

// isPrivateXattr reports a KopiaBrowser bookkeeping xattr such as
// store.PackageTypeXattr: kept in snapshots, never shown to fileproviderd,
// never accepted from it.
func isPrivateXattr(name string) bool {
	return strings.HasPrefix(name, "org.liqui.kopiabrowser.")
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

		if importEntryHook != nil {
			if err := importEntryHook(p); err != nil {
				return err
			}
		}

		id, err := s.createEntry(parentID, e.Name(), typ, p, target, info.Mode().Perm(), info.ModTime())
		if err != nil {
			return err
		}

		x, err := s.importDiskAttributes(id, p)
		if err != nil {
			return err
		}

		if len(x) > 0 {
			if _, err := s.st.SetMetadata(id, x, true, 0); err != nil {
				return errors.Wrapf(err, "storing xattrs of %q", p)
			}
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
	// Bounded (prompts/153): Store.Rename refuses cycles, but a store written
	// before it may hold one.
	for id, depth := itemID, 0; id != "" && id != store.RootID && depth < store.MaxAncestorDepth; depth++ {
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

	// The tree written and the item returned are one generation's
	// (Session.muPackage).
	s.muPackage.RLock()
	defer s.muPackage.RUnlock()

	rec, errRes := s.lookupLive(a.ItemID)
	if errRes != nil {
		return errRes
	}

	if rec.Type != string(snapshot.EntryTypeDirectory) {
		return errResponse(CodeNotFound, "no directory item %q", a.ItemID)
	}

	if err := s.repo.Materialize(ctx, s.st, a.ItemID, a.DestPath); err != nil {
		// Remove what was written: when the caller is gone (its Provider
		// died, prompts/190) nobody else will (writeForProvider's catch
		// runs in that Provider).
		removeDest(a.DestPath)

		if ctx.Err() != nil {
			log.Printf("[%s] package.materialize cancelled: id=%q: %v", tag, a.ItemID, err)
			return errResponse(CodeCanceled, "materializing package: %v", ctx.Err())
		}

		log.Printf("[%s] package.materialize failed: id=%q: %v", tag, a.ItemID, err)

		return errResponse(CodeOpFailed, "materializing package: %v", err)
	}

	return s.liveItemResponse(ctx, rec, false)
}

// removeDest removes a failed call's partial result at destPath
// (package.materialize, content.ensure; prompts/190).
func removeDest(destPath string) {
	if destPath == "" {
		return
	}

	if err := os.RemoveAll(destPath); err != nil {
		log.Printf("[%s] removing %q after a failed call: %v", tag, destPath, err)
	}
}
