package gokopiafp

// Rebase before commit (prompts/126): a commit starts from the source's
// latest snapshot, not from whatever base this store last polled, so
// another client's snapshot stays in the latest tree.

import (
	"context"
	"log"
	"time"

	"github.com/pkg/errors"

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

	if latest.ID == base || !newerThanBase(st, base, latest, infos) {
		return out, nil
	}

	newRoot := latest.RootEntry

	if subpath := st.GetMeta("subpath"); subpath != "" {
		newRoot, err = DescendVia(ctx, r, latest.RootEntry, subpath)
		if err != nil {
			return out, errors.Wrapf(err, "resolving subpath %q in latest manifest %s before commit", subpath, latest.ID)
		}
	}

	res, err := Rebase(ctx, r, st, newRoot, latest.ID, latest.StartTime)
	if err != nil {
		return out, errors.Wrapf(err, "rebasing onto %s before commit", latest.ID)
	}

	log.Printf("[snapshot] rebased before commit (trigger=%s): %s -> %s, updated=%d added=%d removed=%d conflicts=%d",
		trigger, base, latest.ID, len(res.Updated), len(res.Added), len(res.Removed), len(res.Conflicts))

	rec.Record(stats.RebaseEvent{
		PrevManifest: base, Manifest: latest.ID,
		Updated: len(res.Updated), Added: len(res.Added),
		Removed: len(res.Removed), Conflicts: len(res.Conflicts),
	})

	out.Result = &res
	out.Root = newRoot

	return out, nil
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

// overtakenBy lists the manifests of source, other than ours, that started
// after the latest our commit rebased onto: another client saved while we
// uploaded. kopia has no compare-and-swap on manifests, so this can only be
// found afterwards (prompts/126).
func (r *Repo) overtakenBy(ctx context.Context, source, ours string, since time.Time) ([]string, error) {
	infos, err := r.ListSnapshotManifests(ctx, source)
	if err != nil {
		return nil, err
	}

	var out []string

	for _, info := range infos {
		if info.ID != ours && info.StartTime.After(since) {
			out = append(out, info.ID)
		}
	}

	return out, nil
}
