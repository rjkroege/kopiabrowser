package gokopiafp

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/repo"
	"github.com/kopia/kopia/snapshot"
	"github.com/kopia/kopia/snapshot/policy"
	"github.com/kopia/kopia/snapshot/upload"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// SnapshotResult reports a completed snapshot.
type SnapshotResult struct {
	Manifest ManifestInfo
	Counters OverlayCounters
	Expired  int // manifests deleted by retention policy application
}

// afterOverlayHook, if non-nil, runs after the overlay is built (content frozen)
// and before the upload starts. Tests use it to inject a concurrent local edit
// and prove the snapshot captured the frozen pre-edit content. Always nil in
// production.
var afterOverlayHook func()

// CreateSnapshot uploads the store's current state (base snapshot merged
// with local deltas) as a new snapshot of source, then commits the result
// back into the store: modified items get their fresh DirEntries, dirty
// flags clear, tombstones and delta content are released (prompts/design.md §7).
// trigger is recorded in the statistics log (§9.1).
func (r *Repo) CreateSnapshot(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (SnapshotResult, error) {
	start := time.Now()

	// Captured before the upload so the manifest this call produces is tagged
	// with the exact base it was built from — the lineage chain
	// prompts/047's rebaseDir descent check walks to tell a name's legitimate
	// downstream recreation apart from a stale second writer's manifest that
	// never saw the delete at all.
	parentManifest := st.GetMeta("baseManifest")

	si, err := snapshot.ParseSourceInfo(source, "", "")
	if err != nil {
		return SnapshotResult{}, errors.Wrapf(err, "parsing source %q", source)
	}

	for _, rec := range st.ModifiedRecords() {
		log.Printf("[snapshot] modified going into upload (trigger=%s): id=%q type=%q parent=%q name=%q dirty=%v tombstone=%v",
			trigger, rec.ID, rec.Type, rec.ParentID, rec.Name, rec.Dirty, rec.Tombstone)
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

	var expired int

	err = repo.WriteSession(ctx, r.upload, repo.WriteSessionOptions{Purpose: "kopiabrowser snapshot"},
		func(ctx context.Context, w repo.RepositoryWriter) error {
			policyTree, perr := policy.TreeForSource(ctx, w, si)
			if perr != nil {
				return errors.Wrap(perr, "loading policy tree")
			}

			u := upload.NewUploader(w)

			man, perr = u.Upload(ctx, root, policyTree, si)
			if perr != nil {
				return errors.Wrap(perr, "uploading")
			}

			if parentManifest != "" {
				if man.Tags == nil {
					man.Tags = map[string]string{}
				}

				man.Tags[tagLineageParent] = parentManifest
			}

			if _, perr = snapshot.SaveSnapshot(ctx, w, man); perr != nil {
				return errors.Wrap(perr, "saving snapshot manifest")
			}

			// Mirrors kopia's own `snapshot create` CLI command: apply the
			// source's retention policy (keep-latest/hourly/daily/…) right after
			// saving, so KopiaBrowser-made snapshots are thinned exactly like
			// CLI-made ones instead of accumulating under .snapshots/ forever.
			expiredIDs, perr := policy.ApplyRetentionPolicy(ctx, w, si, true)
			if perr != nil {
				return errors.Wrap(perr, "applying retention policy")
			}

			expired = len(expiredIDs)

			return nil
		})
	if err != nil {
		rec.Record(stats.SnapshotEvent{Trigger: trigger, Err: err.Error()})
		return SnapshotResult{}, err
	}

	skipped, err := r.commitSnapshotToStore(ctx, st, man, ov.Captured)
	if err != nil {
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

	rec.Record(stats.SnapshotEvent{
		Trigger:     trigger,
		Manifest:    string(man.ID),
		DurationMs:  time.Since(start).Milliseconds(),
		FilesReused: ov.Counters.CleanReuses,
		FilesHashed: ov.Counters.DirtyFileOpens,
		CleanOpens:  ov.Counters.CleanFileOpens,
		Skipped:     skipped,
		Expired:     expired,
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
		Expired:  expired,
	}, nil
}

// errNotInUploadedTree marks a modified item (or an ancestor directory) that
// isn't in the just-uploaded manifest because it was created or renamed after
// the overlay was frozen.
var errNotInUploadedTree = errors.New("not present in the uploaded tree")

// StuckRecordThreshold is how long a record may keep failing "not found
// among siblings" at commit time before it's treated as permanently stuck
// rather than a normal transient create/rename race
// (prompts/088-permanently-stuck-dirty-items-produce-chains-of-identical-snapshots.md).
// Comfortably longer than any legitimate transient race this skip logic was
// originally designed for (those resolve within a cycle or two).
const StuckRecordThreshold = 1 * time.Hour

// logCommitSkip records a commit-time skip for rec via st.MarkCommitSkipped
// and logs the appropriate line: a one-time verbose diagnostic the first
// time this record skips (evidence for prompts/088's still-open "why these
// specifically never resolve" question), a loud, distinctly greppable line
// once it's been stuck longer than StuckRecordThreshold, or the routine skip
// line otherwise. reason describes the specific skip; siblings is the
// resolved-parent's children map that failed to contain rec.Name (nil for
// the ancestor-not-in-tree case, where there is no siblings map at all) —
// only its key names are logged, on first occurrence, to avoid log spam.
func logCommitSkip(st *store.Store, rec store.Record, reason string, siblings map[string]json.RawMessage) {
	now := time.Now()

	firstSkipAt, known := st.MarkCommitSkipped(rec.ID, now)
	if !known {
		log.Printf("[snapshot] commit skip (%s): id=%q type=%q parent=%q name=%q",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name)

		return
	}

	switch {
	case firstSkipAt.Equal(now):
		names := make([]string, 0, len(siblings))
		for n := range siblings {
			names = append(names, n)
		}

		log.Printf("[snapshot] commit skip (%s), first occurrence — diagnostic: id=%q type=%q parent=%q name=%q gen=%d siblings=%v",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name, rec.Generation, names)
	case now.Sub(firstSkipAt) > StuckRecordThreshold:
		log.Printf("[snapshot] STUCK RECORD (skipped for over %s, %s): id=%q type=%q parent=%q name=%q",
			now.Sub(firstSkipAt).Round(time.Minute), reason, rec.ID, rec.Type, rec.ParentID, rec.Name)
	default:
		log.Printf("[snapshot] commit skip (%s): id=%q type=%q parent=%q name=%q",
			reason, rec.ID, rec.Type, rec.ParentID, rec.Name)
	}
}

// commitSnapshotToStore refreshes every modified record's base DirEntry from
// the freshly uploaded tree, then commits (prompts/design.md §7 post-snapshot step).
// Items that aren't in the uploaded tree — created or renamed while the upload
// ran — are skipped and left dirty for the next snapshot; the count of skipped
// items is returned. Only a genuine error (repo read failure, store
// inconsistency) aborts the commit: a straggler must never poison the whole
// batch, or one file added as the snapshot starts leaves every pending item
// dirty forever (the stuck-badge bug).
func (r *Repo) commitSnapshotToStore(ctx context.Context, st *store.Store, man *snapshot.Manifest, captured map[string]uint64) (int, error) {
	modified := st.ModifiedRecords() // O(delta); parent chains resolve via point lookups

	dirCache := map[string]map[string]json.RawMessage{} // itemID -> child name -> DirEntry JSON

	rootJSON, err := EncodeDirEntry(man.RootEntry)
	if err != nil {
		return 0, err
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
				return nil, errors.Wrapf(errNotInUploadedTree, "directory %q", rec.Name)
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

	skipped := 0

	for _, rec := range modified {
		if rec.Tombstone || rec.ID == store.RootID {
			continue
		}

		siblings, err := listChildren(rec.ParentID)
		if err != nil {
			if errors.Is(err, errNotInUploadedTree) {
				// An ancestor directory isn't in this snapshot: rec was created or
				// renamed after the overlay was frozen. Leave it dirty for the next
				// snapshot instead of aborting the whole commit.
				logCommitSkip(st, rec, "ancestor not in tree", nil)
				skipped++

				continue
			}

			return 0, err
		}

		j, ok := siblings[rec.Name]
		if !ok {
			// same case at the leaf
			logCommitSkip(st, rec, "not found among siblings", siblings)
			skipped++

			continue
		}

		updates[rec.ID] = j
	}

	// Ancestor directories of a modified record are never themselves added to
	// updates by the loop above unless they are independently modified too —
	// so the moment nothing else dirty remains under them, BuildOverlay's
	// dirtyDirs walk (overlay.go) stops recomputing them and their stored Base
	// goes stale forever, silently baked back into the tree on the next
	// unrelated commit that reuses it verbatim (prompts/047 Part A). Refresh
	// every ancestor up to root the same way the leaf loop above already does
	// — listChildren is memoized, and resolving a leaf's siblings already
	// recursively resolved every ancestor along its path, so this is normally
	// a cache hit, not a new repo read.
	ancestors := map[string]bool{}

	for _, rec := range modified {
		for pid := rec.ParentID; pid != "" && pid != store.RootID && !ancestors[pid]; {
			ancestors[pid] = true

			p, ok := st.Get(pid)
			if !ok {
				break
			}

			pid = p.ParentID
		}
	}

	for id := range ancestors {
		if _, already := updates[id]; already {
			continue
		}

		rec, ok := st.Get(id)
		if !ok {
			continue
		}

		siblings, err := listChildren(rec.ParentID)
		if err != nil {
			if errors.Is(err, errNotInUploadedTree) {
				logCommitSkip(st, rec, "ancestor refresh, ancestor's own parent not in tree", nil)

				continue
			}

			return 0, err
		}

		j, ok := siblings[rec.Name]
		if !ok {
			logCommitSkip(st, rec, "ancestor refresh, not found among siblings", siblings)

			continue
		}

		updates[id] = j
	}

	if err := st.CommitSnapshot(updates, captured, string(man.ID), man.StartTime.ToTime()); err != nil {
		return 0, err
	}

	return skipped, nil
}
