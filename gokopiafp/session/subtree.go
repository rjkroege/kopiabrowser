package session

import (
	"context"
	"encoding/json"
	"path"
	"sort"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// debugSubtreeLimit caps how many items one debug.subtree call returns, so
// an Audit Subtree on a huge directory can't build an unbounded response.
const debugSubtreeLimit = 100000

// SubtreeItem is one item of a debug.subtree answer: its path relative to
// the subtree root ("." for the root itself) and the item exactly as
// item.get would answer for it.
type SubtreeItem struct {
	Path string `json:"path"`
	Item Item   `json:"item"`
}

// opDebugSubtree backs debug.subtree (prompts/151, 120 sub-prompt Z step 2):
// the "Audit Subtree" custom action's read-only listing of every
// registered item under itemID, each built the way item.get builds it
// (itemFromRecordLive + markUploading), so the audit report holds what
// fileproviderd would be told. It walks Store.ChildrenOf, like
// hierarchy.evictable: unregistered children (never enumerated) aren't
// faulted in, and nothing is written.
//
// Like dir.enumerate, a live `.git` directory gets its synthetic
// `.metadata_never_index` child (prompts/053), and a package's descendants
// are left out: fileproviderd knows a package as one item (prompts/074).
// Invoked on an item inside a package, it lists the package.
//
// Answer: {"rootPath": <path from the domain root>, "items": [SubtreeItem],
// "truncated": bool}, items in depth-first, name order.
func (s *Session) opDebugSubtree(ctx context.Context, args json.RawMessage) []byte {
	var a itemIDArgs
	if err := json.Unmarshal(args, &a); err != nil || a.ItemID == "" {
		return errResponse(CodeInvalidRequest, "debug.subtree needs itemID")
	}

	id := a.ItemID
	if pkgID, inside := s.packageRootOf(id); inside {
		id = pkgID
	}

	rec, errRes := s.lookupLive(id)
	if errRes != nil {
		return errRes
	}

	items := []SubtreeItem{}
	truncated := false

	var (
		walk    func(p string, it Item, isDir bool)
		walkErr error
	)

	walk = func(p string, it Item, isDir bool) {
		if len(items) >= debugSubtreeLimit {
			truncated = true
			return
		}

		items = append(items, SubtreeItem{Path: p, Item: it})

		if !isDir {
			return
		}

		kids := s.st.ChildrenOf(it.ID)
		sort.Slice(kids, func(i, j int) bool { return kids[i].Name < kids[j].Name })

		for _, kid := range kids {
			kidPath := path.Join(p, kid.Name)
			kidIsDir := kid.Type == string(snapshot.EntryTypeDirectory) && kid.PackageType == ""
			kidItem, err := s.itemFromRecordLive(ctx, kid)
			if err != nil {
				walkErr = err
				return
			}

			walk(kidPath, s.markUploading(kidItem), kidIsDir)

			if walkErr != nil {
				return
			}
		}

		if it.Name == ".git" {
			walk(path.Join(p, neverIndexSentinelName), neverIndexSentinelItemFor(it.ID), false)
		}
	}

	rootItem, err := s.itemFromRecordLive(ctx, rec)
	if err != nil {
		return errResponse(CodeOpFailed, "%v", err)
	}

	walk(".", s.markUploading(rootItem),
		rec.Type == string(snapshot.EntryTypeDirectory) && rec.PackageType == "")

	// An unreadable symlink target fails the walk (prompts/164 decision 21).
	if walkErr != nil {
		return errResponse(CodeOpFailed, "%v", walkErr)
	}

	return okResponse(map[string]any{
		"rootPath":  s.recordPath(rec),
		"items":     items,
		"truncated": truncated,
	})
}

// recordPath is rec's path from the domain root ("." for the root).
func (s *Session) recordPath(rec store.Record) string {
	var parts []string

	for i := 0; i < 256 && rec.ParentID != "" && rec.ID != store.RootID; i++ {
		parts = append(parts, rec.Name)

		parent, ok := s.st.Get(rec.ParentID)
		if !ok {
			break
		}

		rec = parent
	}

	for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
		parts[i], parts[j] = parts[j], parts[i]
	}

	if len(parts) == 0 {
		return "."
	}

	return path.Join(parts...)
}
