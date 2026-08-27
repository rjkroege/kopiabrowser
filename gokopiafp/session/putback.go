package session

// "Put Back" (design Q3 follow-up, cross-domain since prompts/054): the
// macOS-idiomatic way to bring a file or directory from a pinned-manifest
// read-only domain ("Restore from…") into its sibling read-write domain's
// mutable top WITHOUT materializing it. A Finder copy is decomposed by the OS
// into fetchContents + createItem — it downloads every byte and re-ingests it
// as dirty. This custom action instead grafts the DirEntry (ObjectID and all)
// straight into the destination store as a clean, base-backed record: the
// content is already in the content-addressed repo, so nothing is read,
// hashed, or re-uploaded. The next snapshot there pins it by reference (a
// CleanReuse).
//
// Before prompts/054, source and destination were the same session (the
// `.snapshots/<ts>/` subtree lived alongside the live tree it fed back into).
// Now they are two different domains for the same underlying source: this
// session (read-only, pinned to one manifest) only supplies the item's
// DirEntry and its path; the graft itself happens against the sibling
// read-write session's store, found via Manager.sessions by source equality.
//
// The pinned domain stays strictly read-only; this is an explicit, named
// command, not an overloaded drag, so none of the move/copy-contract
// fragility applies.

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

// opPutBack grafts the item identified by itemID — resolved in THIS session's
// own store, same as any other item.get/dir.enumerate target — into the
// sibling read-write domain's mutable top at the same relative path, creating
// missing parent directories and disambiguating the leaf name if the
// destination path is already occupied.
func (s *Session) opPutBack(ctx context.Context, m *Manager, args json.RawMessage) []byte {
	if !s.readOnly {
		// Put-back only makes sense FROM a pinned-manifest read-only mount
		// (prompts/054): a read-write domain's own items already live where
		// they'd be grafted to.
		return errResponse(CodeInvalidRequest, "history.putback is only available from a read-only snapshot mount")
	}

	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "history.putback needs itemID")
	}

	if a.ItemID == store.RootID {
		return errResponse(CodeInvalidRequest, "the domain root has no single destination to restore to")
	}

	rec, ok := s.st.Get(a.ItemID)
	if !ok || rec.Tombstone {
		return errResponse(CodeNotFound, "no item %q", a.ItemID)
	}

	if rec.Base == nil {
		// A pinned-manifest domain is entirely clean/base-backed by
		// construction (readOnly, never accepts writes) — this indicates a bug,
		// not a normal user-reachable state.
		return errResponse(CodeOpFailed, "item %q has no base content to restore", a.ItemID)
	}

	de, err := gokopiafp.DecodeDirEntry(rec.Base)
	if err != nil {
		return errResponse(CodeOpFailed, "decoding %q: %v", a.ItemID, err)
	}

	dirPath, err := s.pathOf(rec.ParentID)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving path for %q: %v", a.ItemID, err)
	}

	sib, ok := m.readWriteSibling(s.source)
	if !ok {
		return errResponse(CodeSiblingNotOpen, "no open read-write domain for %q — open it first", s.source)
	}

	destParent, createdDirs, err := sib.tipDirForPath(ctx, dirPath)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving destination for %q: %v", dirPath, err)
	}

	existing, err := sib.tipChildNames(ctx, destParent)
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
		if id, found, ferr := sib.resolveOrFaultChild(ctx, destParent, de.Name); ferr == nil && found {
			if drec, ok := sib.st.Get(id); ok && !drec.Dirty && drec.Base != nil {
				if bde, e := gokopiafp.DecodeDirEntry(drec.Base); e == nil && bde.ObjectID.String() == de.ObjectID.String() {
					return okResponse(map[string]any{"item": sib.itemFromRecordLive(drec)})
				}
			}
		}

		de.Name = freeName(de.Name, existing)
	}

	deJSON, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		return errResponse(CodeOpFailed, "encoding entry: %v", err)
	}

	id, err := sib.st.Register(destParent, deJSON)
	if err != nil {
		return errResponse(CodeOpFailed, "grafting %q: %v", de.Name, err)
	}

	// Surface the graft to Finder in the DESTINATION domain. Per-directory
	// enumerateChanges is a no-op (P6), so a new item is only announced
	// through the working-set change feed: mark it (and any ancestor
	// directories tipDirForPath had to recreate) changed there — the caller
	// (Swift) signals the sibling domain's .workingSet, which reports each as
	// an update (didUpdate) placed under its parent, the same path rebase
	// uses for externally-added items. Skipping the recreated directories
	// here left them invisible to Finder even though the leaf item claimed to
	// live under them (prompts/062 bug 1).
	sib.markItemsChanged(append(createdDirs, id)...)

	// Pin the graft into a snapshot; it is clean, so the uploader reuses it by
	// reference (no read/hash/upload of already-present content).
	sib.deb.schedule()

	destRec, _ := sib.st.Get(id)

	return okResponse(map[string]any{"item": sib.itemFromRecordLive(destRec)})
}

// pathOf returns id's slash-separated path from the store root (not
// including "root" itself), by walking ParentID chains — the plain-store
// equivalent of the old `.snapshots`-only decodeHistID path, used by
// cross-domain put-back to locate the destination in the sibling read-write
// session at the same relative path (prompts/054).
func (s *Session) pathOf(id string) (string, error) {
	var parts []string

	cur := id
	for cur != store.RootID {
		rec, ok := s.st.Get(cur)
		if !ok {
			return "", errors.Errorf("unknown item %q while resolving path", cur)
		}

		parts = append(parts, rec.Name)
		cur = rec.ParentID

		if cur == "" {
			return "", errors.Errorf("item %q has no parent chain to root", id)
		}
	}

	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	return strings.Join(parts, "/"), nil
}

// readWriteSibling finds the open, writable session for source — the
// cross-domain put-back destination (prompts/054). Matches on source equality
// among the sessions this Manager currently holds.
func (m *Manager) readWriteSibling(source string) (*Session, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()

	for _, sib := range m.sessions {
		if sib.source == source && !sib.readOnly {
			return sib, true
		}
	}

	return nil, false
}

// tipDirForPath resolves a slash path in the mutable top to a directory item ID,
// faulting registered-lazily base children in and creating any missing
// directories along the way. An empty path is the root. created returns the
// IDs of every directory this call had to CreateDir (smallest number possible
// — already-live ancestors are reused, not touched) so the caller can
// announce them through the working-set change feed alongside the graft
// itself; per-directory enumerateChanges is a no-op (P6), so a recreated
// directory Finder isn't told about is a directory it can never place the
// grafted item under (prompts/062).
func (s *Session) tipDirForPath(ctx context.Context, dirPath string) (id string, created []string, err error) {
	cur := store.RootID

	if dirPath == "" {
		return cur, nil, nil
	}

	for _, comp := range strings.Split(dirPath, "/") {
		if comp == "" {
			continue
		}

		childID, found, ferr := s.resolveOrFaultChild(ctx, cur, comp)
		if ferr != nil {
			return "", nil, ferr
		}

		if !found {
			newID, cerr := s.st.CreateDir(cur, comp, 0o755, time.Now())
			if cerr != nil {
				return "", nil, cerr
			}

			cur = newID
			created = append(created, newID)

			continue
		}

		rec, ok := s.st.Get(childID)
		if !ok || rec.Type != string(snapshot.EntryTypeDirectory) {
			return "", nil, errors.Errorf("a file already occupies %q on the destination path", comp)
		}

		cur = childID
	}

	return cur, created, nil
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
