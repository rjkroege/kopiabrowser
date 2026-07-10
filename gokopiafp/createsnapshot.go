package gokopiafp

import (
	"context"
	"encoding/json"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/snapshotfs"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// SnapshotResult reports a completed snapshot.
type SnapshotResult struct {
	Manifest ManifestInfo
	Counters OverlayCounters
}

// CreateSnapshot uploads the store's current state (base snapshot merged
// with local deltas) as a new snapshot of source, then commits the result
// back into the store: modified items get their fresh DirEntries, dirty
// flags clear, tombstones and delta content are released (design.md §7).
// trigger is recorded in the statistics log (§9.1).
func (r *Repo) CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (SnapshotResult, error) {
	start := time.Now()

	si, err := snapshot.ParseSourceInfo(source, "", "")
	if err != nil {
		return SnapshotResult{}, errors.Wrapf(err, "parsing source %q", source)
	}

	root, counters, err := BuildOverlay(r.rep, st)
	if err != nil {
		return SnapshotResult{}, err
	}

	var man *snapshot.Manifest

	err = repo.WriteSession(ctx, r.rep, repo.WriteSessionOptions{Purpose: "kopiabrowser snapshot"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			policyTree, perr := policy.TreeForSource(ctx, w, si)
			if perr != nil {
				return errors.Wrap(perr, "loading policy tree")
			}

			u := snapshotfs.NewUploader(w)

			man, perr = u.Upload(ctx, root, policyTree, si)
			if perr != nil {
				return errors.Wrap(perr, "uploading")
			}

			if _, perr = snapshot.SaveSnapshot(ctx, w, man); perr != nil {
				return errors.Wrap(perr, "saving snapshot manifest")
			}

			return nil
		})
	if err != nil {
		rec.Event("snapshot", map[string]any{"trigger": trigger, "err": err.Error()})
		return SnapshotResult{}, err
	}

	if err := r.commitSnapshotToStore(ctx, st, man); err != nil {
		return SnapshotResult{}, err
	}

	rec.Event("snapshot", map[string]any{
		"trigger":      trigger,
		"manifest":     string(man.ID),
		"duration_ms":  time.Since(start).Milliseconds(),
		"files_reused": counters.CleanReuses,
		"files_hashed": counters.DirtyFileOpens,
		"clean_opens":  counters.CleanFileOpens,
	})

	rootJSON, err := EncodeDirEntry(man.RootEntry)
	if err != nil {
		return SnapshotResult{}, err
	}

	return SnapshotResult{
		Manifest: ManifestInfo{
			ID:        string(man.ID),
			Source:    man.Source.String(),
			StartTime: man.StartTime.ToTime(),
			RootEntry: rootJSON,
		},
		Counters: *counters,
	}, nil
}

// commitSnapshotToStore refreshes every modified record's base DirEntry from
// the freshly uploaded tree, then commits (design.md §7 post-snapshot step).
func (r *Repo) commitSnapshotToStore(ctx context.Context, st *store.Store, man *snapshot.Manifest) error {
	modified := st.ModifiedRecords() // O(delta); parent chains resolve via point lookups

	dirCache := map[string]map[string]json.RawMessage{} // itemID -> child name -> DirEntry JSON

	rootJSON, err := EncodeDirEntry(man.RootEntry)
	if err != nil {
		return err
	}

	// listChildren returns the new snapshot's listing of the directory *item*
	// (resolved by walking item parent chains, so renames are followed).
	var listChildren func(itemID string) (map[string]json.RawMessage, error)

	listChildren = func(itemID string) (map[string]json.RawMessage, error) {
		if m, ok := dirCache[itemID]; ok {
			return m, nil
		}

		var dirJSON []byte

		if itemID == store.RootID {
			dirJSON = rootJSON
		} else {
			rec, ok := st.Get(itemID)
			if !ok {
				return nil, errors.Errorf("unknown directory item %q", itemID)
			}

			parentChildren, err := listChildren(rec.ParentID)
			if err != nil {
				return nil, err
			}

			j, ok := parentChildren[rec.Name]
			if !ok {
				return nil, errors.Errorf("directory %q missing from uploaded tree", rec.Name)
			}

			dirJSON = j
		}

		children, err := r.ReadDir(ctx, dirJSON)
		if err != nil {
			return nil, err
		}

		m := make(map[string]json.RawMessage, len(children))

		for _, c := range children {
			de, err := DecodeDirEntry(c)
			if err != nil {
				return nil, err
			}

			m[de.Name] = json.RawMessage(c)
		}

		dirCache[itemID] = m

		return m, nil
	}

	updates := map[string]json.RawMessage{store.RootID: json.RawMessage(rootJSON)}

	for _, rec := range modified {
		if rec.Tombstone || rec.ID == store.RootID {
			continue
		}

		siblings, err := listChildren(rec.ParentID)
		if err != nil {
			return err
		}

		j, ok := siblings[rec.Name]
		if !ok {
			return errors.Errorf("item %q (%s) missing from uploaded tree", rec.Name, rec.ID)
		}

		updates[rec.ID] = j
	}

	return st.CommitSnapshot(updates, string(man.ID))
}
