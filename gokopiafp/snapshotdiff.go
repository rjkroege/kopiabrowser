package gokopiafp

// SnapshotDiff computes a path-level diff between two kopia snapshot
// manifests, for gokopiafp/cmd/actionaudit (prompts/045's addendum) to cross-
// check against what was actually logged as changed.
//
// The real `kopia diff` CLI has no JSON output (`kopia diff --help-full`
// confirms only a text/pager diff or -f/--files exist), and kopia's own
// internal/diff package is unimportable from outside github.com/kopia/kopia
// (the same Go internal/ visibility constraint already hit and documented in
// gokopiafp/cmd/kopia-paths/systemauth.go). So this reimplements a tree diff
// directly, using the same content-addressed pruning rebase.go's rebaseDir
// already relies on: a directory whose ObjectID is unchanged between the two
// manifests has an unchanged subtree by construction and is never read.

import (
	"context"
	"sort"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"
)

// ManifestRootReader is the read surface SnapshotDiff needs: resolve a
// manifest id to its root DirEntry, and list a directory's children (the
// same DirReader primitive rebase.go's Rebase already depends on, so *Repo
// and rebase.go's/childaudit's test fakes all satisfy this without change).
type ManifestRootReader interface {
	DirReader
	ManifestRoot(ctx context.Context, manifestID string) ([]byte, error)
}

// DiffEntry is one path that differs between two manifests. A changed
// directory is reported as a single entry at its own path — same as
// rebase.go's "do not recurse into a freshly-added/-removed subtree" design —
// since that's the granularity a single FileProvider create/delete action on
// that directory produces.
type DiffEntry struct {
	Path string `json:"path"`
	Kind string `json:"kind"` // "added" | "removed" | "modified"
	Type string `json:"type"` // "f" | "d"
}

// SnapshotDiff diffs oldManifestID's tree against newManifestID's.
func SnapshotDiff(ctx context.Context, r ManifestRootReader, oldManifestID, newManifestID string) ([]DiffEntry, error) {
	oldRoot, err := r.ManifestRoot(ctx, oldManifestID)
	if err != nil {
		return nil, errors.Wrapf(err, "resolving old manifest %q", oldManifestID)
	}

	newRoot, err := r.ManifestRoot(ctx, newManifestID)
	if err != nil {
		return nil, errors.Wrapf(err, "resolving new manifest %q", newManifestID)
	}

	oldRootDE, err := DecodeDirEntry(oldRoot)
	if err != nil {
		return nil, errors.Wrap(err, "decoding old root")
	}

	newRootDE, err := DecodeDirEntry(newRoot)
	if err != nil {
		return nil, errors.Wrap(err, "decoding new root")
	}

	var out []DiffEntry

	if oldRootDE.ObjectID != newRootDE.ObjectID {
		if err := diffDir(ctx, r, "", oldRoot, newRoot, &out); err != nil {
			return nil, err
		}
	}

	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}

		return out[i].Kind < out[j].Kind
	})

	return out, nil
}

// diffDir compares the children of oldDirJSON and newDirJSON (both known to
// be directories with a changed ObjectID — the caller prunes unchanged ones),
// appending one DiffEntry per changed path and recursing only into
// directories present on both sides whose own ObjectID also changed.
func diffDir(ctx context.Context, r ManifestRootReader, prefix string, oldDirJSON, newDirJSON []byte, out *[]DiffEntry) error {
	oldChildren, err := r.ReadDir(ctx, oldDirJSON)
	if err != nil {
		return errors.Wrap(err, "ReadDir old")
	}

	newChildren, err := r.ReadDir(ctx, newDirJSON)
	if err != nil {
		return errors.Wrap(err, "ReadDir new")
	}

	oldByName := make(map[string][]byte, len(oldChildren))

	for _, c := range oldChildren {
		de, derr := DecodeDirEntry(c)
		if derr != nil {
			return errors.Wrap(derr, "decoding old child")
		}

		oldByName[de.Name] = c
	}

	newByName := make(map[string][]byte, len(newChildren))

	for _, c := range newChildren {
		de, derr := DecodeDirEntry(c)
		if derr != nil {
			return errors.Wrap(derr, "decoding new child")
		}

		newByName[de.Name] = c
	}

	for name, nc := range newByName {
		path := prefix + name

		ncDE, derr := DecodeDirEntry(nc)
		if derr != nil {
			return errors.Wrap(derr, "decoding new child")
		}

		oc, present := oldByName[name]
		if !present {
			*out = append(*out, DiffEntry{Path: path, Kind: "added", Type: string(ncDE.Type)})
			continue
		}

		ocDE, derr := DecodeDirEntry(oc)
		if derr != nil {
			return errors.Wrap(derr, "decoding old child")
		}

		if ocDE.Type != ncDE.Type {
			// Kind change (file<->dir): report as a remove + add, same
			// treatment as rebase.go's rebaseDir for this case.
			*out = append(*out, DiffEntry{Path: path, Kind: "removed", Type: string(ocDE.Type)})
			*out = append(*out, DiffEntry{Path: path, Kind: "added", Type: string(ncDE.Type)})

			continue
		}

		if ocDE.ObjectID == ncDE.ObjectID {
			continue // unchanged, including the whole subtree for a directory
		}

		if ncDE.Type == snapshot.EntryTypeDirectory {
			if err := diffDir(ctx, r, path+"/", oc, nc, out); err != nil {
				return err
			}

			continue
		}

		*out = append(*out, DiffEntry{Path: path, Kind: "modified", Type: string(ncDE.Type)})
	}

	for name, oc := range oldByName {
		if _, present := newByName[name]; present {
			continue
		}

		ocDE, derr := DecodeDirEntry(oc)
		if derr != nil {
			return errors.Wrap(derr, "decoding old child")
		}

		*out = append(*out, DiffEntry{Path: prefix + name, Kind: "removed", Type: string(ocDE.Type)})
	}

	return nil
}
