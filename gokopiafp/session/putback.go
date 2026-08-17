package session

// "Put Back" (design Q3 follow-up): the macOS-idiomatic way to bring a file or
// directory from the read-only `.snapshots/` history into the live top WITHOUT
// materializing it. A Finder copy out of `.snapshots` is decomposed by the OS
// into fetchContents + createItem — it downloads every byte and re-ingests it as
// dirty. This custom action instead grafts the historical DirEntry (ObjectID and
// all) straight into the store as a clean, base-backed record: the content is
// already in the content-addressed repo, so nothing is read, hashed, or
// re-uploaded. The next snapshot pins it by reference (a CleanReuse).
//
// The history tree stays strictly read-only; this is an explicit, named command,
// not an overloaded drag, so none of the move/copy-contract fragility applies.

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// opPutBack grafts the historical item identified by itemID (a `snap:` ID) into
// the mutable top at its original relative path, creating missing parent
// directories and disambiguating the leaf name if the path is already occupied.
func (s *Session) opPutBack(ctx context.Context, args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "domain is read-only")
	}

	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "history.putback needs itemID")
	}

	manifestID, path, ok := decodeHistID(a.ItemID)
	if !ok || path == "" {
		// path=="" is a `<timestamp>` snapshot-root folder: it has no meaningful
		// single destination in the live tree.
		return errResponse(CodeInvalidRequest, "not a restorable historical item: %q", a.ItemID)
	}

	de, err := s.resolveHistEntry(ctx, manifestID, path)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving %q: %v", a.ItemID, err)
	}

	dirPath := ""
	if i := strings.LastIndexByte(path, '/'); i >= 0 {
		dirPath = path[:i]
	}

	destParent, err := s.tipDirForPath(ctx, dirPath)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving destination for %q: %v", path, err)
	}

	existing, err := s.tipChildNames(ctx, destParent)
	if err != nil {
		return errResponse(CodeOpFailed, "listing destination: %v", err)
	}

	if existing[de.Name] {
		// The destination already holds a live item of this name. If it is the
		// SAME content (identical ObjectID — the common case, since the mutable
		// top is itself derived from a recent snapshot), put-back is a no-op: the
		// item is already present, so restoring it must not spawn a spurious
		// "(restored)" duplicate. Only a genuinely DIFFERENT version earns a
		// disambiguating suffix, so an older version is restored beside the
		// current one rather than clobbering a local edit.
		if id, found, ferr := s.resolveOrFaultChild(ctx, destParent, de.Name); ferr == nil && found {
			if rec, ok := s.st.Get(id); ok && !rec.Dirty && rec.Base != nil {
				if bde, e := gokopiafp.DecodeDirEntry(rec.Base); e == nil && bde.ObjectID.String() == de.ObjectID.String() {
					return okResponse(map[string]any{"item": s.itemFromRecordLive(rec)})
				}
			}
		}

		de.Name = freeName(de.Name, existing)
	}

	deJSON, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		return errResponse(CodeOpFailed, "encoding entry: %v", err)
	}

	id, err := s.st.Register(destParent, deJSON)
	if err != nil {
		return errResponse(CodeOpFailed, "grafting %q: %v", de.Name, err)
	}

	// Surface the graft to Finder. Per-directory enumerateChanges is a no-op
	// (P6), so a new item is only announced through the working-set change feed:
	// mark it changed and the caller signals .workingSet, which reports it as an
	// update (didUpdate) placed under its parent — the same path rebase uses for
	// externally-added items.
	s.markItemsChanged(id)

	// Pin the graft into a snapshot; it is clean, so the uploader reuses it by
	// reference (no read/hash/upload of already-present content).
	s.deb.schedule()

	rec, _ := s.st.Get(id)

	return okResponse(map[string]any{"item": s.itemFromRecordLive(rec)})
}

// tipDirForPath resolves a slash path in the mutable top to a directory item ID,
// faulting registered-lazily base children in and creating any missing
// directories along the way. An empty path is the root.
func (s *Session) tipDirForPath(ctx context.Context, dirPath string) (string, error) {
	cur := store.RootID

	if dirPath == "" {
		return cur, nil
	}

	for _, comp := range strings.Split(dirPath, "/") {
		if comp == "" {
			continue
		}

		childID, found, err := s.resolveOrFaultChild(ctx, cur, comp)
		if err != nil {
			return "", err
		}

		if !found {
			id, cerr := s.st.CreateDir(cur, comp, 0o755, time.Now())
			if cerr != nil {
				return "", cerr
			}

			cur = id

			continue
		}

		rec, ok := s.st.Get(childID)
		if !ok || rec.Type != string(snapshot.EntryTypeDirectory) {
			return "", errors.Errorf("a file already occupies %q on the destination path", comp)
		}

		cur = childID
	}

	return cur, nil
}

// resolveOrFaultChild finds a child of dirID by name in the mutable top: a
// registered (non-tombstone) record, or an unregistered base child faulted in
// and registered (as enumeration would). A locally deleted (tombstoned) name is
// reported absent so the caller recreates it.
func (s *Session) resolveOrFaultChild(ctx context.Context, dirID, name string) (string, bool, error) {
	if id, ok := s.st.ChildID(dirID, name); ok {
		return id, true, nil
	}

	if s.st.TombstonesUnder(dirID)[name] {
		return "", false, nil
	}

	rec, ok := s.st.Get(dirID)
	if !ok {
		return "", false, errors.Errorf("unknown directory %q", dirID)
	}

	if rec.Base == nil {
		return "", false, nil
	}

	children, err := s.repo.ReadDir(ctx, rec.Base)
	if err != nil {
		return "", false, err
	}

	for _, c := range children {
		de, derr := gokopiafp.DecodeDirEntry(c)
		if derr != nil {
			return "", false, derr
		}

		if de.Name != name {
			continue
		}

		id, rerr := s.st.Register(dirID, c)
		if rerr != nil {
			return "", false, rerr
		}

		return id, true, nil
	}

	return "", false, nil
}

// tipChildNames returns every live child name of a mutable-top directory:
// registered records plus base children not overridden or tombstoned. Used to
// pick a non-colliding put-back name.
func (s *Session) tipChildNames(ctx context.Context, dirID string) (map[string]bool, error) {
	names := map[string]bool{}

	for _, kid := range s.st.ChildrenOf(dirID) {
		names[kid.Name] = true
	}

	rec, ok := s.st.Get(dirID)
	if !ok {
		return nil, errors.Errorf("unknown directory %q", dirID)
	}

	if rec.Base != nil {
		children, err := s.repo.ReadDir(ctx, rec.Base)
		if err != nil {
			return nil, err
		}

		tomb := s.st.TombstonesUnder(dirID)

		for _, c := range children {
			de, derr := gokopiafp.DecodeDirEntry(c)
			if derr != nil {
				return nil, derr
			}

			if tomb[de.Name] {
				continue
			}

			names[de.Name] = true
		}
	}

	return names, nil
}

// freeName returns name if it is unused, else a Finder-style disambiguated
// variant ("report (restored).pdf", "report (restored 2).pdf", …).
func freeName(name string, taken map[string]bool) string {
	if !taken[name] {
		return name
	}

	ext := filepath.Ext(name)
	stem := name[:len(name)-len(ext)]

	for i := 1; ; i++ {
		cand := stem + " (restored)" + ext
		if i > 1 {
			cand = fmt.Sprintf("%s (restored %d)%s", stem, i, ext)
		}

		if !taken[cand] {
			return cand
		}
	}
}
