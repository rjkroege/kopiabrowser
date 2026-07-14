package gokopiafp

import (
	"context"
	"encoding/json"
	"os"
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

// afterOverlayHook, if non-nil, runs after the overlay is built (content frozen)
// and before the upload starts. Tests use it to inject a concurrent local edit
// and prove the snapshot captured the frozen pre-edit content. Always nil in
// production.
var afterOverlayHook func()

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

	root, ov, err := BuildOverlay(r.upload, st)
	if err != nil {
		return SnapshotResult{}, err
	}

	// The staging dir holds hard links pinning the frozen dirty content for the
	// duration of the upload; release them once the snapshot is done.
	defer os.RemoveAll(ov.StageDir) //nolint:errcheck

	if afterOverlayHook != nil {
		afterOverlayHook()
	}

	var man *snapshot.Manifest

	err = repo.WriteSession(ctx, r.upload, repo.WriteSessionOptions{Purpose: "kopiabrowser snapshot"},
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

	if err := r.commitSnapshotToStore(ctx, st, man, ov.Captured); err != nil {
		return SnapshotResult{}, err
	}

	// The read handle cached its manifest/index set at open and doesn't know
	// about the snapshot the upload handle just wrote. Refresh it so history,
	// polling and conflict detection (all on the read handle) see the new
	// manifest — and so the next detectConflict doesn't read a stale "latest"
	// that lags our own base and reports a spurious conflict.
	if rerr := r.read.Refresh(ctx); rerr != nil {
		return SnapshotResult{}, errors.Wrap(rerr, "refreshing read handle after snapshot")
	}

	rec.Event("snapshot", map[string]any{
		"trigger":      trigger,
		"manifest":     string(man.ID),
		"duration_ms":  time.Since(start).Milliseconds(),
		"files_reused": ov.Counters.CleanReuses,
		"files_hashed": ov.Counters.DirtyFileOpens,
		"clean_opens":  ov.Counters.CleanFileOpens,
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
		Counters: *ov.Counters,
	}, nil
}

// commitSnapshotToStore refreshes every modified record's base DirEntry from
// the freshly uploaded tree, then commits (design.md §7 post-snapshot step).
func (r *Repo) commitSnapshotToStore(ctx context.Context, st *store.Store, man *snapshot.Manifest, captured map[string]uint64) error {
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

		// Read the just-uploaded tree through the upload handle: it wrote the new
		// content, so it can resolve it immediately; the read handle hasn't
		// refreshed yet.
		children, err := readDirWith(ctx, r.upload, dirJSON)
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

	return st.CommitSnapshot(updates, captured, string(man.ID))
}
