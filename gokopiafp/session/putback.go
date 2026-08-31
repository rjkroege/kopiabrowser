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
// Since 054, they are two different *domains* for the same underlying
// source — and, per prompts/064's live evidence, two different *OS
// processes*: fileproviderd hosts every domain in its own Provider.appex
// instance, so there is no shared Go runtime, no shared Manager, and no way
// for one process to reach into another's in-memory state. This op is
// therefore split at the process boundary rather than being one call:
//
//   - opPutBackResolve runs in the PINNED (read-only) session's own
//     process: it resolves an item to the DirEntry and relative path a
//     destination would need, and returns them — no store but its own is
//     touched.
//   - opPutBackAccept runs in the DESTINATION read-write session's own
//     process, against ITS OWN store: it performs the actual graft. It is
//     never called with someone else's Session; the caller (Swift,
//     Extension.swift) carries the resolved DirEntry/path across the
//     process boundary itself, via the FileProvider framework's
//     NSFileProviderServicing/getService XPC mechanism, and invokes this op
//     against whichever session is already open in ITS OWN process.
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

// opPutBackResolve resolves the item identified by itemID — in THIS
// session's own store, same as any other item.get/dir.enumerate target —
// to the relative path and DirEntry a destination session would need to
// graft it. Touches nothing but this session's own store; see the package
// doc comment above for why the graft itself is a separate op.
func (s *Session) opPutBackResolve(args json.RawMessage) []byte {
	if !s.readOnly {
		// Put-back only makes sense FROM a pinned-manifest read-only mount
		// (prompts/054): a read-write domain's own items already live where
		// they'd be grafted to.
		return errResponse(CodeInvalidRequest, "history.putback.resolve is only available from a read-only snapshot mount")
	}

	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "history.putback.resolve needs itemID")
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

	if a.ItemID == store.RootID {
		// A directory root has no single destination to restore to — put-back
		// only makes sense for a specific item within it. A FILE (or symlink)
		// root is different: the entire snapshot IS that one item (prompts/061,
		// a source whose kopia snapshot root is a single non-directory path),
		// so the root itself is exactly what "Put Back…" means there. dirPath
		// is "" (the destination's own top level) since a root item has no
		// parent chain to walk.
		if de.Type == snapshot.EntryTypeDirectory {
			return errResponse(CodeInvalidRequest, "the domain root has no single destination to restore to")
		}

		deJSON, eerr := gokopiafp.EncodeDirEntry(de)
		if eerr != nil {
			return errResponse(CodeOpFailed, "encoding entry: %v", eerr)
		}

		return okResponse(map[string]any{"dirPath": "", "dirEntry": string(deJSON)})
	}

	dirPath, err := s.pathOf(rec.ParentID)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving path for %q: %v", a.ItemID, err)
	}

	deJSON, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		return errResponse(CodeOpFailed, "encoding entry: %v", err)
	}

	// dirEntry travels as a JSON *string* (not a nested JSON value) so the
	// Swift layer can carry it verbatim across the NSXPCConnection boundary
	// (prompts/064 direction 7) as an opaque String, with no need to
	// understand or re-encode kopia's DirEntry shape.
	return okResponse(map[string]any{"dirPath": dirPath, "dirEntry": string(deJSON)})
}

type putBackAcceptArgs struct {
	DirPath  string `json:"dirPath"`
	DirEntry string `json:"dirEntry"`
}

// opPutBackAccept grafts a DirEntry — resolved by opPutBackResolve, possibly
// in a different OS process (prompts/064) — into THIS session's own mutable
// top at dirPath, creating missing parent directories and disambiguating the
// leaf name if the destination path is already occupied. Always runs against
// the caller's own local store; the caller (Swift, Extension.swift) is
// responsible for only ever invoking this against a session that is already
// open in its own process, reached via NSFileProviderServicing/getService.
func (s *Session) opPutBackAccept(ctx context.Context, args json.RawMessage) []byte {
	if s.readOnly {
		return errResponse(CodeReadOnly, "history.putback.accept requires a read-write session")
	}

	var a putBackAcceptArgs
	if err := json.Unmarshal(args, &a); err != nil || a.DirEntry == "" {
		return errResponse(CodeInvalidRequest, "history.putback.accept needs dirPath and dirEntry")
	}

	de, err := gokopiafp.DecodeDirEntry([]byte(a.DirEntry))
	if err != nil {
		return errResponse(CodeOpFailed, "decoding dirEntry: %v", err)
	}

	destParent, createdDirs, err := s.tipDirForPath(ctx, a.DirPath)
	if err != nil {
		return errResponse(CodeOpFailed, "resolving destination for %q: %v", a.DirPath, err)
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
			if drec, ok := s.st.Get(id); ok && !drec.Dirty && drec.Base != nil {
				if bde, e := gokopiafp.DecodeDirEntry(drec.Base); e == nil && bde.ObjectID.String() == de.ObjectID.String() {
					return okResponse(map[string]any{"item": s.itemFromRecordLive(ctx, drec)})
				}
			}
		}

		de.Name = freeName(de.Name, existing)
	}

	deJSON, err := gokopiafp.EncodeDirEntry(de)
	if err != nil {
		return errResponse(CodeOpFailed, "encoding entry: %v", err)
	}

	id, err := s.st.Graft(destParent, deJSON)
	if err != nil {
		return errResponse(CodeOpFailed, "grafting %q: %v", de.Name, err)
	}

	// Surface the graft to Finder. Per-directory enumerateChanges is a no-op
	// (P6), so a new item is only announced through the working-set change
	// feed: mark it (and any ancestor directories tipDirForPath had to
	// recreate) changed there — the caller (Swift, running in this same
	// process since this op only ever touches its own session) signals this
	// domain's .workingSet right after this call returns, which reports each
	// as an update (didUpdate) placed under its parent, the same path rebase
	// uses for externally-added items. Skipping the recreated directories
	// here left them invisible to Finder even though the leaf item claimed to
	// live under them (prompts/062 bug 1).
	s.markItemsChanged(append(createdDirs, id)...)

	// Pin the graft into a snapshot; it is clean, so the uploader reuses it by
	// reference (no read/hash/upload of already-present content).
	s.deb.schedule()

	destRec, _ := s.st.Get(id)

	return okResponse(map[string]any{"item": s.itemFromRecordLive(ctx, destRec)})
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
