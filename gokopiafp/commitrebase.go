package gokopiafp

// Rebase before commit (prompts/126): a commit starts from the source's
// latest snapshot, not from whatever base this store last polled, so
// another client's snapshot stays in the latest tree.

import (
	"context"
	"log"
	"time"

	"github.com/pkg/errors"

	"github.com/kopia/kopia/snapshot"

	"github.com/rjkroege/kopiabrowser/gokopiafp/stats"
	"github.com/rjkroege/kopiabrowser/gokopiafp/store"
)

// commitRebase is what the commit-time rebase found.
type commitRebase struct {
	// Latest is the source's latest manifest when the commit read it (zero
	// when the source has none yet).
	Latest ManifestInfo
	// Result is the rebase's result; nil when no rebase ran.
	Result *RebaseResult
	// Root is the store's new root Base (the slice at the subpath for a
	// subpath store); nil when no rebase ran.
	Root []byte
}

// rebaseBeforeCommit moves st onto source's latest snapshot when that is
// newer than st's base (the prompts/034 and 043 rule: never onto a manifest
// that isn't newer than the base we already have). The caller holds the
// source's commit lock and has refreshed the read handle.
func (r *Repo) rebaseBeforeCommit(ctx context.Context, st *store.Store, source, trigger string, rec *stats.Recorder) (commitRebase, error) {
	var out commitRebase

	infos, err := r.ListSnapshotManifests(ctx, source)
	if err != nil {
		return out, errors.Wrap(err, "listing source before commit")
	}

	if len(infos) == 0 {
		return out, nil
	}

	latest := infos[len(infos)-1]
	out.Latest = latest
	base := st.GetMeta("baseManifest")

	res, newRoot, err := RebaseOntoLatest(ctx, r, st, latest, infos)
	if err != nil || res == nil {
		return out, err
	}

	log.Printf("[snapshot] rebased before commit (trigger=%s): %s -> %s, updated=%d added=%d removed=%d conflicts=%d",
		trigger, base, latest.ID, len(res.Updated), len(res.Added), len(res.Removed), len(res.Conflicts))

	rec.Record(stats.RebaseEvent{
		PrevManifest: base, Manifest: latest.ID,
		Updated: len(res.Updated), Added: len(res.Added),
		Removed: len(res.Removed), Conflicts: len(res.Conflicts),
	})

	out.Result = res
	out.Root = newRoot

	return out, nil
}

// RebaseOntoLatest rebases st onto latest (the last of the source's
// manifests, infos) when it is newer than st's base, as a commit does first
// (prompts/126). It returns nil when there was nothing to rebase onto, and
// the store's new root Base (the slice, for a subpath store). Exported for
// the session package's fake repository, which commits the same way.
func RebaseOntoLatest(ctx context.Context, r DirReader, st *store.Store, latest ManifestInfo, infos []ManifestInfo) (*RebaseResult, []byte, error) {
	base := st.GetMeta("baseManifest")

	if latest.ID == base || !newerThanBase(st, base, latest, infos) {
		return nil, nil, nil
	}

	newRoot := latest.RootEntry

	if subpath := st.GetMeta("subpath"); subpath != "" {
		var err error

		if newRoot, err = DescendVia(ctx, r, latest.RootEntry, subpath); err != nil {
			return nil, nil, errors.Wrapf(err, "resolving subpath %q in latest manifest %s before commit", subpath, latest.ID)
		}
	}

	res, err := Rebase(ctx, r, st, newRoot, latest.ID, latest.StartTime)
	if err != nil {
		return nil, nil, errors.Wrapf(err, "rebasing onto %s before commit", latest.ID)
	}

	return &res, newRoot, nil
}

// newerThanBase reports whether latest is newer than st's base: by the base's
// recorded start time (prompts/043), or, for a store from before that was
// recorded, by the base still being listed ahead of latest.
func newerThanBase(st *store.Store, base string, latest ManifestInfo, infos []ManifestInfo) bool {
	if baseTime, ok := st.BaseManifestTime(); ok {
		return latest.StartTime.After(baseTime)
	}

	if base == "" {
		return false
	}

	for _, info := range infos[:len(infos)-1] {
		if info.ID == base {
			return true
		}
	}

	return false
}

// maxMergeRounds bounds how many overtaking manifests one commit merges
// (prompts/126 stage 2). Each round merges one and lists the source again.
const maxMergeRounds = 3

// overtakeMerge is what mergeOvertakers did.
type overtakeMerge struct {
	// Manifest is the last merged manifest, now the latest; nil when
	// nothing overtook the commit.
	Manifest *snapshot.Manifest
	// StoreRoot is the store's root Base in Manifest (the slice for a
	// subpath store).
	StoreRoot []byte
	Expired   int
	// Rebase is the store's rebase onto the merged manifests, combined.
	Rebase RebaseResult
	// Conflicts are merge3's conflict paths.
	Conflicts []string
	// Still lists overtakers left unmerged after maxMergeRounds.
	Still []string
}

// mergeOvertakers merges into one more manifest each manifest another
// client saved while our commit (ours) uploaded, and rebases st onto the
// result (prompts/126 stage 2). base is the latest the commit rebased onto,
// the common base of every merge. The caller holds the source's commit lock
// and has refreshed the read handle. A failure to list is logged, not
// returned: the commit itself succeeded.
func (r *Repo) mergeOvertakers(ctx context.Context, st *store.Store, si snapshot.SourceInfo, source, subpath string,
	base ManifestInfo, ours *snapshot.Manifest, trigger string, rec *stats.Recorder,
) (overtakeMerge, error) {
	var out overtakeMerge

	if base.StartTime.IsZero() || len(base.RootEntry) == 0 {
		return out, nil
	}

	mine := map[string]bool{string(ours.ID): true}
	done := map[string]bool{}
	cur := ours

	for round := 0; ; round++ {
		ot, err := r.overtakers(ctx, source, base.StartTime, mine, done)
		if err != nil {
			log.Printf("[snapshot] checking for a commit that overtook %s: %v", cur.ID, err)
			return out, nil
		}

		if len(ot) == 0 {
			return out, nil
		}

		if round == maxMergeRounds {
			for _, x := range ot {
				out.Still = append(out.Still, x.ID)
			}

			log.Printf("[snapshot] commit %s still overtaken by %v after %d merges (trigger=%s)", cur.ID, out.Still, round, trigger)

			return out, nil
		}

		x := ot[0]

		if err := r.upload.Refresh(ctx); err != nil {
			return out, errors.Wrap(err, "refreshing upload handle before merging")
		}

		oJSON, err := EncodeDirEntry(cur.RootEntry)
		if err != nil {
			return out, err
		}

		root, conflicts, err := merge3(ctx, uploadLister{r}, newOverlay(r.upload, st), base.RootEntry, x.RootEntry, oJSON)
		if err != nil {
			return out, errors.Wrapf(err, "merging %s into %s", x.ID, cur.ID)
		}

		merged, expired, err := r.saveRoot(ctx, si, root, string(cur.ID))
		if err != nil {
			return out, errors.Wrapf(err, "saving the merge of %s into %s", x.ID, cur.ID)
		}

		log.Printf("[snapshot] commit %s overtaken by %s: merged as %s, %d conflicts %v (trigger=%s)",
			cur.ID, x.ID, merged.ID, len(conflicts), conflicts, trigger)

		mine[string(merged.ID)] = true
		done[x.ID] = true
		out.Expired += expired
		out.Conflicts = append(out.Conflicts, conflicts...)

		if err := r.read.Refresh(ctx); err != nil {
			return out, errors.Wrap(err, "refreshing read handle after merging")
		}

		mergedJSON, err := EncodeDirEntry(merged.RootEntry)
		if err != nil {
			return out, err
		}

		storeRoot := mergedJSON
		if subpath != "" {
			if storeRoot, err = descendPathWith(ctx, r.upload, mergedJSON, subpath); err != nil {
				return out, errors.Wrap(err, "resolving subpath within the merged manifest")
			}
		}

		res, err := Rebase(ctx, r, st, storeRoot, string(merged.ID), merged.StartTime.ToTime())
		if err != nil {
			return out, errors.Wrapf(err, "rebasing onto merged %s", merged.ID)
		}

		rec.Record(stats.RebaseEvent{
			PrevManifest: string(cur.ID), Manifest: string(merged.ID),
			Updated: len(res.Updated), Added: len(res.Added),
			Removed: len(res.Removed), Conflicts: len(res.Conflicts),
		})

		out.Rebase.Updated = append(out.Rebase.Updated, res.Updated...)
		out.Rebase.Added = append(out.Rebase.Added, res.Added...)
		out.Rebase.Removed = append(out.Rebase.Removed, res.Removed...)
		out.Rebase.Conflicts = append(out.Rebase.Conflicts, res.Conflicts...)
		out.Manifest = merged
		out.StoreRoot = storeRoot
		cur = merged
	}
}

// overtakers lists, oldest first, the manifests of source that started
// after since and are neither ours (mine) nor already merged (done).
func (r *Repo) overtakers(ctx context.Context, source string, since time.Time, mine, done map[string]bool) ([]ManifestInfo, error) {
	infos, err := r.ListSnapshotManifests(ctx, source)
	if err != nil {
		return nil, err
	}

	var out []ManifestInfo

	for _, info := range infos {
		if !mine[info.ID] && !done[info.ID] && info.StartTime.After(since) {
			out = append(out, info)
		}
	}

	return out, nil
}

// uploadLister lists directories through the upload handle, which has
// both our new manifest's objects and, refreshed, another client's.
type uploadLister struct{ r *Repo }

func (u uploadLister) ReadDir(ctx context.Context, dirEntryJSON []byte) ([][]byte, error) {
	return readDirWith(ctx, u.r.upload, dirEntryJSON)
}
